package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/exitcode"
	"github.com/kasorse/orch/internal/testutil/fakeexec"
)

// orchestrator init writes a config for the stack it finds, which passes Validate; a second init
// changes nothing and exits 2; --stdout writes no file; no stack and no --test-command is refused;
// the doctor on a missing config names init (MVP.md §55.2).
func TestInit(t *testing.T) {
	repoDir := fakeexec.InitGitFixture(t)
	configPath := filepath.Join(repoDir, "orchestrator.yaml")

	stdout, _, err := runOrchestrator(t, repoDir, configPath, "doctor")
	if exitcode.FromError(err) != exitcode.ConfigOrDependency || !strings.Contains(stdout, "orchestrator init") {
		t.Fatalf("doctor without a config: %v\n%s", err, stdout)
	}

	// No stack and no --test-command: refused, nothing written.
	empty := t.TempDir()
	emptyConfig := filepath.Join(empty, "orchestrator.yaml")
	_, _, err = runOrchestrator(t, empty, emptyConfig, "init")
	if exitcode.FromError(err) != exitcode.ConfigOrDependency || !strings.Contains(err.Error(), "--test-command") {
		t.Fatalf("init with no stack: %v", err)
	}
	if _, statErr := os.Stat(emptyConfig); !os.IsNotExist(statErr) {
		t.Fatalf("init with no stack wrote %s", emptyConfig)
	}

	// The fixture is a Go module.
	stdout, _, err = runOrchestrator(t, repoDir, configPath, "init", "--stdout")
	if err != nil || !strings.Contains(stdout, `command: "go test ./..."  # from go.mod`) {
		t.Fatalf("init --stdout: %v\n%s", err, stdout)
	}
	if _, statErr := os.Stat(configPath); !os.IsNotExist(statErr) {
		t.Fatalf("init --stdout wrote %s", configPath)
	}

	stdout, _, err = runOrchestrator(t, repoDir, configPath, "init")
	if err != nil || !strings.Contains(stdout, "wrote ") || !strings.Contains(stdout, "go (go.mod)") || !strings.Contains(stdout, "next:   orchestrator doctor") {
		t.Fatalf("init: %v\n%s", err, stdout)
	}
	written, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := config.Validate(cfg); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	_, _, err = runOrchestrator(t, repoDir, configPath, "init", "--test-command", "make test")
	if exitcode.FromError(err) != exitcode.ConfigOrDependency || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("init over an existing config: %v", err)
	}
	if again, _ := os.ReadFile(configPath); string(again) != string(written) {
		t.Error("init over an existing config changed it")
	}
}
