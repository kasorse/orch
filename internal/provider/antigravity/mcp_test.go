package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/provider"
)

// verifyExt is the extension action gives an implement with verify on (the orch server of
// internal/action.verifyExtensions).
var verifyExt = provider.Extensions{
	MCPConfig: `{"mcpServers":{"orch":{"args":["mcp-verify","--dir","/tmp/orch-verify-1"],"command":"/usr/bin/orchestrator"}}}`,
	MCPTools:  []string{"mcp__orch__run_tests", "mcp__orch__run_check", "mcp__orch__replace"},
}

// TestAgentFile_GoldenWithVerifyServer: the orch server is the agent's one mcpServers entry, as
// a JSON list of {name, command, args} (SPEC §1.5, F15), and the agent says how to call it.
func TestAgentFile_GoldenWithVerifyServer(t *testing.T) {
	servers, allow, err := mcpSetup(verifyExt)
	if err != nil {
		t.Fatal(err)
	}
	want := "---\n" +
		`name: "orch-edit"` + "\n" +
		`description: "orchestrator call, authority edit"` + "\n" +
		"mainAgent: true\nsubagent: false\ninheritCustomizations: false\ninheritMcp: false\n" +
		`tools: ["read_file","edit_file","write_file"]` + "\n" +
		`mcpServers: [{"name":"orch","command":"/usr/bin/orchestrator","args":["mcp-verify","--dir","/tmp/orch-verify-1"]}]` + "\n" +
		"---\n" +
		"You work on the repository at /work/repo. Every relative path is relative to it.\n" +
		"Never use any other workspace folder.\n" +
		"Call an MCP tool named mcp__<server>__<tool> with call_mcp_tool, ServerName <server> and ToolName <tool>.\n"
	if got := agentFile(domain.AuthorityEdit, "/work/repo", nil, servers); got != want {
		t.Errorf("agent file:\n got:\n%s\nwant:\n%s", got, want)
	}
	if want := []string{"mcp(orch/run_tests)", "mcp(orch/run_check)", "mcp(orch/replace)"}; !slices.Equal(allow, want) {
		t.Errorf("allow = %q, want %q", allow, want)
	}
}

// TestBuildSettings_GoldenWithVerifyServer: the MCP tools are allow rules, and a read or edit call
// with them has no mcp(*) deny (it would win over the allows, SPEC §1.5); none and web keep it.
func TestBuildSettings_GoldenWithVerifyServer(t *testing.T) {
	allow := []string{"mcp(orch/run_tests)", "mcp(orch/run_check)", "mcp(orch/replace)"}
	common := `"command(*)","unsandboxed(*)","execute_url(*)",`
	tail := `"read_file(/tmp/orch-verify-1)","write_file(/tmp/orch-verify-1)"`
	allowJSON := `["mcp(orch/run_tests)","mcp(orch/run_check)","mcp(orch/replace)"]`
	for a, want := range map[domain.Authority]string{
		domain.AuthorityEdit: `{"modelProvider":"","toolPermission":"request-review","agentMode":"accept-edits","permissions":{"allow":` + allowJSON + `,"deny":[` + common +
			`"read_url(*)","write_file(/w/.git)","write_file(/w/.agents)",` + tail + `]}}`,
		domain.AuthorityRead: `{"modelProvider":"","toolPermission":"request-review","agentMode":"","permissions":{"allow":` + allowJSON + `,"deny":[` + common +
			`"write_file(*)","read_url(*)",` + tail + `]}}`,
		domain.AuthorityNone: `{"modelProvider":"","toolPermission":"request-review","agentMode":"","permissions":{"allow":[],"deny":[` + common +
			`"read_file(*)","write_file(*)","read_url(*)","mcp(*)",` + tail + `]}}`,
		domain.AuthorityWeb: `{"modelProvider":"","toolPermission":"request-review","agentMode":"","permissions":{"allow":[],"deny":[` + common +
			`"read_file(*)","write_file(*)","mcp(*)",` + tail + `]}}`,
	} {
		got := buildSettings(a, "/w", []string{"/tmp/orch-verify-1"}, nil, allow)
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", a, got, want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("%s: not JSON: %s", a, got)
		}
	}
}

