package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/action"
	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/interaction"
	"github.com/kasorse/orch/internal/logging"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/testexec"
	"github.com/kasorse/orch/internal/workflow"
)

// checkWorktree applies the clean-worktree rule to a run that has not executed a step: a
// workflow that writes must start from a clean restore point (specs/permissions/SPEC.md
// §7.2). It is checked before any approval prompt, so nobody approves a run that cannot
// start. A dirty tree that is allowed only gets a warning.
//
// A worktree run (cfg.WorktreeRun, with run --inplace/--worktree already applied) writes in a fresh checkout
// of HEAD, so the operator's dirty tree is never a refusal and security.require_clean_worktree
// does not apply: it only gets the warning that the changes are not part of the run
// (specs/worktree/SPEC.md §6).
func checkWorktree(ctx context.Context, repo *repository.Repository, cfg config.Config, wf domain.Workflow, dirty bool, stderr io.Writer) error {
	if !dirty {
		return nil
	}
	if cfg.WorktreeRun(wf) {
		warnDirtyWorktreeRun(ctx, repo, stderr)
		return nil
	}
	if wf.Contains(domain.ActionImplement) && cfg.Security.CleanWorktreeRequired() {
		return &apperr.ConfigError{Msg: "the workflow includes implement, but the repository has uncommitted changes\n\n" +
			"Commit or stash them first, so the run starts from a clean restore point,\n" +
			"or set security.require_clean_worktree: false to run on top of them."}
	}
	logging.DirtyRepoWarning(stderr)
	return nil
}

// checkWorktreeFor is checkWorktree for the task src came from. A story task's worktree is made
// from the commit its task input names, not from HEAD (specs/story/SPEC.md §11.2), so the
// warning about a dirty tree says that commit.
func checkWorktreeFor(ctx context.Context, repo *repository.Repository, cfg config.Config, wf domain.Workflow, dirty bool, src *domain.TaskSource, stderr io.Writer) error {
	if !dirty || src == nil || src.Kind != domain.TaskSourceStory || !cfg.WorktreeRun(wf) {
		return checkWorktree(ctx, repo, cfg, wf, dirty, stderr)
	}
	n := 0
	if files, err := repo.ChangedFiles(ctx); err == nil {
		for _, f := range files {
			if f != ".orchestrator" && !strings.HasPrefix(f, ".orchestrator/") {
				n++
			}
		}
	}
	fmt.Fprintf(stderr, "Warning: the run starts from the story task's base %s; the uncommitted changes in your tree (%d) are not part of it.\n",
		shortSHA(src.BaseRef), n)
	return nil
}

// warnDirtyWorktreeRun prints the warning of a worktree run that starts beside a dirty tree.
// The run's own directory does not count, as in IsDirty. If git cannot say which commit or how
// many changes, the warning says so in general terms rather than failing the run.
func warnDirtyWorktreeRun(ctx context.Context, repo *repository.Repository, stderr io.Writer) {
	const tail = "(commit them first, or run with --inplace)."
	if repo != nil {
		head, herr := repo.HeadRef(ctx)
		files, ferr := repo.ChangedFiles(ctx)
		if herr == nil && ferr == nil {
			n := 0
			for _, f := range files {
				if f != ".orchestrator" && !strings.HasPrefix(f, ".orchestrator/") {
					n++
				}
			}
			if len(head) > 7 {
				head = head[:7]
			}
			fmt.Fprintf(stderr, "Warning: the run starts from HEAD %s; %d uncommitted changes in your tree are not part of it %s\n", head, n, tail)
			return
		}
	}
	fmt.Fprintf(stderr, "Warning: the run starts from HEAD; the uncommitted changes in your tree are not part of it %s\n", tail)
}

