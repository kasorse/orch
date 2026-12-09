package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const acceptanceYAML = `version: 2
acceptance:
  when:
    labels: [ai-qa]
  project: HnBI/pim/pim-qa
  check:
    command: "sh acceptance/check.sh"
`

func TestLoad_AcceptanceDefaults(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, acceptanceYAML))
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.Acceptance
	if a == nil {
		t.Fatal("acceptance not loaded")
	}
	if a.CheckTimeout != 30*time.Minute || !a.RedFirst || a.MaxFixes != 2 || a.Instructions != "" || a.InstructionsText != "" {
		t.Errorf("defaults: %+v", a)
	}
	if a.TestsService() != "pim-qa" || a.Project != "HnBI/pim/pim-qa" || len(a.Labels) != 1 || a.CheckCommand != "sh acceptance/check.sh" {
		t.Errorf("values: %+v", a)
	}
	if p := validateAcceptance(*a, nil); len(p) != 0 {
		t.Errorf("problems: %v", p)
	}
	full := validConfig()
	full.Acceptance = a
	if err := Validate(full); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

// Without the section nothing changes.
func TestLoad_AcceptanceAbsent(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, "version: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Acceptance != nil {
		t.Errorf("acceptance = %+v, want nil", cfg.Acceptance)
	}
	if err := Validate(validConfig()); err != nil {
		t.Errorf("a config without acceptance: %v", err)
	}
}

// The example's acceptance section is commented; with its lines uncommented (the instructions file
// written beside it) the file still loads and validates.
func TestLoad_ExampleAcceptanceSectionIsValid(t *testing.T) {
	raw, err := os.ReadFile("../../orchestrator.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	uncommented, inBlock := 0, false
	for _, line := range strings.Split(string(raw), "\n") {
		switch {
		case line == "# acceptance:":
			inBlock = true
		case inBlock && !strings.HasPrefix(line, "#   "):
			inBlock = false
		}
		if inBlock {
			line = strings.TrimPrefix(line, "# ")
			uncommented++
		}
		out = append(out, line)
	}
	if uncommented < 8 {
		t.Fatalf("found only %d acceptance lines in the example", uncommented)
	}
	path := writeTempConfig(t, strings.Join(out, "\n"))
	dir := filepath.Join(filepath.Dir(path), "acceptance")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pim-qa.md"), []byte("rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load example with the acceptance lines uncommented: %v", err)
	}
	if cfg.Acceptance == nil || cfg.Acceptance.InstructionsText != "rules\n" {
		t.Fatalf("acceptance = %+v", cfg.Acceptance)
	}
	if err := Validate(cfg); err != nil {
		t.Errorf("example with the acceptance lines uncommented must pass Validate: %v", err)
	}
}

func TestLoad_AcceptanceExplicitValues(t *testing.T) {
	src := acceptanceYAML + "  red_first: false\n  max_fixes: 0\n"
	src = strings.Replace(src, `    command: "sh acceptance/check.sh"`+"\n", `    command: "sh acceptance/check.sh"`+"\n    timeout: 1h\n", 1)
	cfg, err := Load(writeTempConfig(t, src))
	if err != nil {
		t.Fatal(err)
	}
	if a := cfg.Acceptance; a.RedFirst || a.MaxFixes != 0 || a.CheckTimeout != time.Hour {
		t.Errorf("explicit values: %+v", a)
	}
}

func TestLoad_AcceptanceUnknownKeys(t *testing.T) {
	for name, src := range map[string]string{
		"acceptance":       strings.Replace(acceptanceYAML, "acceptance:\n", "acceptance:\n  repo: x\n", 1),
		"acceptance.when":  strings.Replace(acceptanceYAML, "  when:\n", "  when:\n    jql: x\n", 1),
		"acceptance.check": strings.Replace(acceptanceYAML, "  check:\n", "  check:\n    env: x\n", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeTempConfig(t, src)); err == nil {
				t.Fatal("expected a schema error")
			}
		})
	}
}

