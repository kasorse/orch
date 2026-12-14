// Package app wires config, provider, translation, the decision provider, context
// collection, classification, repository, testexec, action, persistence, and workflow
// together into the orchestrator's CLI commands
// (version, validate, run, review, resume, story plan|run|status, decisions report|calibrate, runs report). This is the composition root - no other package
// constructs the full dependency graph.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/decision"
	"github.com/kasorse/orch/internal/decision/jev"
	"github.com/kasorse/orch/internal/decision/llm"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/interaction"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/logging"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/policy"
	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/report"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/story"
	"github.com/kasorse/orch/internal/tui"
	"github.com/kasorse/orch/internal/workflow"
)

// Version is the orchestrator's version as go build stamped it from the git tag: "0.5.0" on the
// tagged commit, "0.5.1-0.<time>-<commit>" after it, "+dirty" with uncommitted files. A program that
// embeds the module (embed.go) reports the version of github.com/kasorse/orch it requires.
var Version = buildVersion(debug.ReadBuildInfo())

// devVersion is Version when the build has none: go run, go test, a build outside git.
const devVersion = "dev"

func buildVersion(info *debug.BuildInfo, ok bool) string {
	if !ok {
		return devVersion
	}
	v := info.Main.Version
	if info.Main.Path != modulePath {
		v = ""
		for _, d := range info.Deps {
			if d.Path == modulePath {
				v = d.Version
				if d.Replace != nil {
					v = d.Replace.Version
				}
			}
		}
	}
	if v == "" || v == "(devel)" {
		return devVersion
	}
	return strings.TrimPrefix(v, "v")
}

const modulePath = "github.com/kasorse/orch"

const defaultConfigPath = "orchestrator.yaml"

const runsBaseDir = ".orchestrator/runs"

const usage = `usage: orchestrator [--config path] [--mode plan|manual|accept-edits|auto] [--claude-auth auto|api|login] [--codex-auth auto|api|login] [--output json] [--verbose] ` +
	`<version|init [--test-command "<cmd>"] [--stdout]|doctor [--network]|validate|run [--stage <name>]... [--allow-red-tests] [--inplace|--worktree] "<task>"|run --jira <KEY|URL> ["notes"]|review --base <ref> [--head <ref>] [--task "<text>"|--jira <KEY|URL>]|revise [--allow-red-tests] <KEY|MR-URL|run-id|branch> "<requirement>"|resume <run-id>|story plan [--jira <KEY|URL>] [--repo <name>]... "<task>"|story run <spec-dir> [--retry <ID>] [--parallel <N>]|story status <spec-dir>|jira listen [--once]|decisions report|decisions calibrate [--runs <dir>] [--min-runs N]|runs report [--dir <path>]|runs clean [--older-than <N>d | --unreadable] [--dry-run]|help>` +
	"\n(orchestrator --help lists the commands, the run modes and every flag)"

// Run parses args and dispatches to the requested subcommand. It never calls
// os.Exit - main.go is the sole exit point, mapping the returned error via
// exitcode.FromError.
//
// With --output json (run, resume, review) stdout gets exactly one line when Run returns, the
// result of specs/delivery/SPEC.md §11.2; everything else goes to stderr.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cli, err := parseArgs(args)
	if err != nil {
		return &apperr.ConfigError{Msg: err.Error()}
	}
	if cli.help || (len(cli.rest) > 0 && cli.rest[0] == "help") {
		fmt.Fprint(stdout, helpText)
		return nil
	}
	if cli.output == "" {
		return dispatch(ctx, cli, stdin, stdout, stderr)
	}
	if len(cli.rest) == 0 || !headlessCommand(cli.rest[0]) {
		return &apperr.ConfigError{Msg: "--output is only valid with run, resume and review"}
	}
	ctx, rec := withResultRecorder(ctx)
	// The reporter writes to what it is given as stdout: a writer that is no terminal makes it the
	// plain one, and it is stderr, so stdout stays the result line's alone.
	err = dispatch(ctx, cli, stdin, plainWriter{stderr}, stderr)
	writeResult(stdout, rec, err)
	return err
}

// plainWriter hides the file behind a writer, so that nothing takes it for a terminal.
type plainWriter struct{ io.Writer }

