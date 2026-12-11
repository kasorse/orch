// This file defines and validates the optional acceptance section (specs/acceptance/SPEC.md §1):
// the end-to-end tests of a ticket, written first in another repository and run by Go against the
// deployed change. It lives in a service's run configuration; the listener reads it, a console run
// refuses it. Validate checks the section's shape; AcceptanceListenerProblems checks it against the
// listener's configuration, which only the listener has.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
)

// The defaults and bounds of acceptance (SPEC §1).
const (
	defaultAcceptanceCheckTimeout = 30 * time.Minute
	defaultAcceptanceMaxFixes     = 2
	minAcceptanceCheckTimeout     = time.Minute
	maxAcceptanceCheckTimeout     = 2 * time.Hour
	// maxAcceptanceMaxFixes equals listener.MaxAcceptanceFixes, which bounds the state's count.
	maxAcceptanceMaxFixes = 5
	// maxAcceptanceEnvPass bounds acceptance.check.env_pass.
	maxAcceptanceEnvPass = 16
	// MaxAcceptanceInstructions bounds the text of acceptance.instructions; run.json's copy of it
	// is bounded by the same constant.
	MaxAcceptanceInstructions = domain.MaxAcceptanceInstructions
	maxAcceptanceLabels       = 16
)

// acceptanceProjectPattern is <group>/<path>: at least two segments of letters, digits, _ . -.
var acceptanceProjectPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)

// AcceptanceConfig is the acceptance section. Absent (nil) is today's behaviour.
type AcceptanceConfig struct {
	// Labels are acceptance.when.labels: any of them on a ticket makes it an acceptance ticket.
	Labels []string
	// Project is the tests' repository, <group>/<path>; its service is the path's last segment.
	Project string
	// Instructions is the path as written, relative to the configuration file; "" for none.
	Instructions string
	// InstructionsText is the file's text, read by Load: the operator's text the write run gets.
	InstructionsText string
	// CheckCommand is the operator's command that runs the tests, as trusted as test.command.
	CheckCommand string
	CheckTimeout time.Duration
	// CheckEnvPass is acceptance.check.env_pass: variables the check alone gets beside the tests'
	// test environment, credentials included (an end-to-end test logs in to the deployed
	// environment); never the write run's test.command.
	CheckEnvPass []string
	// RedFirst runs the check before the service's run and wants it red (SPEC Q1).
	RedFirst bool
	// MaxFixes is how many acceptance fix runs a ticket gets (SPEC Q5).
	MaxFixes int
}

// TestsService is the service of the tests' repository: the project path's last segment (SPEC A2).
func (a AcceptanceConfig) TestsService() string {
	return a.Project[strings.LastIndex(a.Project, "/")+1:]
}