// session is what the part of a run after the decision needs. run and resume each build
// one, and both hand it to executeWorkflow.
type session struct {
	cfg      *config.Config
	repo     *repository.Repository
	store    *persistence.Store
	run      *domain.Run
	reporter *logging.ConsoleReporter
	prompter interaction.Prompter
	stdout   io.Writer
	// stdin feeds the review screen; it is drawn only when stdin is a terminal.
	stdin      io.Reader
	runner     *testexec.Runner
	dispatcher *action.Dispatcher
	// protected are the patterns the run must never change: security.protected_paths and
	// the config file. They make the run-start baseline; the step guard adds the runs
	// directory's resume inputs, which change with every step.
	protected []string
	// runsRel is the runs directory relative to the repository top level, or "".
	runsRel string
	// worktree is the run's worktree once the session switched to it (switchToWorktree);
	// nil in place.
	worktree *domain.RunWorktree
	// operator is the operator's repository once the session switched to a worktree, where
	// the end of the run checks for conflicts and removes the worktree; operatorFingerprint
	// is its git fingerprint right after the worktree was created, or on a resume right after
	// the worktree was verified (resumeInWorktree). nil and "" in place.
	operator            *repository.Repository
	operatorFingerprint string
	// noCommit is why the last offerCommit committed nothing (commitStop).
	noCommit commitStop
}

// newSession builds the Dispatcher and resolves the guarded paths. Nothing here calls a
// provider or runs git status: resume builds it before the baseline check, to restore the
// Dispatcher's context from the artifacts.
func newSession(ctx context.Context, cfg *config.Config, configPath string, registry *provider.Registry, osExec execution.ProcessExecutor,
	repo *repository.Repository, store *persistence.Store, run *domain.Run, reporter *logging.ConsoleReporter,
	prompter interaction.Prompter, stream, stdout io.Writer) *session {
	runner := testexec.New(osExec)
	dispatcher := action.New(cfg, registry, repo, runner)
	dispatcher.Artifacts = store
	dispatcher.Logs = store
	dispatcher.Observer = reporter
	dispatcher.Stream = stream
	// The store's own directory, not runsBaseDir: relative to the working directory only for the
	// commands that read it themselves (review); run and resume hand the store a path under dir.
	runsRel := worktreeRel(ctx, repo, store.RunDir(""))
	dispatcher.RunsDir = runsRel
	return &session{
		cfg: cfg, repo: repo, store: store, run: run, reporter: reporter, prompter: prompter, stdout: stdout,
		runner: runner, dispatcher: dispatcher,
		protected: slices.Concat(cfg.Security.ProtectedPaths, configPattern(ctx, repo, configPath)),
		runsRel:   runsRel,
	}
}

// tailOptions is how run and resume differ in the shared tail.
type tailOptions struct {
	// mode is --mode; empty asks.
	mode domain.RunMode
	// editable lets the review screen change stages and complexity (a fresh run with a
	// decided workflow). onEdit applies such a change: rebuild, re-check, persist.
	editable bool
	onEdit   func(domain.Decision) error
	// defaultMode is what an empty answer to the mode prompt picks; empty has no default.
	defaultMode domain.RunMode
	// approved is the approval given in advance by runTask's in-process caller, the listener
	// (specs/slack-listener/SPEC.md §6): with mode set, review asks nothing on stdin and the run
	// goes on in that mode - for plan, it stops after the decision, resumable. No flag and no config
	// key sets it; only runTask does, for a listener task.
	approved bool
	// dirty is whether a run without executions starts on uncommitted changes, which
	// makes its restore point a snapshot commit.
	dirty bool
	// resume is set by `resume`: the record appended to run.Resumes once the operator
	// approved. Until then the persisted run is left exactly as it was found.
	resume *domain.Resume
	// engineContext starts the workflow's share of execution.timeout.
	engineContext func() (context.Context, context.CancelFunc)
}