func TestMCPSetup(t *testing.T) {
	ext := provider.Extensions{
		MCPConfig: `{"mcpServers":{"zeta":{"command":"z","env":{"K":"v\"x"}},"graphify":{"command":"g","args":["{a}","b c"]}}}`,
		MCPTools:  []string{"mcp__graphify__query_graph", "mcp__zeta", "mcp__graphify__query_graph", "not_mcp", "mcp__", "mcp__x__"},
	}
	servers, allow, err := mcpSetup(ext)
	if err != nil {
		t.Fatal(err)
	}
	if got := jsonText(servers); got != `[{"name":"graphify","command":"g","args":["{a}","b c"]},{"name":"zeta","command":"z","args":[],"env":{"K":"v\"x"}}]` {
		t.Errorf("servers = %s", got)
	}
	if want := []string{"mcp(graphify/query_graph)", "mcp(zeta/*)"}; !slices.Equal(allow, want) {
		t.Errorf("allow = %q, want %q", allow, want)
	}

	if s, a, err := mcpSetup(provider.Extensions{}); err != nil || s != nil || a != nil {
		t.Errorf("no extensions: %v %v %v", s, a, err)
	}
	if _, _, err := mcpSetup(provider.Extensions{MCPConfig: `{"mcpServers":{"remote":{"url":"https://x","type":"http"}}}`}); err == nil || !strings.Contains(err.Error(), `"remote"`) {
		t.Errorf("a URL server must fail naming it: %v", err)
	}
	if _, _, err := mcpSetup(provider.Extensions{MCPConfig: `{not json`}); err == nil {
		t.Error("an MCP configuration that does not parse must fail")
	}
}

// TestExecute_WithVerifyServer: the call's agent file holds the server, its settings the allow
// rules and no mcp(*) deny.
func TestExecute_WithVerifyServer(t *testing.T) {
	isolateTemp(t)
	var agent, settings string
	fake := &funcExecutor{fn: func(spec execution.Spec) (execution.ProcessResult, error) {
		data, _ := os.ReadFile(filepath.Join(argValue(spec.Args, "--add-dir"), ".agents", "agents", "orch-edit.md"))
		agent, settings = string(data), argValue(spec.Args, "--settings")
		return execution.ProcessResult{Stdout: okStream}, nil
	}}
	if _, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "ACTION: implement\nx", Model: "m",
		Authority: domain.AuthorityEdit, WorkingDir: t.TempDir(), Extensions: verifyExt}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(agent, `mcpServers: [{"name":"orch","command":"/usr/bin/orchestrator"`) {
		t.Errorf("agent file:\n%s", agent)
	}
	if !strings.Contains(settings, `"allow":["mcp(orch/run_tests)","mcp(orch/run_check)","mcp(orch/replace)"]`) || strings.Contains(settings, `"mcp(*)"`) {
		t.Errorf("settings: %s", settings)
	}
}

func TestExecute_MCPRefused(t *testing.T) {
	isolateTemp(t)
	// A URL server fails the call, naming it, before any process.
	fake := &execution.FakeProcessExecutor{}
	_, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m", Authority: domain.AuthorityRead, WorkingDir: t.TempDir(),
		Extensions: provider.Extensions{MCPConfig: `{"mcpServers":{"remote":{"url":"https://x"}}}`, MCPTools: []string{"mcp__remote"}}})
	var pe *apperr.ProviderError
	if !errors.As(err, &pe) || !strings.Contains(pe.Detail, `"remote"`) || len(fake.Calls) != 0 {
		t.Errorf("a URL server: %v, %d calls", err, len(fake.Calls))
	}
	// none and web get no MCP server (SPEC §1.3).
	for _, a := range []domain.Authority{domain.AuthorityNone, domain.AuthorityWeb} {
		_, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m", Authority: a, WorkingDir: t.TempDir(), Extensions: verifyExt})
		var authErr *apperr.AuthorityError
		if !errors.As(err, &authErr) || len(fake.Calls) != 0 {
			t.Errorf("%s with MCP: %v, %d calls", a, err, len(fake.Calls))
		}
	}
}

// A recorded turn with tool steps (each reported as it starts and as it ends), an MCP call and
// usage on the steps and the result.
const toolStream = `{"type":"init","cwd":"/repo","model":"gemini-4-neon-low"}
{"type":"step_update","step_index":0,"state":"DONE","step_type":"model","usage":{"input_tokens":100,"output_tokens":10,"thinking_tokens":4,"cache_read_tokens":50}}
{"type":"step_update","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"AbsolutePath":"/repo/internal/a.go"}}}
{"type":"step_update","step_index":1,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"AbsolutePath":"/repo/internal/a.go"},"output":"..."}}
{"type":"step_update","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"orch","ToolName":"run_tests","Arguments":{}}}}
{"type":"step_update","step_index":2,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool","tool_info":{"name":"call_mcp_tool","parameters":{"ServerName":"orch","ToolName":"run_tests"}}}
{"type":"step_update","step_index":3,"state":"ACTIVE","step_type":"tool","tool_name":"edit_file","tool_info":{"name":"edit_file","parameters":"{\"file_path\":\"/repo/a.go\"}"}}
{"type":"step_update","step_index":4,"state":"DONE","step_type":"model","usage":{"input_tokens":30,"output_tokens":7}}
`

