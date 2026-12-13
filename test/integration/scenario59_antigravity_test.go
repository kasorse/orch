package integration

import (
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