// executeWorkflow is everything after the decision, shared by run and resume: the
// authority line, approval and mode, the restore point and run-start baseline (for a run
// that has not executed a step), the test sandbox, the step guard, the engine, the
// final answer and the commit offer.
func executeWorkflow(ctx context.Context, s *session, opts tailOptions) error {
	run, store, cfg := s.run, s.store, s.cfg
	if run.ReviewTarget != nil {
		// Nothing in a review run's worktree is a result: it goes with the run, whatever the
		// status it ends in, unless the run is stopped and a resume continues there.
		defer endReviewWorktree(ctx, s)
	}
	removeStaleVerifyDirs(os.TempDir(), time.Now())
	s.reporter.Authority(*run.Workflow, cfg.Test.Command, cfg.Test.Sandboxed())
	if !cfg.Security.SecretScan.Enabled() {
		s.reporter.SecretScanOff()
	}
	if len(cfg.Security.ProtectedPaths) == 0 && run.Workflow.Contains(domain.ActionImplement) {
		s.reporter.ProtectedPathsNone()
	}
	if len(run.Executions) > 0 && run.PreRunRef != "" {
		s.reporter.RestorePoint(run.PreRunRef)
	}

	mode := opts.mode
	if mode != domain.ModeAuto {
		resolvedMode, approved, err := review(s, mode, opts)
		if err != nil {
			if opts.resume != nil {
				return err
			}
			return failRun(store, run, err)
		}
		if !approved {
			if opts.resume == nil {
				run.Status = domain.RunStopped
				run.FailureReason = "cancelled by user"
				_ = writeOutcome(store, run)
			}
			return fmt.Errorf("run cancelled by user: %w", context.Canceled)
		}
		mode = resolvedMode
		if mode == domain.ModePlan {
			// A planned run stops here, pending with its decision and workflow, and a resume runs it
			// from the first step (MVP.md §37.3): the listener's plan approved in advance
			// (opts.approved) is resumed so once Run is pressed in Slack.
			// A plan-mode resume changes nothing: the run stays resumable as it was.
			if opts.resume == nil {
				run.Mode = mode
				if err := store.SaveRun(run); err != nil {
					return err
				}
			}
			s.reporter.PlanApproved()
			return nil
		}
	}
	run.Mode = mode
	if opts.resume != nil {
		record := *opts.resume
		record.At = time.Now()
		record.Mode = mode
		run.Resumes = append(run.Resumes, record)
		run.Status = domain.RunRunning
		run.FailureReason = ""
		// The previous attempt's outcome no longer describes a running run.
		run.Outcome = nil
	}
	if err := store.SaveRun(run); err != nil {
		return err
	}

	// The engine's share of execution.timeout starts here: worktree.setup runs inside it.
	runCtx, cancelRun := opts.engineContext()
	defer cancelRun()

	if len(run.Executions) == 0 {
		// Everything below reads s.repo - the restore point, the baseline, the sandbox, the
		// step guard, the secret baseline, the observer and the gate - so a worktree run
		// switches to its worktree first.
		if err := enterWorktree(ctx, s); err != nil {
			return failRun(store, run, err)
		}
		// worktree.setup comes before the restore point and the baseline, so they include what
		// it installed, and before the pre-run test, which may need it.
		if err := runSetup(runCtx, s); err != nil {
			return failRun(store, run, err)
		}
		if s.worktree != nil {
			// A fresh checkout of base_ref: the base is the restore point, with no snapshot.
			run.PreRunRef = s.worktree.BaseRef
			s.reporter.RestorePoint(run.PreRunRef)
		} else {
			recordRestorePoint(ctx, s.repo, run, opts.dirty, s.reporter)
		}
		// The guard over what the run must never change: the run-start baseline a resume
		// is checked against.
		if err := recordBaseline(ctx, s.repo, run, s.newRepoGuard(s.protected)); err != nil {
			return failRun(store, run, err)
		}
		if err := store.SaveRun(run); err != nil {
			return err
		}
	}
	// Pinned on every approved run and resume, so a run recorded before pinning existed
	// gets its ref too.
	pinRestorePoint(ctx, s.repo, run, s.reporter)

	if cfg.Test.Sandboxed() {
		sandbox, err := testSandbox(ctx, s.repo, cfg.Test, s.readOnlyFiles())
		if err != nil {
			return failRun(store, run, err)
		}
		s.runner.Sandbox = sandbox
	}
	// The step guard also covers the runs directory's resume inputs, which change with
	// every step and so cannot be part of the baseline.
	s.dispatcher.Guard = s.newRepoGuard(slices.Concat(s.protected, action.RunDirPatterns(s.runsRel)))

	if needsPreRunTest(*cfg, run) {
		if err := preRunTest(runCtx, s); err != nil {
			return failRun(store, run, err)
		}
	}
	// What already looks like a secret before the first step - a dirty start, fixtures the
	// pre-run test generated - is not the run's doing (specs/hardening/SPEC.md §9.4). A
	// resume of a run that has executed a step keeps the baseline it started with.
	if len(run.Executions) == 0 && cfg.Security.SecretScan.Enabled() {
		baseline, err := s.dispatcher.SecretBaseline(runCtx)
		if err != nil {
			return failRun(store, run, err)
		}
		run.SecretScanBaseline = baseline
		if err := store.SaveRun(run); err != nil {
			return err
		}
	}
	s.dispatcher.OnSecret = s.reporter.SecretFound
	s.dispatcher.OnWarning = s.reporter.Warning

	s.reporter.MaxFixIterations = cfg.Limits.MaxFixIterations

	observer := &runObserver{reporter: s.reporter, store: store, progress: progressOf(ctx)}
	if s.reporter.Pretty {
		observer.repo = s.repo
	}
	engine := &workflow.Engine{
		Executor: s.dispatcher,
		Observer: observer,
		Persist:  store.SaveRun,
		Limits:   limitsView(*cfg),
	}
	// The clarify step and the clarity re-checks are paid from limits.max_cost_usd too
	// (specs/clarify). They are read from decision.json, so a resume counts them as well.
	if trace := loadTrace(store, run.ID); trace != nil && trace.Usage != nil {
		engine.DecisionCalls = trace.Usage.ClarifyCalls()
	}

	if mode == domain.ModeManual {
		gate := interaction.NewTerminalGate(s.prompter, s.reporter.PausingWriter())
		gate.Changes = s.repo.StatusSummary
		engine.Gate = gate
	}

	// Whether the engine finished or not, a terminal status gets its outcome. A step the
	// usage limit refused is retried once the limit resets; until then the run is on disk
	// as failed, so one killed while waiting is resumed like any other.
	runErr := engine.Run(runCtx, run)
	for isRateLimit(runErr, cfg.Execution.RateLimitWait) {
		if err := writeOutcome(store, run); err != nil {
			break
		}
		if !waitForLimit(ctx, s, runErr) {
			break
		}
		// What resume checks before it runs anything: the wait was long enough to change the tree.
		if err := checkProtectedState(ctx, s.repo, run); err != nil {
			runErr = err
			break
		}
		run.Status, run.FailureReason, run.Outcome = domain.RunRunning, "", nil
		observer.finished = false
		cancelRun()
		// A fresh execution.timeout, as a resume gets: the wait is not the steps' time.
		runErr = func() error {
			retryCtx, cancel := context.WithTimeout(ctx, cfg.Execution.Timeout)
			defer cancel()
			return engine.Run(retryCtx, run)
		}()
	}
	if observer.finished {
		s.reporter.RunFinished(run)
	}
	outcomeErr := writeOutcome(store, run)
	if runErr != nil {
		if s.worktree != nil && (run.ReviewTarget == nil || run.Status == domain.RunStopped) {
			// A failed or stopped run keeps its worktree: a resume continues there. A review run
			// removes it unless it is stopped (endReviewWorktree).
			s.reporter.WorktreeKept(s.worktree.Path, "")
		}
		return runErr
	}
	if outcomeErr != nil {
		return outcomeErr
	}
	if _, err := os.Stat(store.ReportPath(run.ID)); err == nil {
		s.reporter.ReportWritten(store.ReportPath(run.ID))
	}
	if answer := s.dispatcher.FinalAnswer(run); answer != "" {
		s.reporter.Answer(answer)
	}
	// A review run changes nothing to commit: its worktree is removed on the way out.
	if run.ReviewTarget != nil {
		return nil
	}
	// A worktree run ends with the chain commit, conflict check, push and merge request, and then
	// removes the worktree (specs/delivery/SPEC.md §7). --mode auto asks nothing; any other mode
	// asks before each step. A run whose branch did not become a merge request that nobody
	// declined returns the error for exit code 6; its status stays completed.
	if s.worktree != nil {
		sha := offerCommit(ctx, s, mode != domain.ModeAuto && isTerminal(s.stdin))
		deliveryErr := finishWorktree(ctx, s, sha)
		// summary.md was rendered before the commit: it gains the worktree line's commit,
		// conflicts and removal, and the merge request.
		saveSummary(store, run)
		return deliveryErr
	}
	// auto_commit needs nobody at the terminal; otherwise only when the operator is there:
	// --mode auto asks nothing. auto_commit does not apply to --mode manual.
	if (s.cfg.AutoCommit && run.Mode != domain.ModeManual) || (opts.mode != domain.ModeAuto && isTerminal(s.stdin)) {
		offerCommit(ctx, s, true)
	}
	return nil
}