func TestParseStream_UsageAndCall(t *testing.T) {
	rep := parseStream(toolStream + `{"type":"result","status":"SUCCESS","response":"done","usage":{"input_tokens":130,"cache_read_tokens":50,"output_tokens":17,"thinking_tokens":4},"num_turns":2,"denied_actions":[]}` + "\n")
	want := domain.Usage{InputTokens: 130, CacheReadTokens: 50, OutputTokens: 17, ReasoningTokens: 4, Turns: 2}
	if rep.usage == nil || *rep.usage != want {
		t.Errorf("usage = %+v, want %+v", rep.usage, want)
	}
	if rep.call == nil || !slices.Equal(rep.call.Models, []domain.ModelUse{{Model: "gemini-4-neon-low"}}) {
		t.Fatalf("call = %+v", rep.call)
	}
	wantTools := map[string]int{"read_file": 1, "mcp__orch__run_tests": 1, "edit_file": 1}
	if len(rep.call.Tools) != len(wantTools) {
		t.Errorf("tools = %v, want %v", rep.call.Tools, wantTools)
	}
	for k, v := range wantTools {
		if rep.call.Tools[k] != v {
			t.Errorf("tools = %v, want %v", rep.call.Tools, wantTools)
		}
	}

	// Cut off before the result: the finished steps' usage, partial.
	rep = parseStream(toolStream)
	want = domain.Usage{InputTokens: 130, CacheReadTokens: 50, OutputTokens: 17, ReasoningTokens: 4, Partial: true}
	if rep.usage == nil || *rep.usage != want {
		t.Errorf("partial usage = %+v, want %+v", rep.usage, want)
	}
	if rep.seen || rep.failure() == "" {
		t.Error("a stream without a result is a failure")
	}

	// Nothing to report.
	if rep := parseStream("not a stream"); rep.usage != nil || rep.call != nil {
		t.Errorf("no stream: %+v", rep)
	}
}

func TestActivityWriter(t *testing.T) {
	var got []string
	w := &activityWriter{dir: "/repo", report: func(s string) { got = append(got, s) }}
	// Written in pieces, as a pipe delivers it.
	data := toolStream + `{"type":"step_update","step_index":5,"state":"ACTIVE","step_type":"tool","tool_name":"search_web","tool_info":{"name":"search_web","parameters":{"query":"agy settings"}}}` + "\n" +
		`{"type":"step_update","step_index":6,"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"path":"/elsewhere/x"}}}` + "\n"
	for len(data) > 0 {
		n := min(17, len(data))
		if _, err := w.Write([]byte(data[:n])); err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	want := []string{"Read internal/a.go", "MCP orch/run_tests", "Edit a.go", "Search agy settings", "Read /elsewhere/x"}
	if !slices.Equal(got, want) {
		t.Errorf("activity = %q, want %q", got, want)
	}
}

// TestExecute_ActivityStreamUsage: Request.Activity gets the tool steps, Request.Stream the
// activity, stderr and the answer, and the result carries usage and call.
func TestExecute_ActivityStreamUsage(t *testing.T) {
	isolateTemp(t)
	wd := t.TempDir()
	stdout := strings.ReplaceAll(toolStream, "/repo", wd) + `{"type":"result","status":"SUCCESS","response":"done","usage":{"input_tokens":130,"output_tokens":17},"num_turns":2,"denied_actions":[]}` + "\n"
	fake := &funcExecutor{fn: func(spec execution.Spec) (execution.ProcessResult, error) {
		if spec.StdoutSink == nil || spec.StderrSink == nil {
			t.Fatal("no live sinks with Stream and Activity set")
		}
		_, _ = spec.StdoutSink.Write([]byte(stdout))
		_, _ = spec.StderrSink.Write([]byte("a warning\n"))
		return execution.ProcessResult{Stdout: stdout, Stderr: "a warning\n"}, nil
	}}
	var activity []string
	var stream bytes.Buffer
	res, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m", Authority: domain.AuthorityEdit, WorkingDir: wd,
		Stream: &stream, Activity: func(s string) { activity = append(activity, s) }})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(activity, []string{"Read internal/a.go", "MCP orch/run_tests", "Edit a.go"}) {
		t.Errorf("activity = %q", activity)
	}
	for _, want := range []string{"→ Read internal/a.go\n", "a warning\n", "done\n"} {
		if !strings.Contains(stream.String(), want) {
			t.Errorf("stream lacks %q:\n%s", want, stream.String())
		}
	}
	if res.Usage == nil || res.Usage.InputTokens != 130 || res.Usage.Turns != 2 || res.Usage.CostUSD != 0 {
		t.Errorf("usage = %+v", res.Usage)
	}
	if res.Call == nil || len(res.Call.Models) != 1 || res.Call.Tools["read_file"] != 1 {
		t.Errorf("call = %+v", res.Call)
	}
}

