package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/provider"
)

// okStream is a recorded successful turn, in the shape of SPEC §2 F2.
const okStream = `{"type":"init","cwd":"/repo","tools":["read_file","write_file","run_command"],"permission_mode":"request-review","model":"gemini-4-neon-low"}
{"type":"step_update","step_index":0,"state":"DONE","step_type":"model","usage":{"input_tokens":120,"output_tokens":8}}
{"type":"result","status":"SUCCESS","response":"the answer","usage":{"input_tokens":120,"output_tokens":8},"num_turns":1,"denied_actions":[]}
`

// funcExecutor runs fn in place of a process, so a test can look at the call directory while
// the call is going on.
type funcExecutor struct {
	calls []execution.Spec
	fn    func(spec execution.Spec) (execution.ProcessResult, error)
}

func (f *funcExecutor) Run(_ context.Context, spec execution.Spec) (execution.ProcessResult, error) {
	f.calls = append(f.calls, spec)
	return f.fn(spec)
}

// isolateTemp points os.TempDir() at a fresh directory, so the orch-* entries a call lists are
// the test's own.
func isolateTemp(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	return tmp
}

func argValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func TestBuildArgs_Golden(t *testing.T) {
	const settings = `{"toolPermission":"request-review"}`
	for a, want := range map[domain.Authority][]string{
		domain.AuthorityNone: {"--input-format", "stream-json", "--output-format", "stream-json", "--model", "m",
			"--agent", "orch-none", "--add-dir", "/tmp/orch-agy-1", "--settings", settings},
		domain.AuthorityWeb: {"--input-format", "stream-json", "--output-format", "stream-json", "--model", "m",
			"--agent", "orch-web", "--add-dir", "/tmp/orch-agy-1", "--settings", settings},
		domain.AuthorityRead: {"--input-format", "stream-json", "--output-format", "stream-json", "--model", "m",
			"--agent", "orch-read", "--add-dir", "/tmp/orch-agy-1", "--settings", settings},
		domain.AuthorityEdit: {"--input-format", "stream-json", "--output-format", "stream-json", "--model", "m",
			"--agent", "orch-edit", "--add-dir", "/tmp/orch-agy-1", "--settings", settings},
	} {
		if got := buildArgs(a, "m", "", "/tmp/orch-agy-1", settings); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", a, got, want)
		}
	}
	got := buildArgs(domain.AuthorityRead, "m", "high", "/d", settings)
	want := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--model", "m", "--effort", "high",
		"--agent", "orch-read", "--add-dir", "/d", "--settings", settings}
	if !slices.Equal(got, want) {
		t.Errorf("with effort:\n got %q\nwant %q", got, want)
	}
}

func TestAgentFile_Golden(t *testing.T) {
	const tail = "inheritCustomizations: false\ninheritMcp: false\n"
	const body = "---\nYou work on the repository at /work/repo. Every relative path is relative to it.\nNever use any other workspace folder.\n"
	for a, tools := range map[domain.Authority]string{
		domain.AuthorityNone: `[]`,
		domain.AuthorityWeb:  `["search_web"]`,
		domain.AuthorityRead: `["read_file"]`,
		domain.AuthorityEdit: `["read_file","edit_file","write_file"]`,
	} {
		want := "---\n" +
			`name: "orch-` + string(a) + `"` + "\n" +
			`description: "orchestrator call, authority ` + string(a) + `"` + "\n" +
			"mainAgent: true\nsubagent: false\n" + tail +
			"tools: " + tools + "\n" + body
		if got := agentFile(a, "/work/repo", nil, nil); got != want {
			t.Errorf("%s:\n got:\n%s\nwant:\n%s", a, got, want)
		}
	}
}

func TestAgentFile_Rules(t *testing.T) {
	got := agentFile(domain.AuthorityRead, "/work/repo", []string{"/work/repo/AGENTS.md", "/work/repo/CLAUDE.md"}, nil)
	if !strings.Contains(got, "tools: [\"read_file\"]\nrules: [\"/work/repo/AGENTS.md\",\"/work/repo/CLAUDE.md\"]\n---\n") {
		t.Errorf("agent file:\n%s", got)
	}
}