// UnmarshalYAML applies the defaults for absent keys; an explicit value, even a zero one, is kept
// so Validate can refuse it.
func (a *AcceptanceConfig) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var raw struct {
		When struct {
			Labels []string `yaml:"labels"`
		} `yaml:"when"`
		Project      string `yaml:"project"`
		Instructions string `yaml:"instructions"`
		Check        struct {
			Command string   `yaml:"command"`
			Timeout string   `yaml:"timeout"`
			EnvPass []string `yaml:"env_pass"`
		} `yaml:"check"`
		RedFirst *bool `yaml:"red_first"`
		MaxFixes *int  `yaml:"max_fixes"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	timeout, err := parseDurationField("acceptance.check.timeout", raw.Check.Timeout)
	if err != nil {
		return err
	}
	if raw.Check.Timeout == "" {
		timeout = defaultAcceptanceCheckTimeout
	}
	*a = AcceptanceConfig{
		Labels: raw.When.Labels, Project: raw.Project, Instructions: raw.Instructions,
		CheckCommand: raw.Check.Command, CheckTimeout: timeout, CheckEnvPass: raw.Check.EnvPass,
		RedFirst: raw.RedFirst == nil || *raw.RedFirst, MaxFixes: defaultAcceptanceMaxFixes,
	}
	if raw.MaxFixes != nil {
		a.MaxFixes = *raw.MaxFixes
	}
	return nil
}

// readInstructions reads acceptance.instructions relative to dir, the configuration file's
// directory: a text file of at most MaxAcceptanceInstructions bytes.
func (a *AcceptanceConfig) readInstructions(dir string) error {
	if a.Instructions == "" {
		return nil
	}
	p := a.Instructions
	if strings.TrimSpace(p) != p || hasControl(p) || filepath.IsAbs(p) {
		return apperr.NewConfigError(fmt.Sprintf("acceptance.instructions %q must be a path on one line, relative to the configuration file", p), nil)
	}
	path := filepath.Join(dir, filepath.FromSlash(p))
	info, err := os.Stat(path)
	if err != nil {
		return apperr.NewConfigError(fmt.Sprintf("acceptance.instructions %q cannot be read", p), err)
	}
	if !info.Mode().IsRegular() {
		return apperr.NewConfigError(fmt.Sprintf("acceptance.instructions %q is not a file", p), nil)
	}
	if info.Size() > MaxAcceptanceInstructions {
		return apperr.NewConfigError(fmt.Sprintf("acceptance.instructions %q is %d bytes, at most %d", p, info.Size(), MaxAcceptanceInstructions), nil)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return apperr.NewConfigError(fmt.Sprintf("acceptance.instructions %q cannot be read", p), err)
	}
	if len(data) > MaxAcceptanceInstructions {
		return apperr.NewConfigError(fmt.Sprintf("acceptance.instructions %q is %d bytes, at most %d", p, len(data), MaxAcceptanceInstructions), nil)
	}
	if !utf8.Valid(data) || slices.Contains(data, 0) {
		return apperr.NewConfigError(fmt.Sprintf("acceptance.instructions %q is not UTF-8 text", p), nil)
	}
	a.InstructionsText = string(data)
	return nil
}

// validAcceptanceProject reports whether p is <group>/<path> without a "." or ".." segment.
func validAcceptanceProject(p string) bool {
	return len(p) <= 255 && acceptanceProjectPattern.MatchString(p) && !hasDotSegment(p)
}

// validateAcceptance checks the acceptance section's shape (SPEC §1). It is part of Validate
// whenever the section is present.
func validateAcceptance(a AcceptanceConfig, credentials []string) []string {
	var problems []string
	if len(a.Labels) == 0 {
		problems = append(problems, "acceptance.when.labels is required (at least one label)")
	}
	if len(a.Labels) > maxAcceptanceLabels {
		problems = append(problems, fmt.Sprintf("acceptance.when.labels holds at most %d labels, got %d", maxAcceptanceLabels, len(a.Labels)))
	}
	for i, l := range a.Labels {
		if l == "" || len(l) > maxJiraLabel || strings.ContainsFunc(l, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
			problems = append(problems, fmt.Sprintf("acceptance.when.labels[%d] %q must be a Jira label: non-empty, at most %d bytes, without whitespace", i, l, maxJiraLabel))
		}
	}
	if !validAcceptanceProject(a.Project) {
		problems = append(problems, fmt.Sprintf("acceptance.project %q must be <group>/<path> of letters, digits, _ . - (no . or .. segment)", a.Project))
	}
	if strings.TrimSpace(a.CheckCommand) == "" {
		problems = append(problems, "acceptance.check.command is required")
	}
	if a.CheckTimeout < minAcceptanceCheckTimeout || a.CheckTimeout > maxAcceptanceCheckTimeout {
		problems = append(problems, fmt.Sprintf("acceptance.check.timeout must be between %s and %s, got %s",
			minAcceptanceCheckTimeout, maxAcceptanceCheckTimeout, a.CheckTimeout))
	}
	if len(a.CheckEnvPass) > maxAcceptanceEnvPass {
		problems = append(problems, fmt.Sprintf("acceptance.check.env_pass holds at most %d names, got %d", maxAcceptanceEnvPass, len(a.CheckEnvPass)))
	}
	for i, name := range a.CheckEnvPass {
		key := fmt.Sprintf("acceptance.check.env_pass[%d] %q", i, name)
		switch {
		case !envNameRE.MatchString(name):
			problems = append(problems, key+": must be an exact environment variable name (letters, digits, _; no wildcards)")
		case slices.Contains(credentials, name):
			problems = append(problems, key+": is a credential this config names; the check never gets it")
		case execution.IsParentSessionVar(name) || strings.HasPrefix(name, "ORCH_"):
			problems = append(problems, key+": is the orchestrator's or its parent session's; the check never gets it")
		}
	}
	if a.MaxFixes < 0 || a.MaxFixes > maxAcceptanceMaxFixes {
		problems = append(problems, fmt.Sprintf("acceptance.max_fixes must be between 0 and %d, got %d", maxAcceptanceMaxFixes, a.MaxFixes))
	}
	return problems
}

// AcceptanceListenerProblems are the checks of SPEC §1 that need the listener's configuration lc
// as well as the service's acceptance section a: the listener's pipeline loop and read-only API
// token, the tests' project under gitlab.allowed_groups and not the service's own (service is its
// name, project its path, "" when the ticket named none), and labels that mean nothing else to the
// listener. Each problem names its key.
func AcceptanceListenerProblems(a AcceptanceConfig, lc Config, service, project string) []string {
	var problems []string
	if lc.Listener == nil || lc.Listener.Pipeline == nil {
		problems = append(problems, "acceptance needs listener.pipeline: the check follows the merge request's green pipeline")
	}
	if lc.GitLab == nil || lc.GitLab.APITokenEnv == "" {
		problems = append(problems, "acceptance needs gitlab.api_token_env: the merge request's pipeline is read with the read-only API token")
	}
	var groups []string
	if lc.GitLab != nil {
		groups = lc.GitLab.AllowedGroups
	}
	if !underGroups(a.Project, groups) {
		problems = append(problems, fmt.Sprintf("acceptance.project %q is not under gitlab.allowed_groups", a.Project))
	}
	if (project != "" && strings.EqualFold(strings.TrimSuffix(project, ".git"), a.Project)) ||
		(service != "" && strings.EqualFold(service, a.TestsService())) {
		problems = append(problems, fmt.Sprintf("acceptance.project %q is the service's own project", a.Project))
	}
	if lc.Listener == nil {
		return problems
	}
	labels := lc.Listener.Labels
	for _, l := range a.Labels {
		key := fmt.Sprintf("acceptance.when.labels %q", l)
		switch {
		case l == lc.Listener.Query.Label:
			problems = append(problems, key+" is listener.query.label, which queues every ticket")
			continue
		case l == labels.Restart:
			problems = append(problems, key+" is listener.labels.restart")
			continue
		}
		if _, ok := labels.Stages[l]; ok {
			problems = append(problems, key+" is a key of listener.labels.stages")
			continue
		}
		for _, p := range []struct{ key, value string }{
			{"service_prefix", labels.ServicePrefix}, {"project_prefix", labels.ProjectPrefix}, {"ref_prefix", labels.RefPrefix},
		} {
			if p.value != "" && strings.HasPrefix(l, p.value) {
				problems = append(problems, fmt.Sprintf("%s starts with listener.labels.%s %q", key, p.key, p.value))
				break
			}
		}
	}
	return problems
}

// underGroups reports whether the project path is under one of the groups, by whole segments.
func underGroups(path string, groups []string) bool {
	if !validAcceptanceProject(path) {
		return false
	}
	for _, g := range groups {
		g = strings.Trim(g, "/")
		if g != "" && strings.HasPrefix(path, g+"/") {
			return true
		}
	}
	return false
}