// TestExecute_PartialUsageOnTimeout: a call cut off before its result keeps the usage of its
// finished steps.
func TestExecute_PartialUsageOnTimeout(t *testing.T) {
	isolateTemp(t)
	fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{Stdout: toolStream, ExitCode: -1}}, Errs: []error{context.DeadlineExceeded}}
	res, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m", Authority: domain.AuthorityRead, WorkingDir: t.TempDir()})
	var pe *apperr.ProviderError
	if !errors.As(err, &pe) || pe.Kind != apperr.FailureTimeout {
		t.Fatalf("got %v", err)
	}
	if res.Usage == nil || !res.Usage.Partial || res.Usage.InputTokens != 130 {
		t.Errorf("usage = %+v", res.Usage)
	}
}

// TestExecute_FailureKinds: the strings of SPEC §1.7 classify a failure; anything else stays
// FailureExit.
func TestExecute_FailureKinds(t *testing.T) {
	isolateTemp(t)
	for name, tc := range map[string]struct {
		res    execution.ProcessResult
		kind   apperr.FailureKind
		detail string
	}{
		"quota code": {
			execution.ProcessResult{ExitCode: 1, Stderr: `AGY_ERROR: {"short_error":"quota exceeded","status":"FAILED_PRECONDITION","error_code":"NON_RETRYABLE_QUOTA_EXCEEDED","code_kind":"QUOTA","retryable":false,"error_id":"e1"}`},
			apperr.FailureRateLimit, "quota exceeded",
		},
		"resource exhausted": {
			execution.ProcessResult{ExitCode: 1, Stderr: "Warning: x\n" + `AGY_ERROR: {"short_error":"too many requests","status":"RESOURCE_EXHAUSTED","error_code":429,"retryable":true}` + "\n"},
			apperr.FailureRateLimit, "status RESOURCE_EXHAUSTED",
		},
		"quota in the result": {
			execution.ProcessResult{Stdout: `{"type":"result","status":"ERROR","response":"","error":"NON_RETRYABLE_QUOTA_EXCEEDED"}`},
			apperr.FailureRateLimit, "quota",
		},
		"signed out": {
			execution.ProcessResult{ExitCode: 1, Stderr: "Error: authentication required\n"},
			apperr.FailureAuth, "agy login",
		},
		"signed out in AGY_ERROR": {
			execution.ProcessResult{ExitCode: 1, Stderr: `AGY_ERROR: {"short_error":"Authentication required","status":"UNAUTHENTICATED"}`},
			apperr.FailureAuth, "agy login",
		},
		"other AGY_ERROR": {
			execution.ProcessResult{ExitCode: 1, Stderr: `AGY_ERROR: {"short_error":"model not found","status":"NOT_FOUND","error_id":"e9"}`},
			apperr.FailureExit, "model not found, status NOT_FOUND, error id e9",
		},
		"unseen status stays exit": {
			execution.ProcessResult{ExitCode: 1, Stderr: `AGY_ERROR: {"short_error":"denied","status":"UNAUTHENTICATED"}`},
			apperr.FailureExit, "status UNAUTHENTICATED",
		},
		"soft deny stays exit": {
			execution.ProcessResult{Stdout: `{"type":"result","status":"SUCCESS","response":"","denied_actions":["write_file"]}`},
			apperr.FailureExit, "denied actions",
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{tc.res}}
			_, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m", Authority: domain.AuthorityRead, WorkingDir: t.TempDir()})
			var pe *apperr.ProviderError
			if !errors.As(err, &pe) {
				t.Fatalf("got %v", err)
			}
			if pe.Kind != tc.kind || !strings.Contains(pe.Detail, tc.detail) {
				t.Errorf("kind %q, detail %q; want %q, %q", pe.Kind, pe.Detail, tc.kind, tc.detail)
			}
		})
	}
}