// dispatch runs the command parseArgs found.
func dispatch(ctx context.Context, cli cliArgs, stdin io.Reader, stdout, stderr io.Writer) error {
	rest := cli.rest
	if len(rest) == 0 {
		return &apperr.ConfigError{Msg: usage}
	}
	storySub := ""
	if rest[0] == "story" && len(rest) > 1 {
		storySub = rest[1]
	}
	storyPlanCmd := storySub == "plan"
	storyRunCmd := storySub == "run"
	doctorCmd := rest[0] == "doctor" || rest[0] == "validate"
	if cli.jiraRef != "" && rest[0] != "run" && rest[0] != "review" && !storyPlanCmd {
		return &apperr.ConfigError{Msg: "--jira is only valid with run and story plan"}
	}
	if rest[0] != "review" {
		switch {
		case cli.base != "":
			return &apperr.ConfigError{Msg: "--base is only valid with review"}
		case cli.head != "":
			return &apperr.ConfigError{Msg: "--head is only valid with review"}
		case cli.reviewTask != "":
			return &apperr.ConfigError{Msg: "--task is only valid with review"}
		}
	}
	if len(cli.repos) > 0 && !storyPlanCmd {
		return &apperr.ConfigError{Msg: "--repo is only valid with story plan"}
	}
	if cli.retry != "" && !storyRunCmd {
		return &apperr.ConfigError{Msg: "--retry is only valid with story run"}
	}
	if cli.parallel != 0 && !storyRunCmd {
		return &apperr.ConfigError{Msg: "--parallel is only valid with story run"}
	}
	if len(cli.stages) > 0 && rest[0] != "run" {
		return &apperr.ConfigError{Msg: "--stage is only valid with run"}
	}
	if cli.storyNoPush && !doctorCmd {
		return &apperr.ConfigError{Msg: "--story-no-push is only valid with doctor (validate)"}
	}
	if cli.network && !doctorCmd {
		return &apperr.ConfigError{Msg: "--network is only valid with doctor (validate)"}
	}
	if (cli.testCommand != "" || cli.toStdout) && rest[0] != "init" {
		return &apperr.ConfigError{Msg: "--test-command and --stdout are only valid with init"}
	}
	if cli.allowRedTests && rest[0] != "run" && rest[0] != "revise" {
		return &apperr.ConfigError{Msg: "--allow-red-tests is only valid with run and revise"}
	}
	if cli.isolation != "" && rest[0] != "run" {
		return &apperr.ConfigError{Msg: "--" + cli.isolation + " is only valid with run"}
	}
	if cli.claudeAuth != "" && rest[0] != "run" && rest[0] != "resume" && rest[0] != "review" && rest[0] != "revise" && !doctorCmd && rest[0] != "jira" && !storyRunCmd {
		return &apperr.ConfigError{Msg: "--claude-auth is only valid with run, resume, review, revise, doctor (validate), story run and jira listen"}
	}
	if cli.codexAuth != "" && rest[0] != "run" && rest[0] != "resume" && rest[0] != "review" && rest[0] != "revise" && !doctorCmd && rest[0] != "jira" && !storyRunCmd {
		return &apperr.ConfigError{Msg: "--codex-auth is only valid with run, resume, review, revise, doctor (validate), story run and jira listen"}
	}
	if cli.storyTaskFile != "" {
		if err := checkStoryTaskFlags(cli, rest); err != nil {
			return err
		}
	}

	switch rest[0] {
	case "version":
		fmt.Fprintf(stdout, "orchestrator version %s\n", Version)
		return nil
	case "init":
		if len(rest) > 1 {
			return &apperr.ConfigError{Msg: `usage: orchestrator [--config path] init [--test-command "<cmd>"] [--stdout]`}
		}
		return runInit(cli.configPath, cli.testCommand, cli.toStdout, stdout, stderr)
	case "doctor", "validate":
		return runDoctor(ctx, cli.configPath, cli.claudeAuth, cli.codexAuth, !cli.storyNoPush, cli.network, stdout)
	case "run":
		// With --jira the ticket is the task, and any text is the operator's notes on it.
		if cli.jiraRef == "" && cli.storyTaskFile == "" && len(rest) < 2 {
			return &apperr.ConfigError{Msg: `usage: orchestrator run [--stage <name>]... "<task description>"   or   orchestrator run --jira <KEY|URL> ["notes"]`}
		}
		if err := checkNotAStory(rest[1:]); err != nil {
			return err
		}
		if err := checkTerminal(cli.mode, stdin); err != nil {
			return err
		}
		dir, err := workingDir()
		if err != nil {
			return err
		}
		return runTask(ctx, dir, cli.configPath, strings.Join(rest[1:], " "), cli.jiraRef, cli.storyTaskFile, nil, nil, cli.stages, cli.allowRedTests, cli.isolation, cli.mode, cli.claudeAuth, cli.codexAuth, cli.verbose, stdin, stdout, stderr)
	case "revise":
		req, err := reviseArgs(rest, stdin)
		if err != nil {
			return err
		}
		if err := checkTerminal(cli.mode, stdin); err != nil {
			return err
		}
		dir, err := workingDir()
		if err != nil {
			return err
		}
		return runTask(ctx, dir, cli.configPath, req.Requirement, "", "", nil, &req, nil, cli.allowRedTests, "", cli.mode, cli.claudeAuth, cli.codexAuth, cli.verbose, stdin, stdout, stderr)
	case "review":
		if len(rest) != 1 {
			return &apperr.ConfigError{Msg: reviewUsage}
		}
		if err := checkTerminal(cli.mode, stdin); err != nil {
			return err
		}
		return reviewChange(ctx, reviewOptions{
			configPath: cli.configPath, base: cli.base, head: cli.head, task: cli.reviewTask, jiraRef: cli.jiraRef,
			mode: cli.mode, claudeAuth: cli.claudeAuth, codexAuth: cli.codexAuth, verbose: cli.verbose,
		}, stdin, stdout, stderr)
	case "resume":
		if len(rest) != 2 {
			return &apperr.ConfigError{Msg: `usage: orchestrator resume <run-id>   (the full ID, or a unique prefix of at least 8 characters)`}
		}
		if err := checkTerminal(cli.mode, stdin); err != nil {
			return err
		}
		dir, err := workingDir()
		if err != nil {
			return err
		}
		return resumeRun(ctx, dir, cli.configPath, rest[1], cli.mode, cli.claudeAuth, cli.codexAuth, cli.verbose, stdin, stdout, stderr)
	case "story":
		switch storySub {
		case "plan":
			// With --jira the ticket is the task, and any text is the operator's notes on it.
			request := strings.Join(rest[2:], " ")
			if cli.jiraRef == "" && strings.TrimSpace(request) == "" {
				return &apperr.ConfigError{Msg: storyPlanUsage}
			}
			return storyPlan(ctx, cli.configPath, request, cli.jiraRef, cli.repos, cli.verbose, stdout)
		case "run":
			if len(rest) != 3 {
				return &apperr.ConfigError{Msg: storyRunUsage}
			}
			return storyRun(ctx, rest[2], storyRunOptions{
				configPath: cli.configPath, explicitConfig: cli.configGiven, mode: cli.mode, claudeAuth: cli.claudeAuth, codexAuth: cli.codexAuth,
				retry: cli.retry, parallel: cli.parallel, verbose: cli.verbose,
			}, stdin, stdout, stderr)
		case "status":
			if len(rest) != 3 {
				return &apperr.ConfigError{Msg: storyStatusUsage}
			}
			return storyStatus(ctx, rest[2], stdout)
		}
		return &apperr.ConfigError{Msg: storyUsage}
	case "decisions":
		if len(rest) == 2 && rest[1] == "report" {
			return decisionsReport(stdout)
		}
		args, err := decisionsCalibrateArgs(rest[1:])
		if err != nil {
			return err
		}
		return decisionsCalibrate(stdout, args)
	case "runs":
		if len(rest) > 1 && rest[1] == "clean" {
			cleanOpts, err := runsCleanArgs(rest[2:])
			if err != nil {
				return err
			}
			return runsClean(ctx, stdout, cleanOpts)
		}
		dir, err := runsReportArgs(rest[1:])
		if err != nil {
			return err
		}
		return runsReport(stdout, dir)
	case "mcp-verify":
		// Hidden: not in the usage text. parseArgs has run, but --dir is not a global flag,
		// so it is still in rest.
		dir, err := mcpVerifyArgs(rest[1:])
		if err != nil {
			return err
		}
		return runMCPVerify(ctx, dir, stdin, stdout, stderr)
	case "jira":
		once, err := jiraListenArgs(cli, rest)
		if err != nil {
			return err
		}
		dir, err := listenDir(ctx)
		if err != nil {
			return err
		}
		return listen(ctx, dir, listenOptions{configPath: cli.configPath, once: once, claudeAuth: cli.claudeAuth, codexAuth: cli.codexAuth, verbose: cli.verbose, onStatus: listenStatusFunc(ctx)}, stderr)
	case "git-credential":
		// Hidden, like mcp-verify: git starts it as the listener's credential helper
		// (specs/jira-listener/SPEC.md §6.2), with the listener's --config.
		action, err := gitCredentialArgs(rest[1:])
		if err != nil {
			return err
		}
		return runGitCredential(action, cli.configPath, os.Getenv, stdin, stdout)
	default:
		return &apperr.ConfigError{Msg: fmt.Sprintf("unknown command %q", rest[0])}
	}
}