func TestRepoRules(t *testing.T) {
	wd := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.md")
	for path, text := range map[string]string{
		filepath.Join(wd, "CLAUDE.md"): "# claude",
		filepath.Join(wd, "GEMINI.md"): "# gemini",
		outside:                        "outside",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A symlink could name any file of the machine: agy would read it as a rule, behind no deny rule.
	if err := os.Symlink(outside, filepath.Join(wd, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	for _, a := range []domain.Authority{domain.AuthorityRead, domain.AuthorityEdit} {
		want := []string{filepath.Join(wd, "GEMINI.md"), filepath.Join(wd, "CLAUDE.md")}
		if got := repoRules(a, wd, nil); !slices.Equal(got, want) {
			t.Errorf("%s: rules = %q, want %q", a, got, want)
		}
		if got := repoRules(a, wd, []string{"gemini.md"}); !slices.Equal(got, want[1:]) {
			t.Errorf("%s with GEMINI.md denied: rules = %q", a, got)
		}
	}
	for _, a := range []domain.Authority{domain.AuthorityNone, domain.AuthorityWeb} {
		if got := repoRules(a, wd, nil); got != nil {
			t.Errorf("%s gets rules %q", a, got)
		}
	}
	if got := repoRules(domain.AuthorityRead, t.TempDir(), nil); got != nil {
		t.Errorf("a repository without instruction files gets rules %q", got)
	}
}

func TestBuildSettings_Golden(t *testing.T) {
	entries := []string{"/tmp/orch-agy-1", "/tmp/orch-verify-2"}
	deny := []string{"/w/.env"}
	common := `"command(*)","unsandboxed(*)","execute_url(*)",`
	tail := `"read_file(/tmp/orch-agy-1)","write_file(/tmp/orch-agy-1)","read_file(/tmp/orch-verify-2)","write_file(/tmp/orch-verify-2)","read_file(/w/.env)"`
	for a, want := range map[domain.Authority]string{
		domain.AuthorityNone: `{"modelProvider":"","toolPermission":"request-review","agentMode":"","permissions":{"allow":[],"deny":[` + common +
			`"read_file(*)","write_file(*)","read_url(*)","mcp(*)",` + tail + `]}}`,
		domain.AuthorityWeb: `{"modelProvider":"","toolPermission":"request-review","agentMode":"","permissions":{"allow":[],"deny":[` + common +
			`"read_file(*)","write_file(*)","mcp(*)",` + tail + `]}}`,
		domain.AuthorityRead: `{"modelProvider":"","toolPermission":"request-review","agentMode":"","permissions":{"allow":[],"deny":[` + common +
			`"write_file(*)","read_url(*)","mcp(*)",` + tail + `]}}`,
		domain.AuthorityEdit: `{"modelProvider":"","toolPermission":"request-review","agentMode":"accept-edits","permissions":{"allow":[],"deny":[` + common +
			`"read_url(*)","write_file(/w/.git)","write_file(/w/.agents)","mcp(*)",` + tail + `]}}`,
	} {
		got := buildSettings(a, "/w", entries, deny, nil)
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", a, got, want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("%s: not JSON: %s", a, got)
		}
	}
}

func TestStreamInput(t *testing.T) {
	prompt := "ACTION: implement\nfix <a> & \"b\"\n"
	line := streamInput(prompt)
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("not one line: %q", line)
	}
	if !strings.HasPrefix(line, `{"event":"user","message":{"role":"user","content":[{"type":"text","text":"ACTION: implement\n`) {
		t.Errorf("unexpected line: %s", line)
	}
	var ev userEvent
	if err := json.Unmarshal([]byte(line), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Message.Content[0].Text != prompt {
		t.Errorf("round trip lost the prompt: %q", ev.Message.Content[0].Text)
	}
}

// TestExecute_TheCall runs each authority's call end to end against a stand-in process: the
// working directory, the prompt on stdin and never in argv, the agent file in the call
// directory, the call directory and every orch-* entry of the temporary directory denied, the
// read deny list expanded, and the directory removed on return.
func TestExecute_TheCall(t *testing.T) {
	tmp := isolateTemp(t)
	other := filepath.Join(tmp, "orch-verify-123")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tmp, "unrelated"), 0o700); err != nil {
		t.Fatal(err)
	}
	wd := t.TempDir()
	if err := os.WriteFile(filepath.Join(wd, ".env"), []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd, "CLAUDE.md"), []byte("# rules"), 0o600); err != nil {
		t.Fatal(err)
	}
	const prompt = "ACTION: review\nthe secret prompt text"

	for _, a := range []domain.Authority{domain.AuthorityNone, domain.AuthorityWeb, domain.AuthorityRead, domain.AuthorityEdit} {
		t.Run(string(a), func(t *testing.T) {
			var callDir, agent string
			fake := &funcExecutor{fn: func(spec execution.Spec) (execution.ProcessResult, error) {
				callDir = argValue(spec.Args, "--add-dir")
				data, err := os.ReadFile(filepath.Join(callDir, ".agents", "agents", "orch-"+string(a)+".md"))
				if err != nil {
					t.Errorf("the agent file is not there during the call: %v", err)
				}
				agent = string(data)
				return execution.ProcessResult{Stdout: okStream}, nil
			}}
			res, err := New(fake).Execute(context.Background(), provider.Request{
				Prompt: prompt, Model: "gemini-4-neon-low", Effort: "low", WorkingDir: wd, Authority: a,
				DenyRead: []string{".env"},
			})
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if res.Output != "the answer" {
				t.Errorf("Output = %q, want the result's response", res.Output)
			}
			spec := fake.calls[0]
			if spec.Executable != "agy" || spec.WorkingDir != wd || spec.Env == nil {
				t.Errorf("spec = %+v", spec)
			}
			if spec.Stdin != streamInput(prompt) {
				t.Errorf("stdin = %q", spec.Stdin)
			}
			for _, arg := range spec.Args {
				if strings.Contains(arg, "secret prompt") || strings.Contains(arg, "ACTION:") {
					t.Errorf("the prompt is in argv: %q", arg)
				}
			}
			if filepath.Dir(callDir) != tmp || !strings.HasPrefix(filepath.Base(callDir), "orch-agy-") {
				t.Errorf("call dir %q is not an orch-agy-* entry of %s", callDir, tmp)
			}
			var rules []string
			if a == domain.AuthorityRead || a == domain.AuthorityEdit {
				rules = []string{filepath.Join(wd, "CLAUDE.md")}
			}
			if agent != agentFile(a, wd, rules, nil) {
				t.Errorf("agent file:\n%s", agent)
			}
			if _, err := os.Stat(callDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the call directory was not removed: %v", err)
			}
			settings := argValue(spec.Args, "--settings")
			for _, want := range []string{
				"read_file(" + callDir + ")", "write_file(" + callDir + ")",
				"read_file(" + other + ")", "write_file(" + other + ")",
				"read_file(" + filepath.Join(wd, ".env") + ")",
			} {
				if !strings.Contains(settings, `"`+want+`"`) {
					t.Errorf("settings lack %s: %s", want, settings)
				}
			}
			if strings.Contains(settings, "unrelated") {
				t.Errorf("a non-orch entry of the temporary directory is denied: %s", settings)
			}
			if argValue(spec.Args, "--effort") != "low" || argValue(spec.Args, "--model") != "gemini-4-neon-low" {
				t.Errorf("args = %q", spec.Args)
			}
		})
	}
}