// needsPreRunTest reports whether the test command runs before the first step
// (specs/hardening/SPEC.md §8.1): the workflow implements and tests, test.baseline is not
// off, and no step has run yet - a fresh run, or a resume of one that never got that far.
func needsPreRunTest(cfg config.Config, run *domain.Run) bool {
	return cfg.Test.PreRunTest() && len(run.Executions) == 0 && run.Workflow != nil &&
		run.Workflow.Contains(domain.ActionImplement) && run.Workflow.Contains(domain.ActionTest)
}

// preRunTest runs the checks and the test command once before the first step and records
// the result. A red check or suite stops the run - implement would be sent to fix failures
// it did not cause - unless the operator started it with --allow-red-tests, which makes the
// failure part of the task (§8.4, specs/quality/SPEC.md §5.5). Only the exit codes decide.
func preRunTest(ctx context.Context, s *session) error {
	run := s.run
	s.reporter.PreRunTestStarted()
	result, checkLogs, err := s.dispatcher.PreRunTest(ctx, run)
	s.reporter.PreRunTestFinished(result, run.AllowRedTests)
	if result != nil {
		run.PreRunTest = result
		if !result.Success || err != nil {
			_ = s.store.AppendCallLog(run.ID, "pre-run-test", "stdout", result.Stdout)
			_ = s.store.AppendCallLog(run.ID, "pre-run-test", "stderr", result.Stderr)
			for _, c := range checkLogs {
				// The name is checked again: it becomes part of a file name.
				if !domain.CheckNameRE.MatchString(c.Name) {
					continue
				}
				_ = s.store.AppendCallLog(run.ID, "pre-run-test."+c.Name, "stdout", c.Stdout)
				_ = s.store.AppendCallLog(run.ID, "pre-run-test."+c.Name, "stderr", c.Stderr)
			}
		}
	}
	if err != nil {
		return err
	}
	if !result.Success && !run.AllowRedTests {
		advice := "Fix them first. If the task is to make them pass, run it again with --allow-red-tests; " +
			"to skip this check for every run, set test.baseline: off."
		if check := result.FailedCheck; check != "" {
			return &apperr.WorkflowError{Msg: fmt.Sprintf("check %q fails before any change (pre-run test: %q exited %d; output in %s)\n\n%s",
				check, result.Command, result.ExitCode, s.store.CallLogPath(run.ID, "pre-run-test."+check, "stdout"), advice)}
		}
		return &apperr.WorkflowError{Msg: fmt.Sprintf("tests fail before any change (pre-run test exited %d; output in %s)\n\n%s",
			result.ExitCode, s.store.CallLogPath(run.ID, "pre-run-test", "stdout"), advice)}
	}
	return s.store.SaveRun(run)
}