// dirKey carries the listener's working directory in a context (WithDir).
type dirKey struct{}

// WithDir returns a context for Run in which `jira listen` works in dir instead of the process's
// working directory (specs/embed/SPEC.md §4.1). It is no flag: the command line has none, and
// only the public package orchestrator.Listen sets it. Every other command ignores it.
func WithDir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, dirKey{}, dir)
}

// NewConfigError is a configuration error (exit 2) for the public package, which imports no
// other internal package than app and exitcode.
func NewConfigError(msg string) error { return &apperr.ConfigError{Msg: msg} }

// listenDir is the working directory of `jira listen`: the one WithDir put in ctx, else the
// process's.
func listenDir(ctx context.Context) (string, error) {
	if dir, ok := ctx.Value(dirKey{}).(string); ok && dir != "" {
		return dir, nil
	}
	return workingDir()
}

// workingDir is the directory a command that works on "this repository" takes as its own: the
// process's working directory, read once by the command's entry (dispatch) and handed down as a
// parameter. run and resume take it as dir (specs/embed/SPEC.md §2.1), so that the listener can call
// them for a service's directory; nothing below the entry reads the working directory.
func workingDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", &apperr.RepositoryError{Msg: "failed to determine working directory", Err: err}
	}
	return dir, nil
}

// runsDirOf is the runs directory of the repository at dir, for the store of a run or a resume. It is
// spelled relative (runsBaseDir) when dir is the directory the process is in, so that the paths a
// command reports (the run header, a failure's log path) read relative to it, as they always did
// for run and resume; for any other dir, the listener's service, it is under dir. The working
// directory is not read: os.Stat(".") names it, and os.SameFile compares.
func runsDirOf(dir string) string {
	if here, err := os.Stat("."); err == nil {
		if there, err := os.Stat(dir); err == nil && os.SameFile(here, there) {
			return runsBaseDir
		}
	}
	return filepath.Join(dir, runsBaseDir)
}

// checkNotAStory refuses `run story <dir>`: run would take it for the text of one task and do
// a whole spec in a single session. The tasks of a spec directory run with story run.
func checkNotAStory(text []string) error {
	if len(text) != 2 || text[0] != "story" {
		return nil
	}
	if info, err := os.Stat(text[1]); err != nil || !info.IsDir() {
		return nil
	}
	if info, err := os.Stat(filepath.Join(text[1], "tasks")); err == nil && info.IsDir() {
		return &apperr.ConfigError{Msg: fmt.Sprintf("run takes %q for the text of one task; to run the tasks of %s one by one, each in its own run: orchestrator story run %s",
			strings.Join(text, " "), text[1], logging.ShellWord(text[1]))}
	}
	return &apperr.ConfigError{Msg: fmt.Sprintf("run takes %q for the text of one task; %s has no tasks/ to run. Plan a story first: orchestrator story plan \"<request>\"",
		strings.Join(text, " "), text[1])}
}

// storyTaskReason is the reason decision.json gives development, and testing with it, for a
// story task (specs/story/SPEC.md §11.2).
const storyTaskReason = "story task"

// storyTaskPlannedReason is the reason decision.json gives research and investigation a
// story task turned off: its task file is already the plan.
const storyTaskPlannedReason = "story task: the task file is the plan"

// maxStoryTaskFileBytes bounds the task input file read: its text may be 32 KiB, which JSON can
// spell in up to six times as many bytes.
const maxStoryTaskFileBytes = 256 << 10

// readStoryTask reads and validates the task input file of run --story-task. It reads at most
// maxStoryTaskFileBytes, so a wrong path to a large file costs nothing.
func readStoryTask(path string) (story.TaskInput, error) {
	f, err := os.Open(path)
	if err != nil {
		return story.TaskInput{}, &apperr.ConfigError{Msg: "cannot read the story task input", Err: err}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStoryTaskFileBytes+1))
	if err != nil {
		return story.TaskInput{}, &apperr.ConfigError{Msg: "cannot read the story task input " + path, Err: err}
	}
	if len(data) > maxStoryTaskFileBytes {
		return story.TaskInput{}, &apperr.ConfigError{Msg: fmt.Sprintf("the story task input %s is over %d bytes", path, maxStoryTaskFileBytes)}
	}
	in, err := story.ParseTaskInput(data)
	if err != nil {
		return story.TaskInput{}, &apperr.ConfigError{Msg: fmt.Sprintf("%s: %v", path, err)}
	}
	return in, nil
}

// storyTaskSource is the task.source a story task records: who it is, its title, the fallback
// branch and the base it was asked to run from, so that a resume needs no story file. The branch
// the worktree is on is named when it is created (specs/delivery/SPEC.md §9.1) and recorded in
// worktree.branch.
func storyTaskSource(in story.TaskInput) *domain.TaskSource {
	return &domain.TaskSource{
		Kind: domain.TaskSourceStory, Story: in.Story, Task: in.Task, Attempt: in.Attempt, Jira: in.Jira, Title: in.Title,
		Branch: in.Branch, BaseRef: in.BaseRef, BaseBranch: in.BaseBranch,
	}
}

// checkStoryTarget refuses a story task whose base_ref is not a commit of repo or whose fallback
// branch exists already and will be the name used, before a run is created (specs/story/SPEC.md
// §11.1). With rules in the child's config (worktree.branch) the name is chosen when the worktree
// is created and may be another one, so a fallback that exists is refused there, only if it is used.
func checkStoryTarget(ctx context.Context, repo *repository.Repository, cfg config.Config, in story.TaskInput) error {
	if ok, err := repo.CommitExists(ctx, in.BaseRef); err != nil {
		return err
	} else if !ok {
		return &apperr.ConfigError{Msg: fmt.Sprintf("the story task's base_ref %s is not a commit in this repository", in.BaseRef)}
	}
	if b := cfg.Worktree.Branch; b.Template != "" || b.FromInstructions != nil {
		return nil
	}
	if exists, err := repo.BranchExists(ctx, in.Branch); err != nil {
		return err
	} else if exists {
		return &apperr.ConfigError{Msg: fmt.Sprintf("the story task's branch %s already exists; it is not reused. "+
			"Delete it (git branch -D %s), or dispatch a retry on another branch.", in.Branch, in.Branch)}
	}
	return nil
}

