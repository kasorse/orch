package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/config"
)

// The service's own file wins, then <configs_dir>/<service>/orchestrator.yaml; with neither (and
// no default_config) the error names the path that was looked for.
func TestConfigFor_ConfigsDir(t *testing.T) {
	wd := t.TempDir()
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("version: 2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	svc := filepath.Join(wd, "services", "sku-master")
	if err := os.MkdirAll(svc, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &listenRunner{wd: wd, lc: &config.ListenerConfig{ConfigsDir: "configs"}}

	want := filepath.Join(wd, "configs", "sku-master", "orchestrator.yaml")
	if _, err := r.configFor(svc); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("no config anywhere: got %v, want an error naming %s", err, want)
	}

	write(want)
	if got, err := r.configFor(svc); err != nil || got != want {
		t.Fatalf("configs_dir: got %q, %v; want %q", got, err, want)
	}

	own := filepath.Join(svc, "orchestrator.yaml")
	write(own)
	if got, err := r.configFor(svc); err != nil || got != own {
		t.Fatalf("own file: got %q, %v; want %q", got, err, own)
	}
}

// The service's acceptance section is checked against the listener's configuration before the run
// (specs/acceptance/SPEC.md §1); without the section, or with a file that does not load, nothing is
// said here.
func TestAcceptanceProblem(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "orchestrator.yaml")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lc := &config.ListenerConfig{
		Query:    config.ListenerQuery{Label: "ai-run"},
		Labels:   config.ListenerLabels{ServicePrefix: "service:", ProjectPrefix: "gitlab:", Restart: "ai-restart", RefPrefix: "ref:"},
		Pipeline: &config.ListenerPipeline{MaxFixes: 2, Timeout: time.Hour},
	}
	r := &listenRunner{lc: lc, cfg: config.Config{
		Listener: lc,
		GitLab:   &config.GitLabConfig{APITokenEnv: "GITLAB_READ_TOKEN", AllowedGroups: []string{"HnBI/pim"}},
	}}

	write("version: 2\n")
	if got := r.acceptanceProblem(path, "sku-master", ""); got != "" {
		t.Errorf("no acceptance: %q", got)
	}
	write("version: 2\nnot_a_key: 1\n")
	if got := r.acceptanceProblem(path, "sku-master", ""); got != "" {
		t.Errorf("a file that does not load: %q", got)
	}
	acceptance := "version: 2\nacceptance:\n  when: {labels: [%s]}\n  project: %s\n  check: {command: sh check.sh}\n"
	write(fmt.Sprintf(acceptance, "ai-qa", "HnBI/pim/pim-qa"))
	if got := r.acceptanceProblem(path, "sku-master", "HnBI/pim/sku-master"); got != "" {
		t.Errorf("a valid section: %q", got)
	}
	write(fmt.Sprintf(acceptance, "ai-run", "other/pim-qa"))
	got := r.acceptanceProblem(path, "sku-master", "")
	for _, want := range []string{"acceptance.when.labels \"ai-run\" is listener.query.label", "acceptance.project \"other/pim-qa\" is not under gitlab.allowed_groups"} {
		if !strings.Contains(got, want) {
			t.Errorf("problem %q lacks %q", got, want)
		}
	}
}

// A run the listener did not start refuses a configuration with acceptance.
func TestConsoleAcceptance(t *testing.T) {
	with := config.Config{Acceptance: &config.AcceptanceConfig{}}
	if err := consoleAcceptance(config.Config{}, nil, nil); err != nil {
		t.Errorf("without acceptance: %v", err)
	}
	if err := consoleAcceptance(with, nil, nil); err == nil || !strings.Contains(err.Error(), "acceptance needs the listener") {
		t.Errorf("a console run: %v", err)
	}
	if err := consoleAcceptance(with, nil, &reviseRequest{}); err == nil {
		t.Error("orchestrator revise is a console run")
	}
	if err := consoleAcceptance(with, &listenerTask{}, nil); err != nil {
		t.Errorf("the listener's run: %v", err)
	}
	if err := consoleAcceptance(with, nil, &reviseRequest{gitlab: &config.GitLabConfig{}}); err != nil {
		t.Errorf("the listener's fix run: %v", err)
	}
}
