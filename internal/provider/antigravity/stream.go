package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
)

// successStatus is result.status of a turn that ran to its end (SPEC §2, F2).
const successStatus = "SUCCESS"

// The step_update fields SPEC §2 F2 names: a step's state and type.
const (
	stateActive = "ACTIVE"
	stateDone   = "DONE"
	stateError  = "ERROR"
	stepTool    = "tool"
)

// mcpTool is the built-in tool through which the model calls an MCP server's tool, naming them
// in its ServerName and ToolName parameters (SPEC §1.5).
const mcpTool = "call_mcp_tool"

// streamReport is what the result rules of SPEC §1.7 read from agy's stream-json output: one
// init, then step_update events, then one result (F2).
type streamReport struct {
	// seen is whether the stream had a result event.
	seen     bool
	status   string
	response string
	// denied is result.denied_actions, one compact JSON value each.
	denied []string
	// errorText is result.error, "" when it has none.
	errorText string
	// usage is result.usage, or with no result the sum of the finished steps' usage, marked
	// partial; nil when the stream reported none.
	usage *domain.Usage
	// call is the models and tool calls the stream reported, nil when it reported neither.
	call *domain.CallReport
}

// streamEvent is the part of an event the adapter reads. The event's kind is "type"; "event"
// (the key of the input events) is read too.
type streamEvent struct {
	Type  string `json:"type"`
	Event string `json:"event"`

	// init
	Model string `json:"model"`

	// step_update
	StepIndex *int      `json:"step_index"`
	State     string    `json:"state"`
	StepType  string    `json:"step_type"`
	ToolName  string    `json:"tool_name"`
	ToolInfo  *toolInfo `json:"tool_info"`

	// step_update and result
	Usage *agyUsage `json:"usage"`

	// result
	Status        string            `json:"status"`
	Response      string            `json:"response"`
	NumTurns      int               `json:"num_turns"`
	DeniedActions []json.RawMessage `json:"denied_actions"`
	Error         json.RawMessage   `json:"error"`
}

type toolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
}