func TestExecute_ResultRules(t *testing.T) {
	isolateTemp(t)
	for name, tc := range map[string]struct {
		stdout, detail string
	}{
		"no result": {
			`{"type":"init","model":"m"}` + "\n", "no result event",
		},
		"no output at all": {"", "no result event"},
		"status": {
			`{"type":"result","status":"ERROR","response":"","error":{"message":"model overloaded"},"denied_actions":[]}`, `status "ERROR": model overloaded`,
		},
		"denied actions": {
			`{"type":"result","status":"SUCCESS","response":"","denied_actions":[{"tool":"write_file","path":"/home/u/x"}]}`, `denied actions the turn needed: {"tool":"write_file","path":"/home/u/x"}`,
		},
		"denied with a response": {
			`{"type":"result","status":"SUCCESS","response":"half done","denied_actions":["read_url"]}`, "denied actions the turn needed: read_url",
		},
		"empty response": {
			`{"type":"result","status":"SUCCESS","response":"  ","denied_actions":[]}`, "empty response",
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{Stdout: tc.stdout}}}
			_, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "ACTION: review\nsecret", Model: "m", Authority: domain.AuthorityRead, WorkingDir: t.TempDir()})
			var pe *apperr.ProviderError
			if !errors.As(err, &pe) {
				t.Fatalf("expected *apperr.ProviderError, got %T: %v", err, err)
			}
			if pe.Kind != apperr.FailureExit || !strings.Contains(pe.Detail, tc.detail) {
				t.Errorf("kind %q, detail %q, want %q", pe.Kind, pe.Detail, tc.detail)
			}
			assertNoPrompt(t, pe, "secret")
		})
	}
}

