package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/repository"
)

// runs ignored answers from .gitignore before the first run too, when .orchestrator/runs does not
// exist yet and the pattern is a directory-only one.
func TestCheckRunsIgnored(t *testing.T) {
	for _, tc := range []struct {
		gitignore string
		ignored   bool
	}{
		{"", false},
		{".orchestrator/\n", true},
		{".orchestrator/runs/\n", true},
		{"/.orchestrator\n", true},
	} {
		dir := t.TempDir()
		if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(tc.gitignore), 0o644); err != nil {
			t.Fatal(err)
		}
		executor := execution.NewOSProcessExecutor()
		got := checkRunsIgnored(context.Background(), &repository.Repository{Dir: dir, Executor: executor}, executor)
		if ignored := len(got.warns) == 0; ignored != tc.ignored {
			t.Errorf(".gitignore %q: ignored %v, want %v (%+v)", tc.gitignore, ignored, tc.ignored, got)
		}
	}
	if got := checkRunsIgnored(context.Background(), nil, nil); !got.hidden {
		t.Errorf("outside a repository: want hidden, got %+v", got)
	}
}