// agyUsage is a usage object of the stream (SPEC §1.7, F11): tokens, no cost.
type agyUsage struct {
	InputTokens     int64 `json:"input_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	ThinkingTokens  int64 `json:"thinking_tokens"`
	NumTurns        int   `json:"num_turns"`
}

// domainUsage is the mapping of SPEC §1.7: input_tokens is the uncached input, thinking_tokens
// the reasoning part of the output. CostUSD stays 0: agy reports none (D7).
func (u agyUsage) domainUsage() domain.Usage {
	return domain.Usage{
		InputTokens:     max(u.InputTokens, 0),
		CacheReadTokens: max(u.CacheReadTokens, 0),
		OutputTokens:    max(u.OutputTokens, 0),
		ReasoningTokens: max(u.ThinkingTokens, 0),
		Turns:           max(u.NumTurns, 0),
	}
}

// decodeEvent reads one line of the stream. agy 1.5.30 nests an event's fields under a key named
// after it ({"event":"result","result":{...}}, F2); a flat event is read as it is.
func decodeEvent(line []byte) (streamEvent, bool) {
	var ev streamEvent
	if json.Unmarshal(line, &ev) != nil {
		return ev, false
	}
	kind := ev.Event
	if kind == "" {
		kind = ev.Type
	}
	var outer map[string]json.RawMessage
	if kind == "" || json.Unmarshal(line, &outer) != nil {
		return ev, true
	}
	if inner, ok := outer[kind]; ok && strings.HasPrefix(string(inner), "{") {
		var in streamEvent
		if json.Unmarshal(inner, &in) == nil {
			in.Event = kind
			return in, true
		}
	}
	return ev, true
}

func (ev streamEvent) isResult() bool { return ev.Type == "result" || ev.Event == "result" }

func (ev streamEvent) isStep() bool { return ev.Type == "step_update" || ev.Event == "step_update" }

// toolName is the step's tool, from tool_name or tool_info.name.
func (ev streamEvent) toolName() string {
	if ev.ToolName != "" {
		return ev.ToolName
	}
	if ev.ToolInfo != nil {
		return ev.ToolInfo.Name
	}
	return ""
}

// parseStream reads agy's stdout line by line; a line that is not a JSON object is skipped. The
// last result event counts. With a result event the usage is result.usage; without one (the
// call was cut off) it is the sum of the usage of the finished steps (DONE or ERROR, each step
// once, its last report), marked partial. Tool calls are counted once per step, an MCP call by
// its server and tool (mcp__<server>__<tool>, as the other adapters name them).
func parseStream(stdout string) streamReport {
	var (
		rep        streamReport
		result     *streamEvent
		model      string
		finished   = map[int]agyUsage{}
		unindexed  []agyUsage
		toolSteps  = map[int]bool{}
		tools      = map[string]int{}
		resultSeen bool
	)
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		ev, ok := decodeEvent([]byte(line))
		if !ok {
			continue
		}
		switch {
		case ev.isResult():
			ev := ev
			result, resultSeen = &ev, true
		case ev.isStep():
			if (ev.State == stateDone || ev.State == stateError) && ev.Usage != nil {
				if ev.StepIndex != nil {
					finished[*ev.StepIndex] = *ev.Usage
				} else {
					unindexed = append(unindexed, *ev.Usage)
				}
			}
			if ev.StepType == stepTool {
				if name := callToolName(ev); name != "" {
					// A step is reported as it starts and again as it ends: it counts once.
					switch {
					case ev.StepIndex == nil && ev.State == stateActive:
						tools[name]++
					case ev.StepIndex != nil && !toolSteps[*ev.StepIndex]:
						toolSteps[*ev.StepIndex] = true
						tools[name]++
					}
				}
			}
		case (ev.Type == "init" || ev.Event == "init") && ev.Model != "":
			model = ev.Model
		}
	}

	if resultSeen {
		rep = streamReport{seen: true, status: result.Status, response: result.Response, errorText: errorText(result.Error)}
		for _, d := range result.DeniedActions {
			rep.denied = append(rep.denied, compact(d))
		}
		if result.Usage != nil {
			u := result.Usage.domainUsage()
			if result.NumTurns > 0 {
				u.Turns = result.NumTurns
			}
			rep.usage = &u
		} else if result.NumTurns > 0 {
			rep.usage = &domain.Usage{Turns: result.NumTurns}
		}
	} else if len(finished) > 0 || len(unindexed) > 0 {
		u := domain.Usage{Partial: true}
		for _, s := range finished {
			u.Add(s.domainUsage())
		}
		for _, s := range unindexed {
			u.Add(s.domainUsage())
		}
		u.Turns, u.Partial = 0, true
		rep.usage = &u
	}

	call := &domain.CallReport{}
	if model != "" {
		call.Models = []domain.ModelUse{{Model: model}}
	}
	if len(tools) > 0 {
		call.Tools = tools
	}
	if len(call.Models) > 0 || len(call.Tools) > 0 {
		rep.call = call
	}
	return rep
}

// callToolName is the name a tool step is counted under: the built-in tool, or for an MCP call
// mcp__<server>__<tool> when the parameters name them.
func callToolName(ev streamEvent) string {
	name := ev.toolName()
	if name != mcpTool || ev.ToolInfo == nil {
		return name
	}
	params := parameters(ev.ToolInfo.Parameters)
	server, tool := param(params, "servername"), param(params, "toolname")
	if server == "" || tool == "" {
		return name
	}
	return "mcp__" + server + "__" + tool
}

// failure is why a call that exited 0 failed (SPEC §1.7), or "" when it did not: no result event
// (agy ignores an input event it does not support, with exit 0 and no output, F1), a status
// other than SUCCESS, a denied action (a soft-denied tool ends the turn with SUCCESS, an empty
// response and exit 0, F10), or an empty response. Taking any of them as success would hand an
// unfinished step to the next one.
func (r streamReport) failure() string {
	switch {
	case !r.seen:
		return "agy printed no result event"
	case r.status != successStatus:
		detail := fmt.Sprintf("agy ended the turn with status %q", r.status)
		if r.errorText != "" {
			detail += ": " + r.errorText
		}
		return detail
	case len(r.denied) > 0:
		return "agy denied actions the turn needed: " + strings.Join(r.denied, ", ")
	case strings.TrimSpace(r.response) == "":
		return "agy ended the turn with an empty response"
	}
	return ""
}

// errorText renders result.error: a string as it is, an object by its message, anything else as
// compact JSON; "" for none.
func errorText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Message != "" {
		return obj.Message
	}
	return compact(raw)
}

// compact is raw as compact JSON, a string without its quotes.
func compact(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// The failure strings of SPEC §1.7, as the specification records them from agy 1.5.30 (see the
// task's As built, specs/antigravity AG03). Nothing else is classified: a failure that matches
// none of them stays FailureExit, which is never wrong, only less precise.
const (
	// agyErrorPrefix starts the line agy writes to stderr for a failed call, followed by a JSON
	// object with short_error, status, error_code, code_kind, retryable and error_id.
	agyErrorPrefix = "AGY_ERROR:"
	// quotaExceeded is the error code of a quota refusal in agy's documentation.
	quotaExceeded = "NON_RETRYABLE_QUOTA_EXCEEDED"
	// resourceExhausted is the status of a quota refusal (the gRPC status agy reports).
	resourceExhausted = "RESOURCE_EXHAUSTED"
	// authRequired is the plain stderr line of a call made while signed out.
	authRequired = "authentication required"
)

// agyError is the JSON object of an AGY_ERROR: line.
type agyError struct {
	ShortError string          `json:"short_error"`
	Status     string          `json:"status"`
	ErrorCode  json.RawMessage `json:"error_code"`
	CodeKind   string          `json:"code_kind"`
	ErrorID    string          `json:"error_id"`
}

// agyErrors reads every AGY_ERROR: line of stderr; a line whose JSON does not parse is skipped.
func agyErrors(stderr string) []agyError {
	var out []agyError
	for _, line := range strings.Split(stderr, "\n") {
		i := strings.Index(line, agyErrorPrefix)
		if i < 0 {
			continue
		}
		var e agyError
		if json.Unmarshal([]byte(strings.TrimSpace(line[i+len(agyErrorPrefix):])), &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

// text is the error as one line for a ProviderError's detail.
func (e agyError) text() string {
	parts := []string{}
	if e.ShortError != "" {
		parts = append(parts, e.ShortError)
	}
	if e.Status != "" {
		parts = append(parts, "status "+e.Status)
	}
	if code := codeText(e.ErrorCode); code != "" {
		parts = append(parts, "code "+code)
	}
	if e.ErrorID != "" {
		parts = append(parts, "error id "+e.ErrorID)
	}
	return strings.Join(parts, ", ")
}

func codeText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	return compact(raw)
}

// quota reports whether e is a quota refusal: the documented NON_RETRYABLE_QUOTA_EXCEEDED in any
// of its codes, or the RESOURCE_EXHAUSTED status.
func (e agyError) quota() bool {
	if strings.EqualFold(e.Status, resourceExhausted) {
		return true
	}
	for _, s := range []string{e.CodeKind, codeText(e.ErrorCode), e.ShortError, e.Status} {
		if strings.Contains(strings.ToUpper(s), quotaExceeded) {
			return true
		}
	}
	return false
}

// auth reports whether e says the call was not signed in.
func (e agyError) auth() bool {
	return strings.Contains(strings.ToLower(e.ShortError), authRequired)
}

// classify is the kind of a failed call and the sentence that says why (SPEC §1.7): an
// authentication failure is FailureAuth, a quota refusal FailureRateLimit, anything else
// FailureExit with the reason given. stderr's AGY_ERROR: lines and plain lines are read, and so
// is result.error.
func classify(stderr string, rep streamReport, reason string) (apperr.FailureKind, string) {
	errs := agyErrors(stderr)
	for _, e := range errs {
		if e.quota() {
			return apperr.FailureRateLimit, "agy refused the call: the account's quota is exhausted (" + e.text() + ")"
		}
	}
	upper := strings.ToUpper(stderr + "\n" + rep.errorText)
	if strings.Contains(upper, quotaExceeded) || strings.Contains(upper, resourceExhausted) {
		return apperr.FailureRateLimit, "agy refused the call: the account's quota is exhausted"
	}
	for _, e := range errs {
		if e.auth() {
			return apperr.FailureAuth, "agy is not signed in (" + e.text() + "); run agy login"
		}
	}
	if strings.Contains(strings.ToLower(stderr+"\n"+rep.errorText), authRequired) {
		return apperr.FailureAuth, "agy is not signed in (" + authRequired + "); run agy login"
	}
	if reason == "" && len(errs) > 0 {
		reason = errs[len(errs)-1].text()
	}
	return apperr.FailureExit, reason
}

// activityWriter watches stdout as it arrives and reports each tool step agy starts (an ACTIVE
// step_update of step_type tool): "Read <path>", "Edit <path>", "Search <query>",
// "MCP <server>/<tool>", paths relative to the working directory. It never alters what is
// captured.
type activityWriter struct {
	mu     sync.Mutex
	buf    []byte
	report func(string)
	dir    string
}

func (a *activityWriter) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.buf = append(a.buf, p...)
	for {
		i := bytes.IndexByte(a.buf, '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimSpace(a.buf[:i])
		a.buf = a.buf[i+1:]
		a.line(line)
	}
	return len(p), nil
}

func (a *activityWriter) line(line []byte) {
	if len(line) == 0 || line[0] != '{' {
		return
	}
	ev, ok := decodeEvent(line)
	if !ok || !ev.isStep() || ev.StepType != stepTool || ev.State != stateActive {
		return
	}
	if what := describeTool(ev, a.dir); what != "" {
		a.report(what)
	}
}

// describeTool names a tool step by its most telling parameter.
func describeTool(ev streamEvent, dir string) string {
	name := ev.toolName()
	if name == "" {
		return ""
	}
	var params map[string]any
	if ev.ToolInfo != nil {
		params = parameters(ev.ToolInfo.Parameters)
	}
	label, detail := name, ""
	switch name {
	case "read_file":
		label, detail = "Read", relative(dir, param(params, "path", "filepath", "absolutepath", "targetfile", "file"))
	case "edit_file", "write_file":
		label, detail = "Edit", relative(dir, param(params, "path", "filepath", "absolutepath", "targetfile", "file"))
	case "search_web":
		label, detail = "Search", param(params, "query", "searchquery")
	case mcpTool:
		label = "MCP"
		if server, tool := param(params, "servername"), param(params, "toolname"); server != "" && tool != "" {
			detail = server + "/" + tool
		}
	}
	if len([]rune(detail)) > 60 {
		detail = string([]rune(detail)[:59]) + "…"
	}
	if detail == "" {
		return label
	}
	return label + " " + detail
}

// parameters is tool_info.parameters as an object; agy may also give it as a JSON string that
// holds one.
func parameters(raw json.RawMessage) map[string]any {
	var out map[string]any
	if json.Unmarshal(raw, &out) == nil {
		return out
	}
	var s string
	if json.Unmarshal(raw, &s) == nil && json.Unmarshal([]byte(s), &out) == nil {
		return out
	}
	return nil
}

// param is the first non-empty string parameter among keys. Keys are compared lower-case and
// without underscores, so AbsolutePath, absolute_path and absolutePath are one key.
func param(params map[string]any, keys ...string) string {
	norm := func(k string) string { return strings.ReplaceAll(strings.ToLower(k), "_", "") }
	found := map[string]string{}
	for k, v := range params {
		if s, ok := v.(string); ok && s != "" {
			found[norm(k)] = s
		}
	}
	for _, k := range keys {
		if s := found[norm(k)]; s != "" {
			return s
		}
	}
	return ""
}

// relative is path relative to dir when it is inside it, else path as it is.
func relative(dir, path string) string {
	if dir == "" || path == "" || !filepath.IsAbs(path) {
		return path
	}
	if rel, err := filepath.Rel(dir, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel
	}
	return path
}

// sortedNames is m's keys, sorted.
func sortedNames[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
