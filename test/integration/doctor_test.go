package integration

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/exitcode"
	"github.com/kasorse/orch/internal/testutil/fakeexec"
)

// The doctor does not stop at the first failure (MVP.md §55.1): a missing executable and an
// authority its provider cannot enforce are both reported, the check that needs the first is
// skipped, and the exit code is the first failure's. `validate` is the same command.
func TestDoctor_ReportsEveryFailure(t *testing.T) {
	for _, command := range []string{"doctor", "validate"} {
		t.Run(command, func(t *testing.T) {
			repoDir := fakeexec.InitGitFixture(t)
			installFakeProviders(t, "claude", "agy")
			invocationsLog := filepath.Join(t.TempDir(), "invocations.log")
			t.Setenv("INVOCATIONS_LOG", invocationsLog)

			jev := startJev(t, scriptBugfixMedium())
			opts := defaultConfigOptions()
			opts.jevURL = jev.URL()
			opts.providers.Research = "codex" // not installed, and cannot enforce web
			configPath := writeConfig(t, t.TempDir(), opts)

			stdout, _, err := runOrchestrator(t, repoDir, configPath, command)

			var depErr *apperr.DependencyError
			if !errors.As(err, &depErr) || exitcode.FromError(err) != exitcode.ConfigOrDependency {
				t.Fatalf("expected the dependency failure first (exit 2), got %T: %v", err, err)
			}
			for _, want := range []string{
				"ok    config ",
				"fail  dependencies   ",
				`"codex"`,
				"warn  sandbox ",
				"fail  authorities    ",
				`provider "codex" cannot enforce the "web" authority required by "research"`,
				"skip  provider CLIs  needs: dependencies",
				"ok    git ",
				"of 10 checks failed",
			} {
				if !strings.Contains(stdout, want) {
					t.Errorf("stdout lacks %q:\n%s", want, stdout)
				}
			}
			if got := invocations(t, invocationsLog); len(got) != 0 {
				t.Errorf("expected no CLI invocations, got %v", got)
			}
			if got := jev.Bodies(); len(got) != 0 {
				t.Errorf("expected no Jev decision requests, got %d", len(got))
			}
		})
	}
}

// Jira and GitLab are reached only with doctor --network (MVP.md §55.1): without it no request
// goes to either; with it each answers, and a refused credential fails its check naming the
// variable, never its value.
func TestDoctor_NetworkReachesJiraAndGitLab(t *testing.T) {
	repoDir := fakeexec.InitGitFixture(t)
	installFakeProviders(t, "claude", "codex", "agy")
	jev := startJev(t, scriptBugfixMedium())
	j := startListenJira(t)
	gl := startGitLabAPI(t)
	opts := defaultConfigOptions()
	opts.jevURL = jev.URL()
	opts.jira = &jiraOptions{baseURL: j.URL()}
	opts.extraYAML += "\ngitlab:\n  base_url: https://" + fakeexec.GitLabHost + "\n  allowed_groups: [team]\n  api_token_env: GITLAB_READ_TOKEN\n"
	configPath := writeConfig(t, t.TempDir(), opts)

	stdout, _, err := runOrchestrator(t, repoDir, configPath, "doctor")
	if err != nil {
		t.Fatalf("doctor: %v\n%s", err, stdout)
	}
	if n := j.requestCount(); n != 0 {
		t.Errorf("doctor without --network sent %d Jira requests", n)
	}
	if p := gl.Paths(); len(p) != 0 {
		t.Errorf("doctor without --network sent GitLab requests %v", p)
	}
	for _, want := range []string{"ok    git ", "warn  runs ignored ", "git does not ignore .orchestrator/"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "  jira ") || strings.Contains(stdout, "  gitlab ") {
		t.Errorf("doctor without --network reports jira or gitlab:\n%s", stdout)
	}

	stdout, _, err = runOrchestrator(t, repoDir, configPath, "doctor", "--network")
	if err != nil {
		t.Fatalf("doctor --network: %v\n%s", err, stdout)
	}
	for _, want := range []string{"ok    jira           " + j.URL() + " answers as " + listenBot, "ok    gitlab         ", "active, read-only"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}

	const wrongJira, wrongGitLab = "wrong-jira-value", "wrong-gitlab-value"
	t.Setenv("JIRA_API_TOKEN", wrongJira)
	t.Setenv("GITLAB_READ_TOKEN", wrongGitLab)
	stdout, stderr, err := runOrchestrator(t, repoDir, configPath, "doctor", "--network")
	if err == nil {
		t.Fatalf("doctor --network with refused credentials passed:\n%s", stdout)
	}
	for _, want := range []string{"fail  jira ", "JIRA_API_TOKEN", "fail  gitlab ", "GITLAB_READ_TOKEN", "2 of "} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	for _, secret := range []string{wrongJira, wrongGitLab} {
		if strings.Contains(stdout+stderr, secret) {
			t.Errorf("the output carries a credential's value %q", secret)
		}
	}
	if got := jev.Bodies(); len(got) != 0 {
		t.Errorf("expected no Jev decision requests, got %d", len(got))
	}
}
