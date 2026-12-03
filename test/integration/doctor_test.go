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
			installFakeProviders(t, "claude", "gemini")
			invocationsLog := filepath.Join(t.TempDir(), "invocations.log")
			t.Setenv("INVOCATIONS_LOG", invocationsLog)

			jev := startJev(t, scriptBugfixMedium())
			opts := defaultConfigOptions()
			opts.jevURL = jev.URL()
			opts.providers.Research = "codex"
			opts.providers.Review = "gemini"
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
				`provider "gemini" cannot enforce`,
				"skip  provider CLIs  needs: dependencies",
				"of 8 checks failed",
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