func assertNoPrompt(t *testing.T, pe *apperr.ProviderError, prompt string) {
	t.Helper()
	for _, arg := range pe.Args {
		if strings.Contains(arg, prompt) || strings.Contains(arg, "ACTION:") {
			t.Errorf("the prompt is in the error's Args: %q", arg)
		}
	}
	if pe.PromptBytes == 0 {
		t.Error("PromptBytes not set")
	}
}

func TestExecute_NonZeroExit(t *testing.T) {
	isolateTemp(t)
	fake := &execution.FakeProcessExecutor{
		Results: []execution.ProcessResult{{Stdout: "backend error", Stderr: "boom", ExitCode: 1}},
	}
	res, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x-prompt", Model: "pro", WorkingDir: t.TempDir(), Authority: domain.AuthorityEdit})
	var pe *apperr.ProviderError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *apperr.ProviderError, got %T", err)
	}
	if pe.Kind != apperr.FailureExit || pe.Executable != "agy" || pe.Stdout != "backend error" || pe.ExitCode != 1 {
		t.Errorf("unexpected error: %+v", pe)
	}
	assertNoPrompt(t, pe, "x-prompt")
	if res.Output != "backend error" || res.Stderr != "boom" {
		t.Errorf("expected populated result alongside error, got %+v", res)
	}
}

func TestExecute_RunErrors(t *testing.T) {
	isolateTemp(t)
	for _, tc := range []struct {
		err  error
		kind apperr.FailureKind
	}{
		{context.Canceled, apperr.FailureCancelled},
		{context.DeadlineExceeded, apperr.FailureTimeout},
		{&exec.Error{Name: "agy", Err: exec.ErrNotFound}, apperr.FailureSpawn},
	} {
		fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{ExitCode: -1}}, Errs: []error{tc.err}}
		_, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "pro", WorkingDir: t.TempDir(), Authority: domain.AuthorityRead})
		var pe *apperr.ProviderError
		if !errors.As(err, &pe) || pe.Kind != tc.kind {
			t.Errorf("%v: got %v", tc.err, err)
			continue
		}
		if pe.ExitCode != -1 {
			t.Errorf("%v: exit code %d, want -1 from the executor", tc.err, pe.ExitCode)
		}
	}
}

// TestClient_SupportsEveryAuthority: the four authorities of SPEC §1.4, MCP (SPEC §1.5), and
// the zero authority refused without a process.
func TestClient_SupportsEveryAuthority(t *testing.T) {
	c := New(&execution.FakeProcessExecutor{})
	for _, a := range []domain.Authority{domain.AuthorityNone, domain.AuthorityWeb, domain.AuthorityRead, domain.AuthorityEdit} {
		if !c.Supports(a) {
			t.Errorf("Supports(%q) = false, want true", a)
		}
	}
	if c.Supports("") {
		t.Error("the zero authority must not be supported")
	}
	if s, ok := provider.Client(c).(provider.MCPSupporter); !ok || !s.SupportsMCP() {
		t.Error("antigravity.Client must be a provider.MCPSupporter that supports MCP")
	}
	fake := &execution.FakeProcessExecutor{}
	_, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m"})
	var authErr *apperr.AuthorityError
	if !errors.As(err, &authErr) || len(fake.Calls) != 0 {
		t.Errorf("the zero authority: %v, %d calls", err, len(fake.Calls))
	}
}

// TestExecute_RefusesUserSettings: SPEC D6, behind the config's own refusal.
func TestExecute_RefusesUserSettings(t *testing.T) {
	fake := &execution.FakeProcessExecutor{}
	_, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m", Authority: domain.AuthorityRead,
		Extensions: provider.Extensions{UserSettings: true}})
	var authErr *apperr.AuthorityError
	if !errors.As(err, &authErr) || len(fake.Calls) != 0 {
		t.Errorf("user settings: %v, %d calls", err, len(fake.Calls))
	}
}

// TestClient_GetsNoClaudeAPIKey: the key the claude adapter forwards to the claude CLI is a
// credential variable (the app registers it at start-up), so no other provider inherits it
// (specs/claude-auth/SPEC.md §7).
func TestClient_GetsNoClaudeAPIKey(t *testing.T) {
	isolateTemp(t)
	execution.ScrubCredentials("ANTHROPIC_API_KEY")
	t.Setenv("ANTHROPIC_API_KEY", "ca06-stand-in-key")
	fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{Stdout: okStream}}}
	if _, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m", Authority: domain.AuthorityRead, WorkingDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	for _, kv := range fake.Calls[0].Env {
		if strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") {
			t.Errorf("the claude API key leaked to agy: %s", kv)
		}
	}
}