// sandboxProbeTimeout bounds the one bwrap run that checks the host can sandbox tests.
const sandboxProbeTimeout = 10 * time.Second

// loadAndValidateConfig runs the whole fail-fast chain (MVP.md §7, configChecks): the first
// failure returns and nothing after it runs. depOpts chooses the optional dependency checks
// from the loaded config (see config.DependencyOptions).
func loadAndValidateConfig(configPath, claudeAuthFlag, codexAuthFlag string, registry *provider.Registry, executor execution.ProcessExecutor, reporter *logging.ConsoleReporter, depOpts func(config.Config) config.DependencyOptions) (config.Config, map[string]domain.ProviderCLI, config.OrgSource, domain.ClaudeAuth, domain.CodexAuth, error) {
	reporter.ValidatingConfig()
	c := &chain{configPath: configPath, claudeAuthFlag: claudeAuthFlag, codexAuthFlag: codexAuthFlag,
		registry: registry, executor: executor, depOpts: depOpts, unverified: reporter.ProviderCLIUnverified}
	if _, err := walkChecks(context.Background(), c, configChecks(), true); err != nil {
		return config.Config{}, nil, config.OrgSource{}, domain.ClaudeAuth{}, domain.CodexAuth{}, err
	}
	reporter.ConfigValid()
	reporter.ClaudeAuth(c.auth.Line(), c.envLine, c.notices)
	if c.codexConfigured {
		reporter.CodexAuth(c.codexAuth.Line(), c.codexNotices)
	}
	return c.cfg, c.clis, c.org, c.auth, c.codexAuth, nil
}

// orgConfigEtcPath is where the machine-wide org file lives (specs/governance/SPEC.md §6.1);
// a variable so tests can point it elsewhere. No run writes it (specs/embed/SPEC.md §2.6: the
// package-level state of internal/app, action, execution and provider is read-only to a run, except
// the add-only name sets of internal/execution).
var orgConfigEtcPath = "/etc/orchestrator/org.yaml"

// SetOrgConfigEtcPath makes path the machine-wide org file location and returns a function that
// puts the previous one back. It exists for the integration tests, which run in another package
// and must never read the real /etc.
func SetOrgConfigEtcPath(path string) (restore func()) {
	previous := orgConfigEtcPath
	orgConfigEtcPath = path
	return func() { orgConfigEtcPath = previous }
}

// orgRef is the reference run.json records for org; nil when no org file applied.
func orgRef(org config.OrgSource) *domain.OrgConfigRef {
	if org.Path == "" {
		return nil
	}
	return &domain.OrgConfigRef{Path: org.Path, SHA256: org.SHA256}
}

// orgConfigChangedWarning is the resume warning for an org file that is not the one the run
// started under (specs/governance/SPEC.md §6.3).
const orgConfigChangedWarning = "org config changed since the run started (%s → %s); this resume runs under the current one"

// orgChangeWarning returns the warning for a resume whose org file differs from the run's
// start record, and "" when they are the same. Absent on either side counts as a change.
func orgChangeWarning(started, now *domain.OrgConfigRef) string {
	describe := func(r *domain.OrgConfigRef) string {
		if r == nil {
			return "none"
		}
		return r.SHA256
	}
	if describe(started) == describe(now) {
		return ""
	}
	return fmt.Sprintf(orgConfigChangedWarning, describe(started), describe(now))
}

// consoleAcceptance refuses a configuration with acceptance in a run the listener did not start
// (specs/acceptance/SPEC.md §1): the tests are written, checked and fixed only by the listener. The
// listener's runs are its ticket's (listenerIn) and its fix and review runs, which bring its gitlab
// section (reviseIn.gitlab); run, run --jira, a story task and orchestrator revise are refused.
func consoleAcceptance(cfg config.Config, listenerIn *listenerTask, reviseIn *reviseRequest) error {
	if cfg.Acceptance == nil || listenerIn != nil || (reviseIn != nil && reviseIn.gitlab != nil) {
		return nil
	}
	return &apperr.ConfigError{Msg: "acceptance needs the listener: a configuration with an acceptance section is run by " +
		"orchestrator jira listen only (specs/acceptance); use a configuration without it for this run"}
}

// noJiraDependencies is the dependency check of a command that does not fetch a ticket:
// a jira section's variables are not its concern (specs/jira/SPEC.md §7.2).
func noJiraDependencies(config.Config) config.DependencyOptions { return config.DependencyOptions{} }

