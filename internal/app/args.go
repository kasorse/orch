package app

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/story"
)

// checkStoryTaskFlags refuses the hidden --story-task where it does not belong: outside run,
// and with anything else that says what the task is or where it runs (specs/story/SPEC.md
// §11.1). The input file gives the text, the stages are the policy's plus development, and the
// run is always a worktree run. Nothing has been created when this answers.
func checkStoryTaskFlags(cli cliArgs, rest []string) error {
	switch {
	case rest[0] != "run":
		return &apperr.ConfigError{Msg: "--story-task is only valid with run"}
	case len(cli.stages) > 0:
		return &apperr.ConfigError{Msg: "--story-task cannot be combined with --stage"}
	case cli.jiraRef != "":
		return &apperr.ConfigError{Msg: "--story-task cannot be combined with --jira"}
	case cli.isolation != "":
		return &apperr.ConfigError{Msg: "--story-task cannot be combined with --" + cli.isolation + ": a story task always runs in a worktree"}
	case len(rest) > 1:
		return &apperr.ConfigError{Msg: "--story-task cannot be combined with task text: the text is in the task input"}
	}
	return nil
}

// cliArgs is the command line after parseArgs.
type cliArgs struct {
	configPath string
	// configGiven is whether --config was given; without it the config is orchestrator.yaml of
	// the directory the command works in (story run: the story home).
	configGiven bool
	// mode is empty if --mode was not given - the caller then runs the interactive
	// mode-select prompt.
	mode domain.RunMode
	// verbose is --verbose (spec §11 Q5: the sole verbosity switch - no config key or env
	// var).
	verbose bool
	// jiraRef is --jira's value: an issue key or its URL (specs/jira/SPEC.md §6).
	jiraRef string
	// storyTaskFile is the hidden --story-task's value: the task input file of a story's child
	// run (specs/story/SPEC.md §11.1).
	storyTaskFile string
	// help is --help or -h anywhere: print helpText and run nothing.
	help bool
	// storyNoPush is the hidden validate --story-no-push: story run checks a service of a story
	// with story.push: false, which needs no remote (specs/delivery-push §3).
	storyNoPush bool
	// network is doctor --network: reach Jira and GitLab with the configured credentials.
	network bool
	// testCommand and toStdout are init's --test-command and --stdout.
	testCommand string
	toStdout    bool
	// stages are the --stage values, parsed, in the order given (specs/stage-select/SPEC.md
	// §4); empty means the decision layer chooses.
	stages []domain.Stage
	// allowRedTests is --allow-red-tests: the task is to make failing tests pass, so a red
	// pre-run test does not stop the run (specs/hardening/SPEC.md §8.4).
	allowRedTests bool
	// isolation is "inplace" for --inplace or "worktree" for --worktree: this run's
	// isolation whatever execution.isolation says (specs/worktree/SPEC.md §6); empty if
	// neither was given.
	isolation string
	// claudeAuth is --claude-auth (auto, api or login); empty if not given
	// (specs/claude-auth/SPEC.md §6).
	claudeAuth string
	// codexAuth is --codex-auth (auto, api or login); empty if not given.
	codexAuth string
	// repos are the --repo values, in the order given and without duplicates: the services of
	// story plan, instead of those the task names (specs/story/SPEC.md §7.1).
	repos []string
	// retry is --retry's value, a task ID: story run abandons that task's run and dispatches it
	// again on the next attempt's branch (specs/story/SPEC.md §10.2).
	retry string
	// parallel is --parallel's value, 1..8: how many ready tasks story run runs at once, in place
	// of story.max_parallel; 0 if not given (specs/parallel-story/SPEC.md §2).
	parallel int
	// output is --output's value, "json" or empty: the one result line on stdout (specs/delivery/SPEC.md
	// §11.2).
	output string
	// base and head are --base and --head: the refs of `review`, which reviews
	// merge-base(base, head)..head (specs/delivery/SPEC.md §12.1); empty if not given.
	base, head string
	// reviewTask is --task's value: the task text of `review`; empty if not given.
	reviewTask string
	// rest are the positional arguments.
	rest []string
}

