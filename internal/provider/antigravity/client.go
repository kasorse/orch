// Package antigravity adapts the Antigravity CLI ("agy") to the common provider.Client
// interface (specs/antigravity/SPEC.md). A call runs as a custom agent the adapter writes into
// a directory of its own: the agent's tool list is the model's whole tool set, and
// inheritCustomizations/inheritMcp false keep the repository's and the operator's .agents/
// (hooks, MCP servers, plugins, skills, rules) out of it (SPEC §1.2); a read or edit call names
// the repository's root AGENTS.md, GEMINI.md and CLAUDE.md as its rules (F17); the call's own MCP
// servers are the agent's mcpServers (SPEC §1.5). The settings passed with --settings add deny
// rules behind that list, and allow rules for the MCP tools (SPEC §1.3). The prompt goes on
// stdin as one stream-json event, never in argv (SPEC §1).
package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/projectctx"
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

// ruleFiles are the repository's root instruction files a read or edit call names in its agent's
// rules (SPEC §1.2, F17): under inheritCustomizations: false agy reads none of them, and inheriting
// would bring the repository's hooks and MCP servers along (F8). agy never reads CLAUDE.md itself.
var ruleFiles = []string{"AGENTS.md", "GEMINI.md", "CLAUDE.md"}

// repoRules is the absolute paths of the rule files a call of authority a names: only read and
// edit, the calls that work in the repository and have no way out (none is the decision provider,
// the translator and the clarify step, which get no instruction file; web has the network). A
// file counts only when it is a regular file at wd's root, never a symlink, and the read deny
// list does not cover it: agy reads a rule itself, behind no read_file rule.
func repoRules(a domain.Authority, wd string, denyRead []string) []string {
	if a != domain.AuthorityRead && a != domain.AuthorityEdit {
		return nil
	}
	denied := projectctx.DenyMatcher(denyRead)
	var out []string
	for _, name := range ruleFiles {
		path := filepath.Join(wd, name)
		if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() || denied(name) {
			continue
		}
		out = append(out, path)
	}
	return out
}

// agentFile is the agent a call runs as (SPEC §1.2), with the repository's rule files (repoRules)
// and the MCP servers of the call, if any (SPEC §1.5). Every value written into the front matter
// is a JSON string, array or object, valid YAML flow syntax, so no value can break out of its field.
func agentFile(a domain.Authority, wd string, rules []string, servers []mcpServer) string {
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
	if len(rules) > 0 {
		fmt.Fprintf(&b, "rules: %s\n", jsonText(rules))
	}
	if len(servers) > 0 {
		fmt.Fprintf(&b, "mcpServers: %s\n", jsonText(servers))
	}
	b.WriteString("---\n")
	fmt.Fprintf(&b, "You work on the repository at %s. Every relative path is relative to it.\n", wd)
	b.WriteString("Never use any other workspace folder.\n")
	if len(servers) > 0 {
		// The prompts name MCP tools as the other CLIs do; agy calls them through one tool.
		fmt.Fprintf(&b, "Call an MCP tool named mcp__<server>__<tool> with %s, ServerName <server> and ToolName <tool>.\n", mcpTool)
	}
	return b.String()
}

// mcpServer is one entry of the agent's mcpServers list (SPEC §1.5, F15): a stdio server.
type mcpServer struct {
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env,omitempty"`
}