// runTask runs a new task. text is the task typed on the command line or, with jiraRef
// (run --jira), the operator's notes on the ticket, which may be empty. With storyTaskFile (the
// hidden run --story-task) the task is the one that file describes (specs/story/SPEC.md §11); with
// listenerIn (the Jira listener's call, specs/embed/SPEC.md §2.1) it is the Jira ticket the listener
// rendered, passed as a value, and the run calls Jira not at all (specs/jira-listener/SPEC.md §7.2).
//
// dir is the repository the run works in: the run reads the working directory nowhere (the process's
// is the caller's, which for the listener is not the service's). The run's directory, the repository
// and the reporter's header come from it; configPath is resolved by the caller (the process's
// working directory for run, an absolute path for the listener).
func runTask(ctx context.Context, dir, configPath, text, jiraRef, storyTaskFile string, listenerIn *listenerTask, reviseIn *reviseRequest, stages []domain.Stage, allowRedTests bool, isolation string, mode domain.RunMode, claudeAuthFlag, codexAuthFlag string, verbose bool, stdin io.Reader, stdout, stderr io.Writer) error {
	reporter := newReporter(stdout, verbose)
	defer reporter.Finish()
	// Warnings on stderr go to the same terminal; routed through the reporter they stop
	// the spinner and step around the sidebar.
	stderr = reporter.Wrap(stderr)

	// The input is read and checked first: a malformed one creates no run, and costs no
	// validation chain.
	var storyIn *story.TaskInput
	if storyTaskFile != "" {
		in, err := readStoryTask(storyTaskFile)
		if err != nil {
			return err
		}
		storyIn = &in
		text = in.Text
	}
	if listenerIn != nil {
		text = listenerIn.Description
		// Before any provider is constructed: the variables the listener names are credentials
		// that no process of this run may inherit. The names only add to what the process
		// scrubs (execution.ScrubCredentials), as the listener registered them at its start.
		execution.ScrubCredentials(listenerIn.ScrubEnv...)
	}

	osExec := execution.NewOSProcessExecutor()
	registry := newRegistry(osExec)

	// Fail fast (MVP.md §7): the whole validation chain runs before any decision client
	// or translator exists and before any provider is called. With --jira it includes the
	// credential variables, and the reference is resolved before any request.
	cfg, clis, org, auth, codexAuth, err := loadAndValidateConfig(configPath, claudeAuthFlag, codexAuthFlag, registry, osExec, reporter,
		func(c config.Config) config.DependencyOptions {
			return config.DependencyOptions{
				Jira:   jiraRef != "" || jiraWriteDependencies(c, storyIn) || (reviseIn != nil && reviseJiraTarget(reviseIn.Target)),
				GitLab: reviseIn != nil && reviseIn.client == nil,
			}
		})
	if err != nil {
		return err
	}
	if err := consoleAcceptance(cfg, listenerIn, reviseIn); err != nil {
		return err
	}
	if isolation != "" {
		cfg.Execution.Isolation = isolation
	}
	if storyIn != nil || reviseIn != nil {
		// Whatever execution.isolation says (specs/story/SPEC.md §11.2, specs/revise/SPEC.md A11).
		cfg.Execution.Isolation = domain.IsolationWorktree
	}
	reporter.TestCommand = cfg.Test.Command
	var jiraKey string
	if jiraRef != "" {
		if jiraKey, err = jira.ParseRef(jiraRef, cfg.Jira.BaseURL); err != nil {
			return err
		}
	}

	// execution.timeout starts here and covers translation, the pre-check, context
	// collection, classification and the workflow - but not the time the user spends on
	// a manual choice (see engineContext).
	started := time.Now()
	decideCtx, cancelDecide := context.WithTimeout(ctx, cfg.Execution.Timeout)
	defer cancelDecide()

	// Only when a provider decides: with --stage nothing is asked of Jev. A failure here
	// creates no run, as a failed fetch of the ticket does.
	if len(stages) == 0 {
		if _, err := checkJevModel(decideCtx, cfg, stderr); err != nil {
			return err
		}
	}

	reporter.Cwd = dir

	repo, err := repository.Open(decideCtx, dir, osExec)
	if err != nil {
		return err
	}
	// Taken now, before the run directory exists: .orchestrator/runs/ may live inside the
	// worktree, and the run must not count its own files as uncommitted changes.
	dirty, err := repo.IsDirty(decideCtx)
	if err != nil {
		return err
	}
	if storyIn != nil {
		// Before the run exists, as the checks of the input itself.
		if err := checkStoryTarget(decideCtx, repo, cfg, *storyIn); err != nil {
			return err
		}
	}

	var stream io.Writer
	if verbose {
		stream = reporter.StreamWriter()
	}

	task := domain.Task{Description: text, CreatedAt: time.Now()}
	var ticket domain.Ticket
	if reviseIn != nil {
		// Before the run exists: a target that does not resolve creates none (specs/revise/SPEC.md §4).
		// The listener's fix run brings the gitlab section and its client: the service's own
		// configuration need not have them, and nothing else of this run sees them.
		reviseCfg, reviseClient := cfg, reviseIn.client
		if reviseClient != nil {
			reviseCfg.GitLab = reviseIn.gitlab
		} else {
			reviseClient = newReviseGitLab(cfg)
		}
		res, err := resolveRevise(decideCtx, reviseDeps{
			cfg: reviseCfg, repo: repo, loadRun: persistence.NewStore(runsDirOf(dir)).LoadRun, gitlab: reviseClient,
			jira: func() (reviseJira, error) {
				client, err := newJiraWriteClient(&cfg)
				if err != nil {
					return nil, &apperr.ConfigError{Msg: "a Jira target needs the jira section and its credentials", Err: err}
				}
				return jiraForRevise{cfg: cfg, client: client, reporter: reporter}, nil
			},
			out: stderr,
		}, *reviseIn)
		if err != nil {
			return err
		}
		task.Description, task.Acceptance, task.Source = res.description, res.acceptance, &res.source
		if res.ticket != nil {
			ticket, jiraKey = *res.ticket, res.ticket.Key
		}
	}
	if storyIn != nil {
		task.Acceptance = storyIn.Acceptance
		task.Source = storyTaskSource(*storyIn)
	}
	if listenerIn != nil {
		task.Source = listenerTaskSource(*listenerIn)
	}
	if jiraKey != "" && reviseIn == nil {
		// The one Jira request. A failure creates no run: there is nothing to resume
		// without a task (specs/jira/SPEC.md J2).
		if ticket, task.Description, err = taskFromJira(decideCtx, cfg, jiraKey, text, reporter); err != nil {
			return err
		}
		if cfg.Story != nil {
			for _, t := range cfg.Story.JiraIssueTypes {
				if strings.EqualFold(t, strings.TrimSpace(ticket.Type)) {
					return &apperr.ConfigError{Msg: fmt.Sprintf("%s is a %s, which story.jira_issue_types sends to a story plan, not one run; run: orchestrator story plan --jira %s",
						ticket.Key, ticket.Type, ticket.Key)}
				}
			}
		}
		task.Source = &domain.TaskSource{
			Kind: domain.TaskSourceJira, Key: ticket.Key, RequestedKey: ticket.RequestedKey,
			URL: ticket.URL, FetchedAt: ticket.FetchedAt, Notes: strings.TrimSpace(text) != "",
		}
	}

	store := persistence.NewStore(runsDirOf(dir))
	run, err := store.NewRun(task)
	if err != nil {
		return err
	}
	run.ProviderCLI = clis
	run.OrgConfig = orgRef(org)
	run.ClaudeAuth = &auth
	if codexAuth.Mode != "" {
		run.CodexAuth = &codexAuth
	}
	run.AllowRedTests = allowRedTests
	run.Options = runOptions(cfg)
	run.Options.Isolation = cfg.Execution.IsolationMode()
	if storyIn != nil && storyIn.NoPush {
		run.Options.Push = new(bool)
	}
	if listenerIn != nil {
		// The listener owns Jira: whatever jira.write says, this run writes nothing to the ticket.
		run.Options.JiraWrite = domain.JiraWriteOptions{}
	}
	recordResultRun(ctx, store, run)
	// Held until the run returns, so a resume cannot take the run over while it is alive
	// (specs/resume/SPEC.md §11).
	unlock, err := store.Lock(run.ID)
	if err != nil {
		return err
	}
	defer unlock()
	if jiraKey != "" {
		if err := store.SaveTicket(run.ID, ticket); err != nil {
			return failRun(store, run, err)
		}
	}
	if reporter.Pretty {
		reporter.SetRepoInfo(repoInfo(decideCtx, repo))
	}
	reporter.RunHeader(run.ID, store.RunDir(run.ID))

	// One prompter for every question on stdin: it buffers input, so a second reader
	// would swallow answers meant for the first.
	prompter := reporter.PausingPrompter(interaction.NewTerminalPrompter(stdin, stdout))
	// The listener has no terminal whatever its --mode: a plan of a Slack task in mode approve
	// clarifies as --mode auto does, and stops "task needs input" (specs/slack-listener §7).
	interactive := mode != domain.ModeAuto && isTerminal(stdin) && listenerIn == nil

	var out decisionOutcome
	if len(stages) > 0 {
		// The flags name the workflow, so a worktree run that could not deliver is refused
		// before the clarity question: no call is made (specs/delivery/SPEC.md §8).
		if err := checkStagesDeliverable(decideCtx, repo, cfg, stages, task.Source); err != nil {
			return failRun(store, run, err)
		}
		out, err = decideManual(decideCtx, ctx, cfg, registry, store, repo, dir, run, stages, task.Description,
			reporter, prompter, interactive, listenerIn.clarifyOverride(), stream, stderr)
	} else {
		out, err = decideWithProvider(decideCtx, ctx, cfg, registry, store, repo, dir, run, task.Description,
			reporter, prompter, interactive, storyIn != nil, reviseIn != nil, listenerIn.clarifyOverride(), stream, stderr)
	}
	if err != nil {
		return stopUndecided(store, run, out, err)
	}

	wf, err := workflow.Build(out.decision.Stages)
	if err != nil {
		return failRun(store, run, &apperr.WorkflowError{Msg: "failed to build the workflow", Err: err})
	}
	// Persisted before the dirty-tree refusal, so a refused run keeps its decided workflow
	// and can be resumed once the tree is clean (specs/resume/SPEC.md G10).
	run.Decision = &out.decision
	run.Workflow = &wf
	reporter.SetRun(run)
	trace := out.trace(wf)
	trace.Models = modelRoutes(cfg, out.decision, wf)
	if err := store.SaveDecision(run.ID, trace); err != nil {
		return err
	}
	if err := store.SaveProjectContext(run.ID, out.project); err != nil {
		return err
	}
	if err := store.SaveRun(run); err != nil {
		return err
	}
	reporter.Pause()
	if err := checkWorktreeFor(decideCtx, repo, cfg, wf, dirty, task.Source, stderr); err != nil {
		return failRun(store, run, err)
	}
	// The review screen shows the stages itself, editable; the decision block above it
	// then leaves its read-only stage table out.
	editable := mode != domain.ModeAuto && reporter.Pretty && reviewScreenAvailable(stdin) &&
		run.Decision.Source != domain.DecisionSourceManual
	reporter.ReviewForm = editable
	out.announce(wf, stderr)
	warnPathRules(stderr, run.Options.PathRules, wf)

	s := newSession(ctx, &cfg, configPath, registry, osExec, repo, store, run, reporter, prompter, stream, stdout)
	s.stdin = stdin
	return executeWorkflow(ctx, s, tailOptions{
		mode:     mode,
		dirty:    dirty,
		editable: editable,
		// The listener is the one in-process caller with a task value, and it has no terminal: its
		// --mode is its approval (a plan of a Slack task in mode approve, specs/slack-listener §6).
		approved: listenerIn != nil,
		// An edit on the review screen replaces the decision before anything ran: the
		// workflow is rebuilt from it, the worktree rule re-checked (adding implement can
		// make a dirty tree a refusal), and run.json and decision.json rewritten, so a
		// resume continues exactly what was approved.
		onEdit: func(d domain.Decision) error {
			if storyIn != nil || reviseIn != nil {
				// WithEdit rebuilds the forced stages from the policy alone: a story or revise
				// task is a code change whatever the edit says.
				reason, what := storyTaskReason, "A story task"
				if reviseIn != nil {
					reason, what = reviseReason, "A revision"
				}
				kept, always := policy.ForceDevelopment(d, reason), "implements and tests: development stays on."
				if reviseIn != nil {
					kept, always = policy.ForceReview(kept, reason), "implements, tests and reviews: development and review stay on."
				}
				if !slices.Equal(kept.Stages.EnabledStages(), d.Stages.EnabledStages()) {
					fmt.Fprintln(stderr, what+" always "+always)
				}
				d = kept
			}
			nwf, err := workflow.Build(d.Stages)
			if err != nil {
				return failRun(store, run, &apperr.WorkflowError{Msg: "failed to build the edited workflow", Err: err})
			}
			if err := checkWorktreeFor(decideCtx, repo, cfg, nwf, dirty, task.Source, stderr); err != nil {
				return failRun(store, run, err)
			}
			run.Decision, run.Workflow = &d, &nwf
			// The edit may have dropped a stage a rule needs, or added implement.
			warnPathRules(stderr, run.Options.PathRules, nwf)
			trace := out.trace(nwf)
			trace.Complexity, trace.Stages, trace.Edit = d.Complexity, d.Stages.Stages, d.Edit
			trace.Models = modelRoutes(cfg, d, nwf)
			if err := store.SaveDecision(run.ID, trace); err != nil {
				return err
			}
			reporter.SetRun(run)
			return store.SaveRun(run)
		},
		engineContext: func() (context.Context, context.CancelFunc) {
			return engineContext(ctx, decideCtx, cfg.Execution.Timeout, time.Since(started), out.manualChoice)
		},
	})
}