// recordRestorePoint sets run.PreRunRef before the first step: HEAD on a clean tree, or a
// snapshot commit of everything the run starts on top of, untracked files included.
// Failing to record it (e.g. a repository without commits) is reported, not fatal.
func recordRestorePoint(ctx context.Context, repo *repository.Repository, run *domain.Run, dirty bool, reporter *logging.ConsoleReporter) {
	var ref string
	var err error
	if dirty {
		ref, err = repo.SnapshotCommit(ctx)
	} else {
		ref, err = repo.HeadRef(ctx)
	}
	if err != nil {
		reporter.RestorePointUnavailable(err)
		return
	}
	run.PreRunRef = ref
	reporter.RestorePoint(ref)
}

// pinRestorePoint keeps git gc from pruning run.PreRunRef (repository.PinRestorePoint).
// Like recording it, failing to pin is reported, not fatal: the restore point is still
// there now, it is only not protected from a later gc.
func pinRestorePoint(ctx context.Context, repo *repository.Repository, run *domain.Run, reporter *logging.ConsoleReporter) {
	if run.PreRunRef == "" {
		return
	}
	if err := repo.PinRestorePoint(ctx, run.ID, run.PreRunRef); err != nil {
		reporter.RestorePointNotPinned(err)
	}
}

// recordBaseline sets run.HeadRef and run.ResumeBaseline before the first step
// (specs/resume/SPEC.md §9.1-§9.2). Unlike the restore point, a baseline that cannot be
// taken stops the run: without it the run could never be resumed safely, and the guard
// takes the same snapshot around every implement and test anyway.
func recordBaseline(ctx context.Context, repo *repository.Repository, run *domain.Run, guard *action.RepoGuard) error {
	if head, err := repo.HeadRef(ctx); err == nil {
		run.HeadRef = head
	}
	state, err := guard.Snapshot(ctx)
	if err != nil {
		return &apperr.WorkflowError{Msg: "failed to record the protected state before the first step", Err: err}
	}
	baseline, err := json.Marshal(state)
	if err != nil {
		return &apperr.WorkflowError{Msg: "failed to record the protected state before the first step", Err: err}
	}
	run.ResumeBaseline = baseline
	return nil
}

