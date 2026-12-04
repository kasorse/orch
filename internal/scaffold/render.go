package scaffold

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Options is what Render needs besides the stacks; every field is a value, so the output is a
// function of its input.
type Options struct {
	// Version is the orchestrator's build version, Date the day (YYYY-MM-DD): the header's.
	Version, Date string
	// GOOS decides the sandbox: bwrap on linux, none elsewhere.
	GOOS string
	// TestCommand is --test-command: it replaces the detected test command; the checks stay.
	TestCommand string
}

// ErrNoTestCommand is Render's refusal when no stack gives a test command and none was given.
var ErrNoTestCommand = errors.New("no test command found: none of " + strings.Join(Looked, ", ") +
	" (or a package.json with scripts.test) is at the root; give one with --test-command \"<cmd>\"")

// Render writes the config: every section config.Validate requires, with the values of
// orchestrator.example.yaml (a CLI decision provider instead of Jev), and the stacks' test
// command, checks, binds and setup, each with the file it came from.
func Render(stacks []Stack, o Options) ([]byte, error) {
	var tests, testFrom, setups, setupFrom, found []string
	for _, s := range stacks {
		found = append(found, s.From)
		if s.Test != "" {
			tests, testFrom = append(tests, s.Test), append(testFrom, s.From)
		}
		if s.Setup != "" {
			setups, setupFrom = append(setups, s.Setup), append(setupFrom, s.From)
		}
	}
	test := strings.Join(tests, " && ")
	testComment := "# from " + strings.Join(testFrom, "; ")
	if o.TestCommand != "" {
		test, testComment = o.TestCommand, "# from --test-command"
	}
	if test == "" {
		return nil, ErrNoTestCommand
	}
	sandboxed := o.GOOS == "linux"

	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("# Written by orchestrator init %s on %s", o.Version, o.Date)
	if len(found) > 0 {
		w(" from %s", strings.Join(found, "; "))
	}
	w(".\n# Check the test command and the binds, then run `orchestrator doctor`. Every key is\n")
	w("# explained in orchestrator.example.yaml and docs/configuration.md.\n\n")
	w("version: 2\n\n")
	w(`# The workflow is decided by a CLI model answering the decision questions (no Jev key needed).
decision:
  provider: claude
  model: sonnet
  timeout: 120s
  complexity:
    primary: choice
    shadow: true
  on_failure: ask

translation:
  provider: claude
  model: haiku
  timeout: 60s

clarify:
  enabled: true
  provider: claude
  model: sonnet
  timeout: 120s
  docs: ["**/*.md"]
  max_bytes: 16384
  max_rounds: 2

policy:
  context_depth:
    project_threshold: 0.5
  clarify:
    threshold: 0.80
  complexity:
    cuts: {medium: 1.24, complex: 1.48}
  stages:
    thresholds: {research: 0.81, development: 0.81}
    force:
      medium: [investigation, review]
      complex: [investigation, review]

context:
  max_files: 20
  max_bytes: 24576
  extra_deny: []

actions:
  research:
    provider: claude
    model: sonnet
    effort: medium
  investigate:
    provider: claude
    model: sonnet
  implement:
    provider: claude
    model: opus
  review:
    provider: claude
    model: sonnet
    timeout: 20m

`)
	w("test:\n  command: %s  %s\n", strconv.Quote(test), testComment)
	if sandboxed {
		w("  sandbox: bwrap\n")
	} else {
		w("  # No bubblewrap on %s: the test command, which runs code a model wrote, reaches the\n", o.GOOS)
		w("  # network, $HOME and your files.\n  sandbox: none\n")
	}
	for _, kind := range []string{"ro", "rw"} {
		var lines []string
		for _, s := range stacks {
			binds := s.ROBinds
			if kind == "rw" {
				binds = s.RWBinds
			}
			for _, p := range binds {
				lines = append(lines, fmt.Sprintf("  - %s  # from %s", strconv.Quote(p), s.From))
			}
		}
		if len(lines) == 0 {
			continue
		}
		prefix := ""
		if !sandboxed {
			prefix = "# " // binds only apply under the sandbox
		}
		w("  %s%s_binds:\n", prefix, kind)
		for _, l := range lines {
			w("  %s%s\n", prefix, l)
		}
	}

	var checks []string
	for _, s := range stacks {
		for _, c := range s.Checks {
			name := c.Name
			if len(stacks) > 1 {
				name = s.Name + "-" + c.Name
			}
			checks = append(checks, fmt.Sprintf("  - {name: %s, command: %s}  # from %s", name, strconv.Quote(c.Command), s.From))
		}
	}
	if len(checks) > 0 {
		w("\nchecks:\n%s\n", strings.Join(checks, "\n"))
	}

	w(`
limits:
  max_steps: 12
  max_fix_iterations: 2

execution:
  timeout: 15m
  rate_limit_wait: 5m
`)
	if len(setups) > 0 {
		w("\nworktree:\n  setup: %s  # from %s\n", strconv.Quote(strings.Join(setups, " && ")), strings.Join(setupFrom, "; "))
	}
	w(`
security:
  require_clean_worktree: true
  protected_paths:
    - .claude/**
    - .mcp.json
    - .github/workflows/**
    - .gitlab-ci.yml
    - .envrc
    - .vscode/**
`)
	return []byte(b.String()), nil
}