// runOptions are the config rules a new run follows from here on; a resume reads them back from
// run.json and never from the config (specs/quality/SPEC.md §7.3).
func runOptions(cfg config.Config) domain.RunOptions {
	return domain.RunOptions{ReviewFixMedium: cfg.Review.FixMedium, PathRules: cfg.PathRules(), JiraWrite: jiraWriteOptions(cfg)}
}

func limitsView(cfg config.Config) domain.LimitsView {
	view := domain.LimitsView{
		MaxSteps:            cfg.Limits.MaxSteps,
		MaxFixIterations:    cfg.Limits.MaxFixIterations,
		StopWithoutProgress: cfg.Limits.StopsWithoutProgress(),
	}
	if cfg.Limits.MaxCostUSD != nil {
		view.MaxCostUSD = *cfg.Limits.MaxCostUSD
	}
	return view
}

// newDecisionProvider builds the configured decision provider (TASKS.md T22): Jev over
// HTTP, its offline mock, or a CLI provider. The Jev API key is read from the
// environment here and handed only to the client's constructor.
func newDecisionProvider(cfg config.Config, registry *provider.Registry, store *persistence.Store, runID string, reporter *logging.ConsoleReporter, label string, stream, stderr io.Writer) (decision.Provider, error) {
	d := cfg.Decision
	sources := d.Complexity.Sources()

	if d.UsesJev() {
		var client jev.Client
		if d.Jev.Mock {
			fmt.Fprintln(stderr, "Warning: decision.jev.mock is on - decisions come from an offline keyword heuristic, not from Jev.")
			client = jev.NewMockClient()
		} else {
			client = newJevHTTPClient(d)
		}
		p, err := jev.NewProvider(client, d.Model, sources)
		if err != nil {
			return nil, &apperr.WorkflowError{Msg: "failed to build the jev decision provider", Err: err}
		}
		return p, nil
	}

	client, err := registry.Resolve(d.Provider)
	if err != nil {
		return nil, &apperr.WorkflowError{Msg: "failed to resolve the decision provider", Err: err}
	}
	return &llm.Provider{
		Client: client, ProviderID: d.Provider, Model: d.Model, Timeout: d.Timeout, Sources: sources,
		RunID: runID, Logger: store, Observer: logging.CallReporter{ConsoleReporter: reporter, Label: label}, Stream: stream,
	}, nil
}