// acceptance.instructions is relative to the file, read at load, at most 16 KiB of text.
func TestLoad_AcceptanceInstructions(t *testing.T) {
	path := writeTempConfig(t, acceptanceYAML+"  instructions: acceptance/pim-qa.md\n")
	dir := filepath.Dir(path)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "acceptance.instructions") {
		t.Fatalf("a missing file: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "acceptance"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "acceptance", "pim-qa.md")
	if err := os.WriteFile(file, []byte("Never weaken a test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Acceptance.InstructionsText != "Never weaken a test.\n" {
		t.Errorf("text = %q", cfg.Acceptance.InstructionsText)
	}

	if err := os.WriteFile(file, []byte(strings.Repeat("x", MaxAcceptanceInstructions+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("a file over 16 KiB: %v", err)
	}
	if err := os.WriteFile(file, []byte("a\x00b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "not UTF-8 text") {
		t.Errorf("a binary file: %v", err)
	}

	abs := writeTempConfig(t, acceptanceYAML+"  instructions: "+file+"\n")
	if _, err := Load(abs); err == nil || !strings.Contains(err.Error(), "relative to the configuration file") {
		t.Errorf("an absolute path: %v", err)
	}
}

func TestValidateAcceptance(t *testing.T) {
	valid := func() AcceptanceConfig {
		return AcceptanceConfig{Labels: []string{"ai-qa"}, Project: "HnBI/pim/pim-qa", CheckCommand: "sh check.sh", CheckTimeout: 30 * time.Minute, RedFirst: true, MaxFixes: 2}
	}
	tests := []struct {
		name   string
		mutate func(*AcceptanceConfig)
		want   string
	}{
		{"no labels", func(a *AcceptanceConfig) { a.Labels = nil }, "acceptance.when.labels is required"},
		{"a label with a space", func(a *AcceptanceConfig) { a.Labels = []string{"ai qa"} }, "acceptance.when.labels[0]"},
		{"a project of one segment", func(a *AcceptanceConfig) { a.Project = "pim-qa" }, "acceptance.project"},
		{"a project with ..", func(a *AcceptanceConfig) { a.Project = "HnBI/../pim-qa" }, "acceptance.project"},
		{"no command", func(a *AcceptanceConfig) { a.CheckCommand = " " }, "acceptance.check.command is required"},
		{"timeout too short", func(a *AcceptanceConfig) { a.CheckTimeout = 30 * time.Second }, "acceptance.check.timeout"},
		{"timeout too long", func(a *AcceptanceConfig) { a.CheckTimeout = 3 * time.Hour }, "acceptance.check.timeout"},
		{"negative fixes", func(a *AcceptanceConfig) { a.MaxFixes = -1 }, "acceptance.max_fixes"},
		{"too many fixes", func(a *AcceptanceConfig) { a.MaxFixes = 6 }, "acceptance.max_fixes"},
		{"an env_pass wildcard", func(a *AcceptanceConfig) { a.CheckEnvPass = []string{"DB_*"} }, "acceptance.check.env_pass[0]"},
		{"an env_pass of the config's credential", func(a *AcceptanceConfig) { a.CheckEnvPass = []string{"JIRA_API_TOKEN"} }, "is a credential this config names"},
		{"an env_pass of ORCH_", func(a *AcceptanceConfig) { a.CheckEnvPass = []string{"ORCH_TICKET"} }, "acceptance.check.env_pass[0]"},
		{"an env_pass of the parent session", func(a *AcceptanceConfig) { a.CheckEnvPass = []string{"CLAUDE_PID"} }, "acceptance.check.env_pass[0]"},
		{"too many env_pass", func(a *AcceptanceConfig) {
			for i := range 17 {
				a.CheckEnvPass = append(a.CheckEnvPass, fmt.Sprintf("V%d", i))
			}
		}, "at most 16 names"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := valid()
			tt.mutate(&a)
			p := validateAcceptance(a, []string{"JIRA_API_TOKEN"})
			if len(p) != 1 || !strings.Contains(p[0], tt.want) {
				t.Fatalf("problems = %q, want one naming %q", p, tt.want)
			}
		})
	}
	edge := valid()
	edge.CheckTimeout, edge.MaxFixes = time.Minute, 5
	edge.CheckEnvPass = []string{"DB_PASSWORD", "RBAC_PRIVATE_KEY"} // credentials are what it is for
	if p := validateAcceptance(edge, nil); len(p) != 0 {
		t.Errorf("the bounds are inclusive: %q", p)
	}
}

// Each cross-check of SPEC §1 with the listener's configuration names its key.
func TestAcceptanceListenerProblems(t *testing.T) {
	listenerCfg := func() Config {
		l := validListener()
		l.Pipeline = &ListenerPipeline{MaxFixes: 2, Timeout: 2 * time.Hour}
		l.Labels.Stages = map[string][]string{"ai-quick": {"development", "testing"}}
		g := validGitLab()
		g.APITokenEnv = "GITLAB_READ_TOKEN"
		g.AllowedGroups = []string{"HnBI/pim"}
		return Config{Listener: &l, GitLab: &g}
	}
	acc := func() AcceptanceConfig {
		return AcceptanceConfig{Labels: []string{"ai-qa"}, Project: "HnBI/pim/pim-qa", CheckCommand: "sh check.sh", CheckTimeout: 30 * time.Minute, MaxFixes: 2}
	}
	if p := AcceptanceListenerProblems(acc(), listenerCfg(), "sku-master", "HnBI/pim/sku-master"); len(p) != 0 {
		t.Fatalf("a valid pair: %q", p)
	}
	tests := []struct {
		name    string
		acc     func(*AcceptanceConfig)
		lis     func(*Config)
		service string
		project string
		want    string
	}{
		{name: "no pipeline loop", lis: func(c *Config) { c.Listener.Pipeline = nil }, want: "acceptance needs listener.pipeline"},
		{name: "no api token", lis: func(c *Config) { c.GitLab.APITokenEnv = "" }, want: "acceptance needs gitlab.api_token_env"},
		{name: "outside the allowed groups", acc: func(a *AcceptanceConfig) { a.Project = "other/pim-qa" }, want: "acceptance.project \"other/pim-qa\" is not under gitlab.allowed_groups"},
		{name: "a group prefix that is not a whole segment", acc: func(a *AcceptanceConfig) { a.Project = "HnBI/pimx/pim-qa" }, want: "is not under gitlab.allowed_groups"},
		{name: "the service's own project", project: "HnBI/pim/pim-qa", service: "other", want: "acceptance.project \"HnBI/pim/pim-qa\" is the service's own project"},
		{name: "the service's own name", service: "pim-qa", want: "is the service's own project"},
		{name: "the query label", acc: func(a *AcceptanceConfig) { a.Labels = []string{"ai-run"} }, want: "acceptance.when.labels \"ai-run\" is listener.query.label"},
		{name: "the restart label", acc: func(a *AcceptanceConfig) { a.Labels = []string{"ai-restart"} }, want: "is listener.labels.restart"},
		{name: "a stages label", acc: func(a *AcceptanceConfig) { a.Labels = []string{"ai-quick"} }, want: "is a key of listener.labels.stages"},
		{name: "the service prefix", acc: func(a *AcceptanceConfig) { a.Labels = []string{"service:qa"} }, want: "starts with listener.labels.service_prefix"},
		{name: "the project prefix", acc: func(a *AcceptanceConfig) { a.Labels = []string{"gitlab:qa"} }, want: "starts with listener.labels.project_prefix"},
		{name: "the ref prefix", acc: func(a *AcceptanceConfig) { a.Labels = []string{"ref:qa"} }, want: "starts with listener.labels.ref_prefix"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, l := acc(), listenerCfg()
			if tt.acc != nil {
				tt.acc(&a)
			}
			if tt.lis != nil {
				tt.lis(&l)
			}
			service, project := tt.service, tt.project
			if service == "" {
				service = "sku-master"
			}
			p := AcceptanceListenerProblems(a, l, service, project)
			if len(p) != 1 || !strings.Contains(p[0], tt.want) {
				t.Fatalf("problems = %q, want one with %q", p, tt.want)
			}
		})
	}
	// Without a listener section every listener check fails, and none panics.
	if p := AcceptanceListenerProblems(acc(), Config{}, "sku-master", ""); len(p) != 3 {
		t.Errorf("no listener: %q", p)
	}
}
