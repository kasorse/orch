// Package antigravity adapts the Antigravity CLI ("agy") to the common provider.Client
// interface (specs/antigravity/SPEC.md). A call runs as a custom agent the adapter writes into
// a directory of its own: the agent's tool list is the model's whole tool set, and
// inheritCustomizations/inheritMcp false keep the repository's and the operator's .agents/
// (hooks, MCP servers, plugins, skills, rules) out of it (SPEC §1.2). The settings passed with
// --settings add deny rules behind that list (SPEC §1.3). The prompt goes on stdin as one
// stream-json event, never in argv (SPEC §1).
package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/provider"
)

const executable = "agy"

// callDirPattern names a call's own directory under os.TempDir(); every "orch-" entry there gets
// read and write deny rules (SPEC §1.3, D3).
const (
	callDirPattern = "orch-agy-*"
	orchPrefix     = "orch-"
)

type Client struct {
	Executor execution.ProcessExecutor
}

func New(executor execution.ProcessExecutor) *Client {
	return &Client{Executor: executor}
}

// agentTools is the agent's tools per authority (SPEC §1.4): the model's whole set of built-in
// tools. Every entry was checked against agy 1.5.30 (SPEC §2, F3).
var agentTools = map[domain.Authority][]string{
	domain.AuthorityNone: {},
	domain.AuthorityWeb:  {"search_web"},
	domain.AuthorityRead: {"read_file"},
	domain.AuthorityEdit: {"read_file", "edit_file", "write_file"},
}

// agentName is the agent a call of authority a runs as.
func agentName(a domain.Authority) string { return "orch-" + string(a) }

// buildArgs is the argv of SPEC §1. Nothing of the prompt is in it: the prompt goes on stdin.
func buildArgs(a domain.Authority, model, effort, callDir, settings string) []string {
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--model", model,
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	return append(args,
		"--agent", agentName(a),
		"--add-dir", callDir,
		"--settings", settings,
	)
}

// agentFile is the agent a call runs as (SPEC §1.2). Every value written into the front matter
// is a JSON string or array, valid YAML flow syntax, so no value can break out of its field.
func agentFile(a domain.Authority, wd string) string {
	tools := agentTools[a]
	if tools == nil {
		tools = []string{}
	}
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "name: %s\n", jsonText(agentName(a)))
	fmt.Fprintf(&b, "description: %s\n", jsonText("orchestrator call, authority "+string(a)))
	b.WriteString("mainAgent: true\n")
	b.WriteString("subagent: false\n")
	b.WriteString("inheritCustomizations: false\n")
	b.WriteString("inheritMcp: false\n")
	fmt.Fprintf(&b, "tools: %s\n", jsonText(tools))
	b.WriteString("---\n")
	fmt.Fprintf(&b, "You work on the repository at %s. Every relative path is relative to it.\n", wd)
	b.WriteString("Never use any other workspace folder.\n")
	return b.String()
}

// agySettings is the --settings document (SPEC §1.3); the field order is the order agy gets.
type agySettings struct {
	ToolPermission string         `json:"toolPermission"`
	AgentMode      string         `json:"agentMode"`
	Permissions    agyPermissions `json:"permissions"`
}

type agyPermissions struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// authorityDeny is the deny rules of each authority beyond the ones every call has (SPEC §1.3).
// wd is the absolute working directory.
func authorityDeny(a domain.Authority, wd string) []string {
	switch a {
	case domain.AuthorityNone:
		return []string{"read_file(*)", "write_file(*)", "read_url(*)", "mcp(*)"}
	case domain.AuthorityWeb:
		return []string{"read_file(*)", "write_file(*)", "mcp(*)"}
	case domain.AuthorityRead:
		return []string{"write_file(*)", "read_url(*)", "mcp(*)"}
	case domain.AuthorityEdit:
		return []string{"read_url(*)", "write_file(" + filepath.Join(wd, ".git") + ")", "write_file(" + filepath.Join(wd, ".agents") + ")", "mcp(*)"}
	}
	return nil
}

// buildSettings is the --settings JSON of a call (SPEC §1.3): the deny rules of every call (no
// command, unsandboxed command or URL execution; no read or write of the orchestrator's own
// entries of the temporary directory, orchEntries; no read of the expanded read deny list,
// denyRead), then the authority's own. edit is the only authority whose writes in the workspace
// are approved (accept-edits).
func buildSettings(a domain.Authority, wd string, orchEntries, denyRead []string) string {
	deny := []string{"command(*)", "unsandboxed(*)", "execute_url(*)"}
	deny = append(deny, authorityDeny(a, wd)...)
	for _, p := range orchEntries {
		deny = append(deny, "read_file("+p+")", "write_file("+p+")")
	}
	for _, p := range denyRead {
		deny = append(deny, "read_file("+p+")")
	}
	mode := ""
	if a == domain.AuthorityEdit {
		mode = "accept-edits"
	}
	return jsonText(agySettings{
		ToolPermission: "request-review",
		AgentMode:      mode,
		Permissions:    agyPermissions{Allow: []string{}, Deny: deny},
	})
}

// userEvent is the one stream-json input line that carries the prompt (SPEC §1).
type userEvent struct {
	Event   string      `json:"event"`
	Message userMessage `json:"message"`
}

type userMessage struct {
	Role    string        `json:"role"`
	Content []userContent `json:"content"`
}

type userContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// streamInput is what goes on agy's stdin: the prompt as one user event and a newline, after
// which stdin is closed.
func streamInput(prompt string) string {
	return jsonText(userEvent{Event: "user", Message: userMessage{Role: "user", Content: []userContent{{Type: "text", Text: prompt}}}}) + "\n"
}