// newJevHTTPClient builds the client of the real Jev API. The key is read from the
// environment here and handed only to the client's constructor.
func newJevHTTPClient(d config.DecisionConfig) jev.Client {
	return jev.NewHTTPClient(jev.Options{BaseURL: d.Jev.BaseURL, Timeout: d.Timeout, MaxRetries: d.Jev.MaxRetries}, os.Getenv(d.Jev.APIKeyEnv))
}

// checkJevModel runs jev.CheckModel against the real Jev API (TASKS.md T14), after the
// fail-fast chain and before anything is decided. The mock and the CLI providers have
// nothing to check: checked is false.
//
// An unserved model, a rejected key and a cancellation always stop. Any other failure to
// check - Jev unreachable, overloaded, or answering /v1/models in an unexpected shape -
// stops only with on_failure: fail; with ask it is a warning on stderr, because the
// decision rounds fall back to the manual choice anyway, and the shape of the models
// answer has not been verified against the real API yet.
func checkJevModel(ctx context.Context, cfg config.Config, stderr io.Writer) (checked bool, err error) {
	d := cfg.Decision
	if !d.UsesJev() || d.Jev.Mock {
		return false, nil
	}
	err = jev.CheckModel(ctx, newJevHTTPClient(d), d.Model)
	var derr *apperr.DecisionError
	if errors.As(err, &derr) && derr.Kind != apperr.DecisionAuth && derr.Kind != apperr.DecisionCancelled &&
		d.OnFailure == config.OnFailureAsk {
		logging.JevModelUnchecked(stderr, err)
		return false, nil
	}
	return err == nil, err
}

// engineContext is the workflow's share of execution.timeout. Without a manual choice
// it is just the deciding context, deadline unchanged. When the user chose by hand,
// their thinking time is given back: the workflow gets execution.timeout minus the time
// the decision phase itself took.
func engineContext(ctx, decideCtx context.Context, timeout, elapsed, userTime time.Duration) (context.Context, context.CancelFunc) {
	if userTime <= 0 {
		return decideCtx, func() {}
	}
	return context.WithTimeout(ctx, timeout-(elapsed-userTime))
}

// newReporter is the run/resume console reporter: pretty on an interactive terminal,
// repoInfo gathers the repository card for the pretty header: branch, the last few
// commits and how many files have uncommitted changes. Failures just leave parts empty.
func repoInfo(ctx context.Context, repo *repository.Repository) logging.RepoInfo {
	const shown = 4
	var info logging.RepoInfo
	info.Branch, _ = repo.Branch(ctx)
	commits, total, _ := repo.RecentCommits(ctx, shown)
	for _, c := range commits {
		info.Commits = append(info.Commits, logging.CommitInfo{Hash: c.Hash, Subject: c.Subject, When: c.When})
	}
	if total > len(commits) {
		info.MoreCommits = total - len(commits)
	}
	if changed, err := repo.ChangedFiles(ctx); err == nil {
		info.Changed = len(changed)
	}
	return info
}

// newReporter is the run/resume console reporter: pretty on an interactive terminal,
// the spec's plain text anywhere else.
func newReporter(stdout io.Writer, verbose bool) *logging.ConsoleReporter {
	r := logging.NewTerminalReporter(stdout)
	r.Verbose = verbose
	r.Version = Version
	return r
}