// testSandbox resolves test.sandbox: bwrap into the paths the sandbox binds: the
// repository root writable, its git directories and roFiles (a worktree's .git file)
// read-only over it, $HOME hidden, and the configured binds.
func testSandbox(ctx context.Context, repo *repository.Repository, t config.TestConfig, roFiles []string) (*testexec.Sandbox, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, &apperr.ConfigError{Msg: "test.sandbox: cannot determine the home directory to hide", Err: err}
	}
	top, err := repo.TopLevel(ctx)
	if err != nil {
		return nil, err
	}
	gitDirs, err := repo.GitDirs(ctx)
	if err != nil {
		return nil, err
	}
	ro, rw := t.ResolveBinds(home)
	return &testexec.Sandbox{Home: home, RepoRoot: top, GitDirs: gitDirs, ReadOnlyFiles: roFiles, ReadOnly: ro, ReadWrite: rw}, nil
}

// configPattern returns the config file's path relative to the repository root when it
// lives inside the worktree, so implement cannot change the test command the next run
// executes; nil when the config is outside the worktree.
func configPattern(ctx context.Context, repo *repository.Repository, configPath string) []string {
	if rel := worktreeRel(ctx, repo, configPath); rel != "" {
		return []string{rel}
	}
	return nil
}

// worktreeRel returns p relative to the repository root, slash-separated, or "" when p is
// outside the worktree or cannot be resolved.
func worktreeRel(ctx context.Context, repo *repository.Repository, p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	// git reports the top level with symlinks resolved; so must p be, or a checkout
	// reached through a symlink would put every path "outside" the worktree.
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	top, err := repo.TopLevel(ctx)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(top, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}
