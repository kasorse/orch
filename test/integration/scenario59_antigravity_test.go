package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasorse/orch/internal/testutil/fakeexec"
)

// Scenario 59 (specs/antigravity/SPEC.md §1): a workflow with implement and review routed to
// antigravity completes through the fake agy. Each call runs as its authority's agent with the
// prompt on stdin, never in argv, and the settings that deny the call's own directory.
func TestScenario59_AntigravityImplementAndReview(t *testing.T) {
	repoDir := fakeexec.InitGitFixture(t)
	installFakeProviders(t, "claude", "codex", "agy")

	responsesDir := t.TempDir()
	argsDir := t.TempDir()
	envDir := t.TempDir()
	promptsDir := t.TempDir()
	invocationsLog := filepath.Join(t.TempDir(), "invocations.log")
	writeResponse(t, responsesDir, "investigate", readOnlyResponse)
	writeResponse(t, responsesDir, "implement", implementResponse)
	writeResponse(t, responsesDir, "review", reviewPassResponse)

	t.Setenv("FAKE_RESPONSES_DIR", responsesDir)
	t.Setenv("FAKE_STATE_DIR", t.TempDir())
	t.Setenv("FAKE_ARGS_DIR", argsDir)
	t.Setenv("FAKE_ENV_DIR", envDir)
	t.Setenv("FAKE_PROMPTS_DIR", promptsDir)
	t.Setenv("INVOCATIONS_LOG", invocationsLog)
	t.Setenv("FAKE_IMPLEMENT_FIX_ON_CALL", "1")
	t.Setenv("FAKE_FIX_TARGET_FILE", filepath.Join(repoDir, "fixture.go"))
	t.Setenv("FAKE_FIX_CONTENT_FILE", writeFixedFixtureFile(t))

	opts := defaultConfigOptions()
	opts.jevURL = startJev(t, scriptBugfixMedium()).URL()
	opts.providers.Implement = "antigravity"
	opts.providers.Review = "antigravity"
	configPath := writeConfig(t, t.TempDir(), opts)

	stdout, stderr, err := runOrchestrator(t, repoDir, configPath, "run", "fix Add() to add instead of subtract")
	if err != nil {
		t.Fatalf("run failed: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, "Run completed successfully.") {
		t.Errorf("expected success message in stdout, got:\n%s", stdout)
	}
	if got := invocations(t, invocationsLog); !equalStrings(got, []string{"investigate", "implement", "review"}) {
		t.Errorf("invocations = %v, want [investigate implement review]", got)
	}

	for action, authority := range map[string]string{"implement": "edit", "review": "read"} {
		data, err := os.ReadFile(filepath.Join(argsDir, action+".args"))
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		args := strings.Split(strings.TrimSpace(string(data)), "\n")
		joined := strings.Join(args, "\n")
		for _, want := range []string{"--input-format\nstream-json", "--output-format\nstream-json", "--model\nfake", "--agent\norch-" + authority, "--add-dir\n", "--settings\n"} {
			if !strings.Contains(joined, want) {
				t.Errorf("%s: argv lacks %q:\n%s", action, want, joined)
			}
		}
		if strings.Contains(joined, "ACTION:") || strings.Contains(joined, "<prompt>") {
			t.Errorf("%s: the prompt is in argv:\n%s", action, joined)
		}
		callDir := agyArgAfter(args, "--add-dir")
		if !strings.HasPrefix(filepath.Base(callDir), "orch-agy-") {
			t.Errorf("%s: call dir %q", action, callDir)
		}
		if _, err := os.Stat(callDir); !os.IsNotExist(err) {
			t.Errorf("%s: the call directory %s was not removed: %v", action, callDir, err)
		}
		settings := agyArgAfter(args, "--settings")
		for _, want := range []string{`"command(*)"`, `"read_file(` + callDir + `)"`, `"write_file(` + callDir + `)"`, `"read_url(*)"`} {
			if !strings.Contains(settings, want) {
				t.Errorf("%s: settings lack %s: %s", action, want, settings)
			}
		}
		prompt, err := os.ReadFile(filepath.Join(promptsDir, action+".txt"))
		if err != nil || !strings.HasPrefix(string(prompt), "ACTION: "+action+"\n") {
			t.Errorf("%s: the fake did not decode the prompt from stdin: %q, %v", action, prompt, err)
		}
		if _, err := os.Stat(filepath.Join(envDir, action+".env")); err != nil {
			t.Errorf("%s: no environment recorded: %v", action, err)
		}
	}

	// Implement speaks MCP on agy, so it always gets replace from the orch server (SPEC §1.5):
	// the server in its agent, the allow rule and no mcp(*) deny in its settings. Review gets
	// no server, and mcp(*) stays denied.
	implementAgent := readFile(t, filepath.Join(argsDir, "implement.agent"))
	assertContains(t, "the implement agent", implementAgent, `mcpServers: [{"name":"orch"`, `"mcp-verify","--dir"`, "call_mcp_tool")
	implementSettings := agyArgAfter(strings.Split(readFile(t, filepath.Join(argsDir, "implement.args")), "\n"), "--settings")
	assertContains(t, "the implement settings", implementSettings, `"mcp(orch/replace)"`)
	assertNotContains(t, "the implement settings", implementSettings, `"mcp(*)"`)
	assertNotContains(t, "the review agent", readFile(t, filepath.Join(argsDir, "review.agent")), "mcpServers")
	assertContains(t, "the review settings", agyArgAfter(strings.Split(readFile(t, filepath.Join(argsDir, "review.args")), "\n"), "--settings"), `"mcp(*)"`)

	// run.json records each antigravity call's usage and call report, as for the other providers.
	assertAgyUsageRecorded(t, repoDir, "implement", "review")
}

// agyRunJSON is the part of run.json that says what each call used.
type agyRunJSON struct {
	Executions []struct {
		Action   string `json:"action"`
		Provider *struct {
			Provider string `json:"provider"`
		} `json:"provider"`
		Usage *struct {
			InputTokens  int64   `json:"input_tokens"`
			OutputTokens int64   `json:"output_tokens"`
			CostUSD      float64 `json:"cost_usd"`
			Turns        int     `json:"turns"`
		} `json:"usage"`
		Call *struct {
			PromptBytes int `json:"prompt_bytes"`
			Models      []struct {
				Model string `json:"model"`
			} `json:"models"`
		} `json:"call"`
	} `json:"executions"`
}

// assertAgyUsageRecorded checks that the executions of actions ran on antigravity and that
// run.json holds the fake agy's usage (10 in, 5 out, one turn, no cost) and its model.
func assertAgyUsageRecorded(t *testing.T, repoDir string, actions ...string) {
	t.Helper()
	var run agyRunJSON
	if err := json.Unmarshal([]byte(readFile(t, runJSONPath(t, repoDir))), &run); err != nil {
		t.Fatal(err)
	}
	for _, action := range actions {
		found := false
		for _, e := range run.Executions {
			if e.Action != action {
				continue
			}
			found = true
			if e.Provider == nil || e.Provider.Provider != "antigravity" {
				t.Errorf("%s: provider = %+v, want antigravity", action, e.Provider)
			}
			if e.Usage == nil || e.Usage.InputTokens != 10 || e.Usage.OutputTokens != 5 || e.Usage.Turns != 1 || e.Usage.CostUSD != 0 {
				t.Errorf("%s: usage = %+v, want 10 in, 5 out, 1 turn, no cost", action, e.Usage)
			}
			if e.Call == nil || e.Call.PromptBytes == 0 || len(e.Call.Models) != 1 || e.Call.Models[0].Model != "fake" {
				t.Errorf("%s: call = %+v, want the prompt's size and the model of agy's init", action, e.Call)
			}
		}
		if !found {
			t.Errorf("run.json has no %s execution", action)
		}
	}
}

// Verify on antigravity (SPEC §1.5, MVP.md §44.3): the implement session's agent holds the orch
// server and its settings allow run_tests, run_check and replace. The fake agy refuses the call
// otherwise (FAKE_AGY_MCP_SERVER); it does not start the server, so no verify call is recorded.
func TestScenario59_AntigravityVerify(t *testing.T) {
	repoDir := fakeexec.InitGitFixture(t)
	v := newVerifyRun(t, repoDir, "", func(o *configOptions) { o.providers.Implement = "antigravity" })
	t.Setenv("FAKE_AGY_MCP_SERVER", "orch")

	stdout, stderr, err := runOrchestrator(t, repoDir, v.cfg, append(implementAndTest, "fix Add in fixture.go")...)
	mustSucceed(t, stdout, stderr, err)

	run := loadQL(t, repoDir)
	if run.Status != "completed" || !equalStrings(run.actions(), []string{"implement", "test"}) {
		t.Fatalf("status = %s, executions = %v\nstdout:\n%s\nstderr:\n%s", run.Status, run.actions(), stdout, stderr)
	}
	if got := run.Executions[0].VerifyCalls; len(got) != 0 {
		t.Errorf("verify_calls = %+v: the fake agy never starts the server", got)
	}

	agent := readFile(t, filepath.Join(v.argsDir, "implement.agent"))
	assertContains(t, "the implement agent", agent, `mcpServers: [{"name":"orch"`, `"mcp-verify","--dir"`, "orch-verify-", "inheritMcp: false",
		`tools: ["read_file","edit_file","write_file"]`, "call_mcp_tool, ServerName <server> and ToolName <tool>")
	settings := argAfter(v.args(t, "implement"), "--settings")
	assertContains(t, "the implement settings", settings, `"mcp(orch/run_tests)"`, `"mcp(orch/run_check)"`, `"mcp(orch/replace)"`, `"command(*)"`)
	assertNotContains(t, "the implement settings", settings, `"mcp(*)"`)
	assertContains(t, "the implement prompt", v.prompt(t, "implement", 1), "mcp__orch__run_tests", "mcp__orch__run_check")
	assertAgyUsageRecorded(t, repoDir, "implement")
}

func agyArgAfter(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

// The doctor checks agy's sign-in for a config that routes to antigravity (SPEC §1.8): signed
// in is a passing check, signed out a failed one with the hint agy login.
func TestScenario59_DoctorChecksAgySignIn(t *testing.T) {
	repoDir := fakeexec.InitGitFixture(t)
	installFakeProviders(t, "claude", "agy")
	invocationsLog := filepath.Join(t.TempDir(), "invocations.log")
	t.Setenv("INVOCATIONS_LOG", invocationsLog)
	opts := defaultConfigOptions()
	opts.jevURL = startJev(t, scriptBugfixMedium()).URL()
	opts.providers.Review = "antigravity"
	configPath := writeConfig(t, t.TempDir(), opts)

	stdout, _, err := runOrchestrator(t, repoDir, configPath, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, stdout)
	}
	for _, want := range []string{"ok    authorities ", "antigravity 1.5.30 (verified range >=1.5.30 <1.6.0)", "ok    agy sign-in    agy is signed in"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}

	t.Setenv("FAKE_AGY_SIGNED_IN", "0")
	stdout, _, err = runOrchestrator(t, repoDir, configPath, "doctor")
	if err == nil {
		t.Fatalf("doctor passed with agy signed out:\n%s", stdout)
	}
	for _, want := range []string{"fail  agy sign-in    ", "agy login"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if got := invocations(t, invocationsLog); len(got) != 0 {
		t.Errorf("the doctor made AI calls: %v", got)
	}
}