// parseArgs pulls --config/--config=X, --mode/--mode=X, --claude-auth/--claude-auth=X,
// --codex-auth/--codex-auth=X, --output/--output=X, --jira/--jira=X, --retry/--retry=X, --base/--base=X, --head/--head=X,
// --task/--task=X, the hidden --story-task/--story-task=X (--listener-task is refused, listenerTaskGone), the repeatable
// --stage/--stage=X and --repo/--repo=X, --allow-red-tests, --inplace and --verbose/-v out of args, in any position, and returns them
// with the remaining positional arguments.
func parseArgs(args []string) (cliArgs, error) {
	cli := cliArgs{configPath: defaultConfigPath}
	// value returns the flag's value from "--flag=X" or the next argument.
	value := func(i *int, name string) (string, error) {
		if v, ok := strings.CutPrefix(args[*i], name+"="); ok {
			return v, nil
		}
		if *i+1 >= len(args) {
			return "", fmt.Errorf("%s requires a value", name)
		}
		*i++
		return args[*i], nil
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--config" || strings.HasPrefix(arg, "--config="):
			v, err := value(&i, "--config")
			if err != nil {
				return cliArgs{}, err
			}
			cli.configPath, cli.configGiven = v, true
		case arg == "--mode" || strings.HasPrefix(arg, "--mode="):
			v, err := value(&i, "--mode")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.mode, err = domain.ParseRunMode(v); err != nil {
				return cliArgs{}, err
			}
		case arg == "--claude-auth" || strings.HasPrefix(arg, "--claude-auth="):
			if cli.claudeAuth != "" {
				return cliArgs{}, fmt.Errorf("--claude-auth given twice")
			}
			v, err := value(&i, "--claude-auth")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.claudeAuth, err = config.ParseClaudeAuth(v); err != nil {
				return cliArgs{}, err
			}
		case arg == "--codex-auth" || strings.HasPrefix(arg, "--codex-auth="):
			if cli.codexAuth != "" {
				return cliArgs{}, fmt.Errorf("--codex-auth given twice")
			}
			v, err := value(&i, "--codex-auth")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.codexAuth, err = config.ParseCodexAuth(v); err != nil {
				return cliArgs{}, err
			}
		case arg == "--jira" || strings.HasPrefix(arg, "--jira="):
			if cli.jiraRef != "" {
				return cliArgs{}, fmt.Errorf("--jira given twice")
			}
			v, err := value(&i, "--jira")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.jiraRef = strings.TrimSpace(v); cli.jiraRef == "" {
				return cliArgs{}, fmt.Errorf("--jira requires an issue key or URL")
			}
		case arg == "--story-task" || strings.HasPrefix(arg, "--story-task="):
			if cli.storyTaskFile != "" {
				return cliArgs{}, fmt.Errorf("--story-task given twice")
			}
			v, err := value(&i, "--story-task")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.storyTaskFile = v; cli.storyTaskFile == "" {
				return cliArgs{}, fmt.Errorf("--story-task requires a file")
			}
		case arg == "--listener-task" || strings.HasPrefix(arg, "--listener-task="):
			return cliArgs{}, errors.New(listenerTaskGone)
		case arg == "--stage" || strings.HasPrefix(arg, "--stage="):
			v, err := value(&i, "--stage")
			if err != nil {
				return cliArgs{}, err
			}
			parsed, err := parseStageFlags([]string{v})
			if err != nil {
				return cliArgs{}, err
			}
			if !slices.Contains(cli.stages, parsed[0]) {
				cli.stages = append(cli.stages, parsed[0])
			}
		case arg == "--repo" || strings.HasPrefix(arg, "--repo="):
			v, err := value(&i, "--repo")
			if err != nil {
				return cliArgs{}, err
			}
			if v = strings.TrimSpace(v); v == "" {
				return cliArgs{}, fmt.Errorf("--repo requires a service name")
			}
			if !slices.Contains(cli.repos, v) {
				cli.repos = append(cli.repos, v)
			}
		case arg == "--retry" || strings.HasPrefix(arg, "--retry="):
			if cli.retry != "" {
				return cliArgs{}, fmt.Errorf("--retry given twice")
			}
			v, err := value(&i, "--retry")
			if err != nil {
				return cliArgs{}, err
			}
			if !story.ValidID(v) {
				return cliArgs{}, fmt.Errorf("--retry requires a task ID (two capital letters and two digits, like RF02), got %q", v)
			}
			cli.retry = v
		case arg == "--parallel" || strings.HasPrefix(arg, "--parallel="):
			if cli.parallel != 0 {
				return cliArgs{}, fmt.Errorf("--parallel given twice")
			}
			v, err := value(&i, "--parallel")
			if err != nil {
				return cliArgs{}, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < config.MinStoryMaxParallel || n > config.MaxStoryMaxParallel {
				return cliArgs{}, fmt.Errorf("--parallel requires a number from %d to %d, got %q", config.MinStoryMaxParallel, config.MaxStoryMaxParallel, v)
			}
			cli.parallel = n
		case arg == "--output" || strings.HasPrefix(arg, "--output="):
			if cli.output != "" {
				return cliArgs{}, fmt.Errorf("--output given twice")
			}
			v, err := value(&i, "--output")
			if err != nil {
				return cliArgs{}, err
			}
			if v != outputJSON {
				return cliArgs{}, fmt.Errorf("--output must be %s, got %q", outputJSON, v)
			}
			cli.output = v
		case arg == "--base" || strings.HasPrefix(arg, "--base="):
			if cli.base != "" {
				return cliArgs{}, fmt.Errorf("--base given twice")
			}
			v, err := value(&i, "--base")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.base = v; cli.base == "" {
				return cliArgs{}, fmt.Errorf("--base requires a ref")
			}
		case arg == "--head" || strings.HasPrefix(arg, "--head="):
			if cli.head != "" {
				return cliArgs{}, fmt.Errorf("--head given twice")
			}
			v, err := value(&i, "--head")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.head = v; cli.head == "" {
				return cliArgs{}, fmt.Errorf("--head requires a ref")
			}
		case arg == "--task" || strings.HasPrefix(arg, "--task="):
			if cli.reviewTask != "" {
				return cliArgs{}, fmt.Errorf("--task given twice")
			}
			v, err := value(&i, "--task")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.reviewTask = v; strings.TrimSpace(cli.reviewTask) == "" {
				return cliArgs{}, fmt.Errorf("--task requires the text of the task")
			}
		case arg == "--allow-red-tests":
			cli.allowRedTests = true
		case arg == "--story-no-push":
			cli.storyNoPush = true
		case arg == "--network":
			cli.network = true
		case arg == "--stdout":
			cli.toStdout = true
		case arg == "--test-command" || strings.HasPrefix(arg, "--test-command="):
			v, err := value(&i, "--test-command")
			if err != nil {
				return cliArgs{}, err
			}
			if cli.testCommand = v; strings.TrimSpace(v) == "" {
				return cliArgs{}, fmt.Errorf("--test-command requires a command")
			}
		case arg == "--inplace" || arg == "--worktree":
			mode := strings.TrimPrefix(arg, "--")
			if cli.isolation != "" && cli.isolation != mode {
				return cliArgs{}, errors.New("--inplace and --worktree cannot be combined")
			}
			cli.isolation = mode
		case arg == "--verbose" || arg == "-v":
			cli.verbose = true
		case arg == "--help" || arg == "-h":
			cli.help = true
		default:
			cli.rest = append(cli.rest, arg)
		}
	}
	return cli, nil
}