// jsonText is v as compact JSON, with <, > and & as they are.
func jsonText(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		// Only strings, string slices and the structs above are encoded: this cannot happen.
		panic(fmt.Sprintf("antigravity: encode %T: %v", v, err))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// orchTempEntries lists the entries of the temporary directory whose name starts with orch-, as
// absolute paths, when the call starts: this call's directory, the verify directories, other
// runs' directories (SPEC §1.3, D3).
func orchTempEntries() ([]string, error) {
	tmp := os.TempDir()
	entries, err := os.ReadDir(tmp)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), orchPrefix) {
			out = append(out, filepath.Join(tmp, e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}

// Supports is true for the four authorities, each mapped to an agent's tools and deny rules
// checked against agy 1.5.30 (specs/antigravity/SPEC.md §1.3, §1.4, §2). The zero authority
// is refused.
func (c *Client) Supports(a domain.Authority) bool {
	_, ok := agentTools[a]
	return ok
}

// SupportsMCP is false until MCP on agy is built (specs/antigravity AG03): a call gets no MCP
// server, and the agent's mcp(*) deny rule stays.
func (c *Client) SupportsMCP() bool { return false }

func (c *Client) Execute(ctx context.Context, req provider.Request) (provider.Result, error) {
	if !c.Supports(req.Authority) {
		return provider.Result{}, &apperr.AuthorityError{
			Provider:  string(provider.Antigravity),
			Authority: string(req.Authority),
			Reason:    "The request does not carry one of the defined authorities; every call site must set one (specs/permissions/SPEC.md §5).",
		}
	}
	if req.Extensions.UserSettings {
		// agy cannot load the operator's customizations without the repository's (SPEC D6);
		// the config refuses this, and the adapter does not trust that it did.
		return provider.Result{}, &apperr.AuthorityError{
			Provider:  string(provider.Antigravity),
			Authority: string(req.Authority),
			Reason:    "extensions.user_settings is not supported on antigravity: agy cannot load your customizations without the repository's (specs/antigravity/SPEC.md D6).",
		}
	}

	setupErr := func(detail string, err error) error {
		return &apperr.ProviderError{
			Provider:    string(provider.Antigravity),
			Model:       req.Model,
			Kind:        apperr.FailureSpawn,
			Executable:  executable,
			PromptBytes: len(req.Prompt),
			WorkingDir:  req.WorkingDir,
			Detail:      detail,
			Err:         err,
		}
	}

	wd, err := filepath.Abs(req.WorkingDir)
	if err != nil {
		return provider.Result{}, setupErr("the working directory: "+err.Error(), err)
	}
	denyRead, err := expandDenyRead(wd, req.DenyRead)
	if err != nil {
		return provider.Result{}, setupErr(err.Error(), err)
	}

	callDir, err := os.MkdirTemp("", callDirPattern)
	if err != nil {
		return provider.Result{}, setupErr("the call directory: "+err.Error(), err)
	}
	defer os.RemoveAll(callDir)
	agentDir := filepath.Join(callDir, ".agents", "agents")
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return provider.Result{}, setupErr("the call directory: "+err.Error(), err)
	}
	agentPath := filepath.Join(agentDir, agentName(req.Authority)+".md")
	if err := os.WriteFile(agentPath, []byte(agentFile(req.Authority, wd)), 0o600); err != nil {
		return provider.Result{}, setupErr("the agent file: "+err.Error(), err)
	}
	// Listed after the call directory exists, so it is one of them.
	orchEntries, err := orchTempEntries()
	if err != nil {
		return provider.Result{}, setupErr("listing the temporary directory: "+err.Error(), err)
	}

	args := buildArgs(req.Authority, req.Model, req.Effort, callDir, buildSettings(req.Authority, wd, orchEntries, denyRead))
	spec := execution.Spec{
		Executable: executable,
		Args:       args,
		Stdin:      streamInput(req.Prompt),
		WorkingDir: req.WorkingDir,
		Env:        execution.ScrubbedEnv(),
	}
	if req.Stream != nil {
		spec.StdoutSink = req.Stream
		spec.StderrSink = req.Stream
	}

	res, runErr := c.Executor.Run(ctx, spec)
	rep := parseStream(res.Stdout)
	output := res.Stdout
	if rep.seen && rep.response != "" {
		output = rep.response
	}
	result := provider.Result{
		Output:   output,
		Stderr:   res.Stderr,
		ExitCode: res.ExitCode,
		Duration: res.Duration,
	}
	fail := func(kind apperr.FailureKind, detail string, err error) error {
		return &apperr.ProviderError{
			Provider:    string(provider.Antigravity),
			Model:       req.Model,
			Kind:        kind,
			Executable:  executable,
			Args:        args,
			PromptBytes: len(req.Prompt),
			WorkingDir:  req.WorkingDir,
			ExitCode:    res.ExitCode,
			Duration:    res.Duration,
			Stdout:      res.Stdout,
			Stderr:      res.Stderr,
			Detail:      detail,
			Err:         err,
		}
	}

	if runErr != nil {
		kind := apperr.FailureSpawn
		switch {
		case errors.Is(runErr, context.DeadlineExceeded):
			kind = apperr.FailureTimeout
		case errors.Is(runErr, context.Canceled):
			kind = apperr.FailureCancelled
		}
		return result, fail(kind, "", runErr)
	}
	if res.ExitCode != 0 {
		return result, fail(apperr.FailureExit, rep.errorText, nil)
	}
	if detail := rep.failure(); detail != "" {
		return result, fail(apperr.FailureExit, detail, nil)
	}
	return result, nil
}