func TestClient_ScrubsParentSessionEnv(t *testing.T) {
	isolateTemp(t)
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", "/tmp/sock")
	fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{Stdout: okStream}}}
	if _, err := New(fake).Execute(context.Background(), provider.Request{Prompt: "x", Model: "m", Authority: domain.AuthorityRead, WorkingDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	env := fake.Calls[0].Env
	if env == nil {
		t.Fatal("expected an explicit environment, got nil (inherit)")
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "CLAUDECODE=") || strings.HasPrefix(kv, "CLAUDE_CODE_MESSAGING_SOCKET=") {
			t.Errorf("parent-session variable leaked: %s", kv)
		}
	}
}

func TestVersionRange(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"1.5.29", false}, {"1.5.30", true}, {"1.5.99", true}, {"1.6.0", false}, {"2.0.0", false},
		{"1.5.31-beta", false}, {"", false}, {"garbage", false}, {"1.5.30 (agy)", true},
	} {
		v, ok := parseVersion(tc.in)
		if got := ok && inVerifiedRange(v); got != tc.want {
			t.Errorf("%q: verified = %v, want %v", tc.in, got, tc.want)
		}
	}
	if got := New(nil).VerifiedRange(); got != ">=1.5.30 <1.6.0" {
		t.Errorf("VerifiedRange = %q", got)
	}
}

func TestCLIVersion(t *testing.T) {
	fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{Stdout: "1.5.30\n"}}}
	v, ok, err := New(fake).CLIVersion(context.Background())
	if err != nil || !ok || v != "1.5.30" {
		t.Errorf("got %q, %v, %v", v, ok, err)
	}
	if got := fake.Calls[0].Args; !slices.Equal(got, []string{"--version"}) || fake.Calls[0].Env == nil {
		t.Errorf("args = %q, env %v", got, fake.Calls[0].Env == nil)
	}
	fake = &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{ExitCode: 1}}}
	if _, _, err := New(fake).CLIVersion(context.Background()); err == nil {
		t.Error("non-zero exit must be an error")
	}
	fake = &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{Stdout: "1.6.2"}}}
	if _, ok, err := New(fake).CLIVersion(context.Background()); ok || err != nil {
		t.Errorf("1.6.2 must be unverified: %v, %v", ok, err)
	}
}

func TestSignedIn(t *testing.T) {
	fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{ExitCode: 0}, {ExitCode: 1}}}
	c := New(fake)
	if ok, err := c.SignedIn(context.Background()); !ok || err != nil {
		t.Errorf("exit 0: %v, %v", ok, err)
	}
	if ok, err := c.SignedIn(context.Background()); ok || err != nil {
		t.Errorf("exit 1: %v, %v", ok, err)
	}
	if got := fake.Calls[0].Args; !slices.Equal(got, []string{"login", "--status"}) {
		t.Errorf("args = %q", got)
	}
	fake = &execution.FakeProcessExecutor{Errs: []error{errors.New("boom")}}
	if _, err := New(fake).SignedIn(context.Background()); err == nil {
		t.Error("a CLI that cannot run must be an error")
	}
}

// The adapter reports no cost (SPEC D7).
func TestClient_IsNoCostReporter(t *testing.T) {
	if _, ok := provider.Client(New(nil)).(provider.CostReporter); ok {
		t.Error("antigravity.Client must not be a provider.CostReporter")
	}
	if _, ok := provider.Client(New(nil)).(provider.VersionVerifier); !ok {
		t.Error("antigravity.Client must be a provider.VersionVerifier")
	}
}

// No agy process gets a Gemini API key (SPEC D5): the sign-in's plan pays, never the API.
func TestCallEnvDropsAPIKeys(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "x")
	t.Setenv("GOOGLE_API_KEY", "x")
	t.Setenv("AGY_ADC_AUTH", "true")
	t.Setenv("AGY_KEEP_ME", "1")
	env := strings.Join(callEnv(), "\n")
	for _, name := range []string{"GEMINI_API_KEY=", "GOOGLE_API_KEY=", "AGY_ADC_AUTH="} {
		if strings.Contains(env, name) {
			t.Errorf("callEnv keeps %s", name)
		}
	}
	if !strings.Contains(env, "AGY_KEEP_ME=1") {
		t.Error("callEnv dropped an unrelated variable")
	}
}