// mcpSetup is the MCP part of a call (SPEC §1.5): Extensions.MCPConfig as the agent's
// mcpServers, sorted by name, and Extensions.MCPTools as allow rules. A server without a
// command (a URL server) is an error naming it: only stdio servers were verified on agy.
func mcpSetup(ext provider.Extensions) ([]mcpServer, []string, error) {
	var servers []mcpServer
	if strings.TrimSpace(ext.MCPConfig) != "" {
		var doc struct {
			Servers map[string]struct {
				Command string            `json:"command"`
				Args    []string          `json:"args"`
				Env     map[string]string `json:"env"`
				URL     string            `json:"url"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal([]byte(ext.MCPConfig), &doc); err != nil {
			return nil, nil, fmt.Errorf("the MCP configuration is not valid JSON: %w", err)
		}
		for _, name := range sortedNames(doc.Servers) {
			s := doc.Servers[name]
			if s.Command == "" {
				return nil, nil, fmt.Errorf("MCP server %q has no command: agy is given stdio servers only, not a url (specs/antigravity/SPEC.md §1.5)", name)
			}
			args := s.Args
			if args == nil {
				args = []string{}
			}
			servers = append(servers, mcpServer{Name: name, Command: s.Command, Args: args, Env: s.Env})
		}
	}
	var allow []string
	for _, tool := range ext.MCPTools {
		rule := mcpAllowRule(tool)
		if rule != "" && !slices.Contains(allow, rule) {
			allow = append(allow, rule)
		}
	}
	return servers, allow, nil
}

// mcpAllowRule is the allow rule of one Extensions.MCPTools entry (SPEC §1.5):
// mcp__<s>__<t> → mcp(<s>/<t>), mcp__<s> → mcp(<s>/*); "" for anything else.
func mcpAllowRule(tool string) string {
	rest, ok := strings.CutPrefix(tool, "mcp__")
	if !ok || rest == "" {
		return ""
	}
	server, name, found := strings.Cut(rest, "__")
	switch {
	case server == "":
		return ""
	case !found:
		return "mcp(" + server + "/*)"
	case name == "":
		return ""
	}
	return "mcp(" + server + "/" + name + ")"
}

// agySettings is the --settings document (SPEC §1.3); the field order is the order agy gets.
type agySettings struct {
	// Always "", written out: a user's modelProvider "gemini" never moves a call to the
	// Gemini API's per-token billing (SPEC D5).
	ModelProvider  string         `json:"modelProvider"`
	ToolPermission string         `json:"toolPermission"`
	AgentMode      string         `json:"agentMode"`
	Permissions    agyPermissions `json:"permissions"`
}

type agyPermissions struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// mcpAuthority reports whether calls of authority a may get MCP tools (SPEC §1.3): read and
// edit; none and web always deny mcp(*).
func mcpAuthority(a domain.Authority) bool {
	return a == domain.AuthorityRead || a == domain.AuthorityEdit
}

// authorityDeny is the deny rules of each authority beyond the ones every call has (SPEC §1.3).
// wd is the absolute working directory. With mcp (read and edit only) there is no mcp(*) deny,
// which would win over the MCP tools' allow rules.
func authorityDeny(a domain.Authority, wd string, mcp bool) []string {
	var deny []string
	switch a {
	case domain.AuthorityNone:
		return []string{"read_file(*)", "write_file(*)", "read_url(*)", "mcp(*)"}
	case domain.AuthorityWeb:
		return []string{"read_file(*)", "write_file(*)", "mcp(*)"}
	case domain.AuthorityRead:
		deny = []string{"write_file(*)", "read_url(*)"}
	case domain.AuthorityEdit:
		deny = []string{"read_url(*)", "write_file(" + filepath.Join(wd, ".git") + ")", "write_file(" + filepath.Join(wd, ".agents") + ")"}
	default:
		return nil
	}
	if !mcp {
		deny = append(deny, "mcp(*)")
	}
	return deny
}

// buildSettings is the --settings JSON of a call (SPEC §1.3): the deny rules of every call (no
// command, unsandboxed command or URL execution; no read or write of the orchestrator's own
// entries of the temporary directory, orchEntries; no read of the expanded read deny list,
// denyRead), then the authority's own. edit is the only authority whose writes in the workspace
// are approved (accept-edits). allow is the MCP tools' allow rules (SPEC §1.5): with any, a read
// or edit call has no mcp(*) deny; a tool without a rule is soft-denied by agy (F15).
func buildSettings(a domain.Authority, wd string, orchEntries, denyRead, allow []string) string {
	mcp := len(allow) > 0 && mcpAuthority(a)
	if !mcp {
		allow = nil
	}
	deny := []string{"command(*)", "unsandboxed(*)", "execute_url(*)"}
	deny = append(deny, authorityDeny(a, wd, mcp)...)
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
	if allow == nil {
		allow = []string{}
	}
	return jsonText(agySettings{
		ModelProvider:  "",
		ToolPermission: "request-review",
		AgentMode:      mode,
		Permissions:    agyPermissions{Allow: allow, Deny: deny},
	})
}

// apiKeyVars are the credentials agy would bill to Google Cloud instead of the sign-in's plan
// quota (SPEC D5): the Gemini API keys and ADC's switch. No agy process gets them.
var apiKeyVars = map[string]bool{"GEMINI_API_KEY": true, "GOOGLE_API_KEY": true, "AGY_ADC_AUTH": true}

// callEnv is execution.ScrubbedEnv without apiKeyVars: every agy process runs on its sign-in.
func callEnv() []string {
	env := execution.ScrubbedEnv()
	out := env[:0]
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); !apiKeyVars[name] {
			out = append(out, kv)
		}
	}
	return out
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

// SupportsMCP is true: Extensions.MCPConfig becomes the agent's mcpServers and MCPTools the
// settings' allow rules (specs/antigravity/SPEC.md §1.5, F15), so action gives an implement the
// verify tools and replace, and an investigate fetch_repository. It makes *Client a
// provider.MCPSupporter.
func (c *Client) SupportsMCP() bool { return true }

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

	servers, allow, err := mcpSetup(req.Extensions)
	if err != nil {
		return provider.Result{}, setupErr(err.Error(), err)
	}
	if (len(servers) > 0 || len(allow) > 0) && !mcpAuthority(req.Authority) {
		// none and web deny every MCP tool (SPEC §1.3); the config refuses this, and the
		// adapter does not trust that it did.
		return provider.Result{}, &apperr.AuthorityError{
			Provider:  string(provider.Antigravity),
			Authority: string(req.Authority),
			Reason:    "MCP servers are offered only to read and edit calls on antigravity (specs/antigravity/SPEC.md §1.3).",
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
	if err := os.WriteFile(agentPath, []byte(agentFile(req.Authority, wd, repoRules(req.Authority, wd, req.DenyRead), servers)), 0o600); err != nil {
		return provider.Result{}, setupErr("the agent file: "+err.Error(), err)
	}
	// Listed after the call directory exists, so it is one of them.
	orchEntries, err := orchTempEntries()
	if err != nil {
		return provider.Result{}, setupErr("listing the temporary directory: "+err.Error(), err)
	}

	args := buildArgs(req.Authority, req.Model, req.Effort, callDir, buildSettings(req.Authority, wd, orchEntries, denyRead, allow))
	spec := execution.Spec{
		Executable: executable,
		Args:       args,
		Stdin:      streamInput(req.Prompt),
		WorkingDir: req.WorkingDir,
		Env:        callEnv(),
	}
	if req.Stream != nil || req.Activity != nil {
		// The raw stream is JSON; what is shown live is the readable activity (SPEC §1.7).
		spec.StdoutSink = &activityWriter{dir: wd, report: func(what string) {
			if req.Activity != nil {
				req.Activity(what)
			}
			if req.Stream != nil {
				_, _ = req.Stream.Write([]byte("→ " + what + "\n"))
			}
		}}
	}
	if req.Stream != nil {
		spec.StderrSink = req.Stream
	}

	res, runErr := c.Executor.Run(ctx, spec)
	rep := parseStream(res.Stdout)
	output := res.Stdout
	if rep.seen && rep.response != "" {
		output = rep.response
		if req.Stream != nil {
			_, _ = req.Stream.Write([]byte(strings.TrimRight(rep.response, "\n") + "\n"))
		}
	}
	call := rep.call
	if call == nil && req.Model != "" && rep.seen {
		// agy's init names the model; without it the configured one answered.
		call = &domain.CallReport{Models: []domain.ModelUse{{Model: req.Model}}}
	}
	result := provider.Result{
		Output:   output,
		Stderr:   res.Stderr,
		ExitCode: res.ExitCode,
		Duration: res.Duration,
		Usage:    rep.usage,
		Call:     call,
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
		kind, detail := classify(res.Stderr, rep, rep.errorText)
		return result, fail(kind, detail, nil)
	}
	if reason := rep.failure(); reason != "" {
		kind, detail := classify(res.Stderr, rep, reason)
		return result, fail(kind, detail, nil)
	}
	return result, nil
}