// isTerminal reports whether stdin can answer questions. A real stdin that is not a
// terminal (a pipe, /dev/null, a CI runner) cannot - then the manual choice fails at
// once instead of reading EOF. Any other reader is a caller-scripted input (tests).
func isTerminal(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	if !ok {
		return true
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// failRun records a failure that ended the run before the workflow started.
func failRun(store *persistence.Store, run *domain.Run, err error) error {
	run.Status = domain.RunFailed
	run.FailureReason = err.Error()
	_ = writeOutcome(store, run)
	return err
}

// writeOutcome records how a run that reached a terminal status ended and what it cost,
// saves the run, and renders its summary.md (MVP.md §43). It computes over the whole
// history, so a resume keeps the usage of the attempts before it. A run that is not
// terminal is left alone. Without a readable decision.json (none yet, or one the strict
// loader refuses) the outcome leaves the decision calls out rather than failing a run that
// already ended.
func writeOutcome(store *persistence.Store, run *domain.Run) error {
	return writeOutcomeWith(store, run, loadTrace(store, run.ID))
}

// writeOutcomeWith is writeOutcome with the decision trace given: a run that ended before its
// decision.json was written passes the trace its decision step had so far, so the decision calls
// it made are counted in its outcome all the same.
func writeOutcomeWith(store *persistence.Store, run *domain.Run, trace *domain.DecisionTrace) error {
	switch run.Status {
	case domain.RunCompleted, domain.RunFailed, domain.RunStopped:
	default:
		return nil
	}
	outcome := domain.ComputeOutcome(*run, trace)
	run.Outcome = &outcome
	if err := store.SaveRun(run); err != nil {
		return err
	}
	// summary.md is for a reader and never read back; a run that ended is not failed
	// over it.
	_ = store.SaveSummary(run.ID, report.RunSummary(*run, trace))
	// report.md is for the reviewer and treated the same way.
	_ = store.SaveReport(run.ID, report.RunReport(*run, trace))
	return nil
}

// saveSummary renders summary.md and report.md again for a run whose record changed after
// writeOutcome, such as a worktree run's commit and removal. Like writeOutcome, it never
// fails the run.
func saveSummary(store *persistence.Store, run *domain.Run) {
	trace := loadTrace(store, run.ID)
	_ = store.SaveSummary(run.ID, report.RunSummary(*run, trace))
	_ = store.SaveReport(run.ID, report.RunReport(*run, trace))
}

// loadTrace is the run's decision.json, or nil when there is none or the strict loader
// refuses it.
func loadTrace(store *persistence.Store, runID string) *domain.DecisionTrace {
	if t, _, err := store.LoadDecision(runID); err == nil {
		return &t
	}
	return nil
}

// runObserver renders CLI progress via ConsoleReporter and, alongside that, persists
// each step's raw provider/test output to the run's log files.
type runObserver struct {
	reporter *logging.ConsoleReporter
	store    *persistence.Store
	// repo, when set (pretty renderer), lets the observer show what implement changed:
	// the diff between the trees the step recorded around itself.
	repo *repository.Repository
	// finished is set when the engine reached a terminal status, for executeWorkflow to print.
	finished bool
	// progress, when the context of a listener's run carried one (withProgress), is told each
	// step's start. It only stores the value: the run never waits on Jira.
	progress progressFunc
}

func (o *runObserver) StepStarted(run *domain.Run, index int, action domain.ActionType) {
	o.reporter.StepStarted(run, index, action)
	if o.progress != nil {
		o.progress(stepProgress(run, action))
	}
}

func (o *runObserver) StepFinished(run *domain.Run, index int, exec domain.StepExecution, outcome workflow.StepOutcome) {
	if outcome.RawStdout != "" {
		_ = o.store.AppendLog(run.ID, index, exec.Action, "stdout", outcome.RawStdout)
	}
	if outcome.RawStderr != "" {
		_ = o.store.AppendLog(run.ID, index, exec.Action, "stderr", outcome.RawStderr)
	}
	for _, c := range outcome.CheckLogs {
		if c.Stdout != "" {
			_ = o.store.AppendCheckLog(run.ID, index, exec.Action, c.Name, "stdout", c.Stdout)
		}
		if c.Stderr != "" {
			_ = o.store.AppendCheckLog(run.ID, index, exec.Action, c.Name, "stderr", c.Stderr)
		}
	}
	for _, c := range outcome.VerifyLogs {
		if c.Stdout != "" {
			_ = o.store.AppendCheckLog(run.ID, index, exec.Action, c.Name, "stdout", c.Stdout)
		}
		if c.Stderr != "" {
			_ = o.store.AppendCheckLog(run.ID, index, exec.Action, c.Name, "stderr", c.Stderr)
		}
	}
	// Only after a completed implement: the step guard has already checked that nothing
	// protected (git config, hooks) changed, so running git here is safe.
	if o.repo != nil && exec.Action == domain.ActionImplement && exec.Status == domain.StepCompleted &&
		outcome.TreeBefore != "" && outcome.TreeAfter != "" && outcome.TreeBefore != outcome.TreeAfter {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		if diff, err := o.repo.DiffTrees(ctx, outcome.TreeBefore, outcome.TreeAfter); err == nil {
			o.reporter.SetStepDiff(diff)
		}
		cancel()
	}
	o.reporter.StepFinished(run, index, exec, outcome)
}

// RunFinished is printed by executeWorkflow, which knows whether the run waits for a usage
// limit instead of ending.
func (o *runObserver) RunFinished(run *domain.Run) {
	o.finished = true
}

// review asks the operator to approve the workflow and resolves the mode. On an
// interactive terminal it is the review screen (logging.Review): stages and complexity
// editable on a fresh run, buttons instead of typed answers. Anywhere else - a pipe, a
// test, an unsupported terminal - it is the line prompt it always was.
func review(s *session, pinnedMode domain.RunMode, opts tailOptions) (domain.RunMode, bool, error) {
	if opts.approved && pinnedMode != "" {
		// The caller approved in advance (the listener's plan, specs/slack-listener/SPEC.md §6): no
		// question on stdin, and the mode is the one it pinned.
		return pinnedMode, true, nil
	}
	run := s.run
	if s.stdin != nil && run.Decision != nil {
		res, err := s.reporter.Review(s.stdin, logging.ReviewInput{
			Decision:    *run.Decision,
			Policy:      s.cfg.DecisionPolicy(),
			AskMode:     pinnedMode == "",
			DefaultMode: firstMode(opts.defaultMode, domain.ModeAcceptEdits),
			Editable:    opts.editable && opts.onEdit != nil,
			Build: func(sel domain.StageSelection) ([]domain.ActionType, error) {
				wf, err := workflow.Build(sel)
				if err != nil {
					return nil, err
				}
				out := make([]domain.ActionType, len(wf.Steps))
				for i, st := range wf.Steps {
					out[i] = st.Action
				}
				return out, nil
			},
		})
		switch {
		case errors.Is(err, logging.ErrReviewUnavailable):
			// fall through to the line prompt
		case errors.Is(err, tui.ErrInterrupted):
			return "", false, nil
		case err != nil:
			return "", false, err
		default:
			if !res.Approved {
				return "", false, nil
			}
			if res.Decision.Edit != nil {
				if err := opts.onEdit(res.Decision); err != nil {
					return "", false, err
				}
			}
			mode := pinnedMode
			if mode == "" {
				mode = res.Mode
			}
			return mode, true, nil
		}
	}
	return interaction.ReviewAndSelectMode(s.prompter, s.stdout, pinnedMode, opts.defaultMode)
}

func firstMode(modes ...domain.RunMode) domain.RunMode {
	for _, m := range modes {
		if m != "" {
			return m
		}
	}
	return ""
}

// reviewScreenAvailable reports whether the review screen can take stdin over (a terminal
// raw mode works on), so the decision block only leaves its stage table out when the
// form that replaces it will really be shown.
func reviewScreenAvailable(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	return ok && tui.Supported(f)
}
