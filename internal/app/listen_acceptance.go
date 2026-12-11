package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/action"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/gitlab"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/projectctx"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/secretscan"
	"github.com/kasorse/orch/internal/testexec"
)

// The write step of a ticket's acceptance tests (specs/acceptance/SPEC.md §2.1, §3): a listener run
// in the tests' service, its push a Draft merge request, Go's check of the tests it reports, and the
// red-first check against the environment without the change. Only after it does the service's run
// start; the two repositories never meet in one call.

// acceptanceTestsArtifact is the file the checked list is kept in, in the write run's artifacts.
const acceptanceTestsArtifact = "acceptance-tests.json"

// redFirstLog names the red-first check's output in the write run's logs (logs/<name>.<stream>.log).
const redFirstLog = "acceptance-red-first"

// acceptanceFor is the service's acceptance section when the ticket wants it (SPEC §2, O4): a
// label of acceptance.when.labels on the ticket as it was claimed. nil for a service without the
// section, a ticket without such a label, and a configuration that does not load (the run reports
// that, as before).
func acceptanceFor(configPath string, labels []string) *config.AcceptanceConfig {
	svc, err := config.Load(configPath)
	if err != nil || svc.Acceptance == nil || !listener.AcceptanceWanted(labels, svc.Acceptance.Labels) {
		return nil
	}
	a := *svc.Acceptance
	return &a
}

// writeAcceptance is the write step of the ticket key (SPEC §2.1). ended is true when the ticket's
// cycle ended here (its outcome written), or the listener stops or cannot go on; false with a nil
// error means the tests are written, checked and (with red_first) red without the change: the
// service's run goes on. prior, when set, is an earlier cycle's tests whose Draft merge request is
// open (Q4): the write step is then a revise update run of it, which keeps its tests and may change
// them, never a new run that would push to its branch. restart says the ticket had ai-restart's label.
func (r *listenRunner) writeAcceptance(key string, ticket domain.Ticket, text string, attempt int, stages []domain.Stage, acc config.AcceptanceConfig, prior *listener.Acceptance, restart bool) (ended bool, err error) {
	testsService := acc.TestsService()
	// The tests' slot, beside the service's the ticket holds (SPEC A6): one run at a time in a clone.
	if !r.holdTests(key, testsService) {
		return true, r.endInfra(key, fmt.Errorf("a run is in progress in its tests' service %s", testsService))
	}
	defer r.releaseTests(key)
	// Written before the run starts (SPEC §5).
	if err := r.update(key, func(e *listener.Entry) {
		next := &listener.Acceptance{Project: acc.Project, Service: testsService, Phase: listener.AcceptanceWriting}
		if prior != nil {
			// The tests' merge request, its branch, the base the tests were first written on, and the
			// tests Go last checked and their commit, which an update that changes nothing keeps.
			next.Branch, next.Base, next.MRIID, next.SHA, next.Tests = prior.Branch, prior.Base, prior.MRIID, prior.SHA, prior.Tests
		}
		e.Acceptance = next
	}); err != nil {
		return true, err
	}
	if prior != nil {
		return r.rewriteAcceptance(key, text, attempt, acc, *prior, restart)
	}
	res, err := r.checkout.prepare(r.ctx, testsService, acc.Project)
	if err != nil {
		return true, r.checkoutProblem(key, err)
	}
	// The tests' configuration decides how they are written, found as any service's (SPEC A2).
	configPath, err := r.configFor(res.Dir)
	if err != nil {
		return true, r.endBefore(key, listener.ResultFailed, err.Error())
	}
	task, err := r.writeTaskAs(ticket, text, attempt, stages, &listenerAcceptance{Instructions: acc.InstructionsText})
	if err != nil {
		return true, r.endInfra(key, err)
	}
	if r.stopping() {
		return true, nil
	}
	if err := r.update(key, func(e *listener.Entry) { e.Phase, e.StartedAt = listener.PhaseRunning, r.now().UTC() }); err != nil {
		return true, err
	}
	out, logPath, closeLog := r.runLog(key, attempt)
	defer closeLog()
	r.logf("%s: writing its acceptance tests in %s%s", key, testsService, logSuffix(logPath))
	// The run sees the tests' clone and the ticket, nothing of the service (SPEC §7).
	line := r.runCall(key, false, func(ctx context.Context) error {
		return r.runListenerTask(ctx, res.Dir, configPath, &task, out)
	})
	return r.afterWrite(key, res.Dir, configPath, acc, line)
}

// rewriteAcceptance is the write step while the tests' Draft merge request prior names is open (SPEC
// Q4): after ai-restart (restart), or for a ticket taken up again whose write step pushed and did not
// finish. A revise update run of it in the tests' service, with Go's requirement, the ticket as it is
// now, the operator's instructions and Go's rule, asked for acceptance_tests as the write run is. The
// caller holds the tests' slot.
func (r *listenRunner) rewriteAcceptance(key, text string, attempt int, acc config.AcceptanceConfig, prior listener.Acceptance, restart bool) (bool, error) {
	testsService := acc.TestsService()
	res, err := r.checkout.prepare(r.ctx, testsService, acc.Project)
	if err != nil {
		return true, r.checkoutProblem(key, err)
	}
	configPath, err := r.configFor(res.Dir)
	if err != nil {
		return true, r.endBefore(key, listener.ResultFailed, err.Error())
	}
	req := reviseRequest{
		Target:      gitlab.MergeRequestURL(r.gitlabBase, acc.Project, prior.MRIID),
		Requirement: listener.AcceptanceRewriteRequirement(key, restart) + "\n\nThe ticket as it is now:\n\n" + text,
		Criteria:    listener.AcceptanceRewriteCriteria(),
		gitlab:      r.cfg.GitLab, client: r.reviseClient,
		acceptanceWrite: &domain.AcceptanceWrite{Instructions: acc.InstructionsText},
	}
	if r.stopping() {
		return true, nil
	}
	if err := r.update(key, func(e *listener.Entry) { e.Phase, e.StartedAt = listener.PhaseRunning, r.now().UTC() }); err != nil {
		return true, err
	}
	out, logPath, closeLog := r.runLog(key, attempt)
	defer closeLog()
	r.logf("%s: updating its acceptance tests on !%d in %s%s", key, prior.MRIID, testsService, logSuffix(logPath))
	line := r.runCall(key, false, func(ctx context.Context) error {
		return r.runRevise(ctx, res.Dir, configPath, &req, out)
	})
	return r.afterWrite(key, res.Dir, configPath, acc, line)
}

// afterWrite takes the write run's result. A run that did not get as far as the tests' merge request
// (testsAt) ends the ticket as any run would, and the service's run does not start (SPEC §2.1). One
// that did has its list of tests checked (§3) - or, for an update that changed nothing at the commit
// they were recorded at, the recorded ones kept (Q4) - recorded, and with red_first run against the
// environment without the change.
func (r *listenRunner) afterWrite(key, dir, configPath string, acc config.AcceptanceConfig, line runResult) (bool, error) {
	var run *domain.Run
	if listener.ValidRunID(line.RunID) {
		loaded, err := persistence.NewStore(filepath.Join(dir, runsBaseDir)).LoadRun(line.RunID)
		if err != nil {
			r.logf("%s: cannot read run %s: %s", key, line.RunID, firstLineOf(err.Error()))
		} else {
			run = loaded
		}
	}
	if listener.CutOff(line.ExitCode, r.stopping()) {
		if err := r.update(key, func(e *listener.Entry) { e.Interrupted = true }); err != nil {
			return true, err
		}
		r.logf("%s: the acceptance write run was interrupted", key)
		return true, nil
	}
	return r.afterWriteRun(key, dir, configPath, acc, line, run)
}

// afterWriteRun is afterWrite once the run (nil when there is none to read) is known and was not cut
// off.
func (r *listenRunner) afterWriteRun(key, dir, configPath string, acc config.AcceptanceConfig, line runResult, run *domain.Run) (bool, error) {
	head, reached := testsAt(run)
	if !reached {
		// No push, no merge request: the ticket ends as any run's. The run lives in the tests'
		// service, so the entry does not name it as the ticket's run. Without a merge request
		// afterRunIn neither watches a pipeline nor reads review threads (SPEC §11).
		return true, r.afterRunIn(key, dir, line, false)
	}
	// From here on the run opened the tests' Draft merge request, or updated it (Q4), or left it as
	// it was: it is never taken as the ticket's merge request, so whatever goes wrong ends here,
	// failed, with Go's reason.
	rewrite := rewriteOf(run)
	recorded := r.entryOf(key).Acceptance
	branch, base, sha, iid := "", "", head, run.MR.IID
	if run.Worktree != nil {
		branch, base = run.Worktree.Branch, run.Worktree.BaseRef
	}
	if rewrite != nil {
		// The merge request's branch, and the base the tests were first written on: the earlier
		// tests that stay are the ticket's too.
		branch, iid = rewrite.Branch, rewrite.MR.IID
		if recorded != nil && fullSHA(recorded.Base) {
			base = recorded.Base
		}
	}
	if !domain.ValidBranchName(branch) || !fullSHA(sha) || !fullSHA(base) {
		return true, r.endWrite(key, line, run, listener.ResultFailed,
			"the acceptance write run left no branch and commit to check its tests at")
	}
	var tests []string
	kept := rewrite != nil && unchanged(run) && recorded != nil && recorded.SHA == sha && len(recorded.Tests) > 0
	if kept {
		// The update changed nothing and the merge request's head is still the commit Go checked
		// the recorded tests at: they still prove the ticket as it is now, and are kept. red_first
		// runs again, as after any write step: an earlier one may have found them green.
		tests = recorded.Tests
	} else {
		if rewrite != nil && unchanged(run) {
			// The update changed nothing, but the branch moved since the tests were recorded (a
			// person's push): the list the run reported is checked at its head, as a push's.
			r.logf("%s: the update of its acceptance tests changed nothing; they are checked at the head of !%d", key, iid)
		}
		repo := &repository.Repository{Dir: dir, Executor: r.osExec}
		var problem string
		if tests, problem = r.reportedTests(key, dir, configPath, repo, run, base, sha); problem != "" {
			r.logf("%s: the acceptance tests are refused: %s", key, problem)
			return true, r.endWrite(key, line, run, listener.ResultFailed, "the acceptance tests the write run reported cannot be used: "+problem)
		}
	}
	if err := r.update(key, func(e *listener.Entry) {
		if e.Acceptance == nil {
			e.Acceptance = &listener.Acceptance{Project: acc.Project, Service: acc.TestsService(), Phase: listener.AcceptanceWriting}
		}
		next := *e.Acceptance
		next.Branch, next.SHA, next.MRIID, next.Tests, next.Base = branch, sha, iid, tests, base
		e.Acceptance = &next
	}); err != nil {
		return true, err
	}
	if err := saveAcceptanceTests(dir, run.ID, acc.Project, branch, sha, tests); err != nil {
		r.logf("%s: %s is not written: %s", key, acceptanceTestsArtifact, firstLineOf(err.Error()))
	}
	if kept {
		r.logf("%s: the update of its acceptance tests on !%d changed nothing; the %d test(s) checked before are kept", key, iid, len(tests))
	} else {
		r.logf("%s: %d acceptance test(s) written on %s (!%d)", key, len(tests), branch, iid)
	}

	if acc.RedFirst {
		if r.stopping() {
			return true, nil
		}
		result, reason := r.redFirst(key, dir, configPath, run.ID, sha, tests, acc)
		switch {
		case r.stopping():
			// Cut off: nothing was decided. The check writes nothing, so it can run again.
			return true, nil
		case result == listener.ResultBlocked:
			r.logf("%s: the acceptance tests pass without the change", key)
			return true, r.endWriteBody(key, line, run, result, reason, listener.AcceptanceRedFirst(jira.Escape, branch, tests))
		case result != "":
			r.logf("%s: the red-first check could not judge: %s", key, reason)
			return true, r.endWrite(key, line, run, result, reason)
		}
		r.logf("%s: the acceptance tests are red without the change, as they should be", key)
	}
	if err := r.update(key, func(e *listener.Entry) {
		next := *e.Acceptance
		next.Phase = listener.AcceptanceChecking
		e.Acceptance = &next
	}); err != nil {
		return true, err
	}
	if e := r.entryOf(key); !kept && e.Writes.Written.State == "" && !r.jiraAuth.Load() {
		link := ""
		if iid > 0 {
			link = listener.MRLink(iid, gitlab.MergeRequestURL(r.gitlabBase, acc.Project, iid))
		}
		text := r.compose(listener.AcceptanceWritten(jira.Escape, acc.Project, branch, link, tests), run.ID)
		if err := r.commentOnce(key, func(e *listener.Entry) *listener.Write { return &e.Writes.Written }, text); err != nil {
			return true, err
		}
	}
	return false, nil
}

// endWrite ends the ticket after a write run that pushed but cannot go on: failed or blocked, with
// reason as the comment, and an attempt counted (a run ran).
func (r *listenRunner) endWrite(key string, line runResult, run *domain.Run, result listener.Result, reason string) error {
	return r.endWriteBody(key, line, run, result, reason, listener.Failure(jira.Escape, reason, ""))
}

func (r *listenRunner) endWriteBody(key string, line runResult, run *domain.Run, result listener.Result, reason string, body []string) error {
	if err := r.update(key, func(e *listener.Entry) {
		e.Outcome = result
		e.Interrupted = false
		e.Reason = oneLineText(reason, 900)
		e.Attempts++
		e.Retries = 0
	}); err != nil {
		return err
	}
	return r.write(key, listener.Decision{Comment: listener.CommentFailure, Transition: result, Counted: true},
		&outcome{run: run, line: line, body: body})
}

// rewriteOf is the revise source of the write step's update of the tests' open merge request (Q4),
// nil for a write run.
func rewriteOf(run *domain.Run) *domain.ReviseSource {
	if run == nil || run.Task.Source == nil || run.Task.Source.Revise == nil || run.Task.Source.Revise.MR == nil {
		return nil
	}
	return run.Task.Source.Revise
}

// testsAt is the commit the write step's run left the tests at, and whether it got as far as the
// tests' Draft merge request: a write run's push that opened it, an update's push to it (Q4), or an
// update that completed having changed nothing, which leaves them at the merge request's head it
// started from. Its end is then Go's to judge (afterWriteRun), never a run's that delivered nothing.
func testsAt(run *domain.Run) (sha string, reached bool) {
	if run == nil || run.MR == nil {
		return "", false
	}
	rewrite := rewriteOf(run)
	switch {
	case run.MR.State == domain.MRCreated, rewrite != nil && run.MR.State == domain.MRUpdated:
		return run.Commit, true
	case rewrite != nil && unchanged(run):
		return rewrite.BaseRef, true
	}
	return "", false
}

// reportedTests reads the list the write run's last implementation reported and checks it against
// the diff base..head (SPEC §3); problem is why it is refused, "" when it is not.
func (r *listenRunner) reportedTests(key, dir, configPath string, repo acceptanceRepo, run *domain.Run, base, head string) (tests []string, problem string) {
	d := &action.Dispatcher{}
	if err := d.Restore(run, persistence.NewStore(filepath.Join(dir, runsBaseDir))); err != nil {
		r.logf("%s: cannot read the implementation of run %s: %s", key, run.ID, firstLineOf(err.Error()))
		return nil, "the run's implementation cannot be read"
	}
	var reported []string
	if impl := d.LastImplementation(); impl != nil {
		reported = impl.AcceptanceTests
	}
	var extra []string
	if cfg, err := config.Load(configPath); err == nil {
		extra = cfg.Context.ExtraDeny
	}
	return checkAcceptanceTests(r.bg, repo, base, head, reported, projectctx.DenyMatcher(extra))
}

// acceptanceRepo is what checkAcceptanceTests reads of the tests' repository.
type acceptanceRepo interface {
	DiffNumstat(ctx context.Context, from, to string, exclude []string) ([]repository.FileChange, error)
	ShowFile(ctx context.Context, ref, rel string) (content string, ok bool, err error)
}

// checkAcceptanceTests is Go's check of the reported tests (SPEC §3): each is <path>#<method>; the
// path is a file the diff base..head changed, relative to the repository, not on the deny list; the
// method's name occurs in that file at head. A list that is empty, too long or names a test twice
// is refused too. Go does not parse test code: the name occurring as a word is the check.
func checkAcceptanceTests(ctx context.Context, repo acceptanceRepo, base, head string, reported []string, denied func(string) bool) ([]string, string) {
	switch {
	case len(reported) == 0:
		return nil, "the list is empty: the run reported no test method in acceptance_tests"
	case len(reported) > listener.MaxAcceptanceTests:
		return nil, fmt.Sprintf("%d tests, at most %d", len(reported), listener.MaxAcceptanceTests)
	}
	changes, err := repo.DiffNumstat(ctx, base, head, nil)
	if err != nil {
		return nil, "the run's diff cannot be read"
	}
	changed := make(map[string]bool, len(changes))
	for _, c := range changes {
		changed[c.Path] = true
	}
	files := map[string]string{}
	tests := make([]string, 0, len(reported))
	for _, s := range reported {
		id, err := listener.ParseTestID(strings.TrimSpace(s))
		if err != nil {
			return nil, err.Error()
		}
		name := id.String()
		switch {
		case slices.Contains(tests, name):
			return nil, fmt.Sprintf("%q is listed twice", name)
		case !changed[id.Path]:
			return nil, fmt.Sprintf("%q: %s is not a file the run changed", name, id.Path)
		case denied != nil && denied(id.Path):
			return nil, fmt.Sprintf("%q: %s is on the deny list", name, id.Path)
		}
		content, seen := files[id.Path]
		if !seen {
			text, ok, err := repo.ShowFile(ctx, head, id.Path)
			if err != nil || !ok {
				return nil, fmt.Sprintf("%q: %s cannot be read at the run's head", name, id.Path)
			}
			content, files[id.Path] = text, text
		}
		if !containsWord(content, id.Method) {
			return nil, fmt.Sprintf("%q: the method %s is not in %s at the run's head", name, id.Method, id.Path)
		}
		tests = append(tests, name)
	}
	return tests, ""
}

// containsWord reports whether word occurs in text as a whole word: with no ASCII letter, digit or _
// right before or after it.
func containsWord(text, word string) bool {
	if word == "" {
		return false
	}
	for from := 0; from < len(text); {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		if (start == 0 || !isWordByte(text[start-1])) && (end == len(text) || !isWordByte(text[end])) {
			return true
		}
		from = start + 1
	}
	return false
}

func isWordByte(c byte) bool {
	return c == '_' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// fullSHA reports whether s is a full commit id (40 or 64 lower-case hex digits).
func fullSHA(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

// saveAcceptanceTests writes artifacts/acceptance-tests.json in the write run's directory: the tests
// Go checked, where they are. A record, never read back.
func saveAcceptanceTests(dir, runID, project, branch, sha string, tests []string) error {
	data, err := json.MarshalIndent(struct {
		Project string   `json:"project"`
		Branch  string   `json:"branch"`
		SHA     string   `json:"sha"`
		Tests   []string `json:"tests"`
	}{project, branch, sha, tests}, "", "  ")
	if err != nil {
		return err
	}
	artifacts := filepath.Join(dir, filepath.FromSlash(runsBaseDir), runID, "artifacts")
	if err := os.MkdirAll(artifacts, 0o755); err != nil {
		return err
	}
	return persistence.ReplaceFile(filepath.Join(artifacts, acceptanceTestsArtifact), append(data, '\n'))
}

// redFirst runs the check against the environment without the change (SPEC §2.1, Q1): in a worktree
// of the tests' clone at sha, by Go. result is "" when the tests are red (exit 1), what is wanted;
// blocked when they pass (exit 0); failed for anything else, with reason.
func (r *listenRunner) redFirst(key, dir, configPath, runID, sha string, tests []string, acc config.AcceptanceConfig) (listener.Result, string) {
	c := r.runCheckAt(key, "the red-first check", dir, configPath, runID+".acceptance", sha, acceptanceCheckEnv(tests, "", key), acc)
	if c.ran {
		store := persistence.NewStore(filepath.Join(dir, runsBaseDir))
		// The output is untrusted, like a test's: redacted before it is stored, never in a comment (§7).
		_ = store.AppendCallLog(runID, redFirstLog, "stdout", secretscan.Redact(c.result.Stdout))
		_ = store.AppendCallLog(runID, redFirstLog, "stderr", secretscan.Redact(c.result.Stderr))
	}
	switch {
	case c.cut:
		return "", ""
	case c.problem != "":
		return listener.ResultFailed, "the red-first check " + c.problem
	}
	return redFirstOutcome(c.result.ExitCode, c.timedOut, acc.CheckTimeout)
}

// checkRun is what one run of acceptance.check.command came to.
type checkRun struct {
	result   domain.TestResult
	timedOut bool
	// ran is true once the command was started: its output is to be kept.
	ran bool
	// problem is why the check could not judge before any exit code, as Go words it after "the
	// check " ("cannot run: …", "could not run its command"); "" when it ran to its end.
	problem string
	// cut is true when the listener's stop cut it off: nothing was decided.
	cut bool
}

// runCheckAt runs acc.check.command by Go in a worktree of the tests' clone dir at sha, named name
// beside the runs' worktrees, as test.command runs under the tests' configuration at configPath: its
// test.env_pass and its test.sandbox (SPEC §1). env is what the command gets beside the test
// environment; what names the check in the log.
func (r *listenRunner) runCheckAt(key, what, dir, configPath, name, sha string, env []string, acc config.AcceptanceConfig) checkRun {
	cfg, err := loadServiceConfig(configPath)
	if err != nil {
		return checkRun{problem: "cannot run: the tests' configuration does not load"}
	}
	repo := &repository.Repository{Dir: dir, Executor: r.osExec}
	wt, cleanup, err := acceptanceWorktree(r.ctx, repo, name, sha)
	if err != nil {
		r.logf("%s: %s", key, firstLineOf(err.Error()))
		return checkRun{problem: "cannot run: its worktree of the tests cannot be made", cut: r.stopping()}
	}
	defer cleanup()
	// What the check gets is what test.command gets in the tests' configuration (SPEC §1).
	execution.AllowTestEnv(cfg.Test.EnvPass...)
	runner := &testexec.Runner{Executor: r.osExec, BaseEnv: execution.CheckEnv(acc.CheckEnvPass)}
	if cfg.Test.Sandboxed() {
		wtRepo := &repository.Repository{Dir: wt, Executor: r.osExec}
		sandbox, err := testSandbox(r.ctx, wtRepo, cfg.Test, []string{filepath.Join(wt, ".git")})
		if err != nil {
			return checkRun{problem: "cannot run: its sandbox cannot be set up", cut: r.stopping()}
		}
		runner.Sandbox = sandbox
	}
	result, timedOut, runErr := runAcceptanceCheck(r.ctx, runner, acc.CheckCommand, wt, env, acc.CheckTimeout)
	// The values of acceptance.check.env_pass never leave the check: its output reaches the logs and
	// a fix run's evidence.
	result.Stdout, result.Stderr = redactValues(result.Stdout, acc.CheckEnvPass), redactValues(result.Stderr, acc.CheckEnvPass)
	c := checkRun{result: result, timedOut: timedOut, ran: true}
	if runErr != nil && !timedOut {
		if r.stopping() {
			c.cut = true
			return c
		}
		r.logf("%s: %s did not run: %s", key, what, firstLineOf(runErr.Error()))
		c.problem = "could not run its command"
	}
	return c
}

// redactValues replaces in text the value of each variable names (of at least 4 bytes, so that no
// common word goes) with [REDACTED:<name>].
func redactValues(text string, names []string) string {
	for _, n := range names {
		if v := os.Getenv(n); len(v) >= 4 {
			text = strings.ReplaceAll(text, v, "[REDACTED:"+n+"]")
		}
	}
	return text
}

// redFirstOutcome is Go's table for the red-first check (SPEC §2.1): exit 1, red, goes on (""); exit
// 0 means the tests pass without the change, blocked; any other exit or the timeout is failed with
// the reason CheckReason gives.
func redFirstOutcome(exit int, timedOut bool, timeout time.Duration) (listener.Result, string) {
	switch listener.CheckVerdict(exit, timedOut) {
	case listener.CheckRed:
		return "", ""
	case listener.CheckGreen:
		return listener.ResultBlocked, "the acceptance tests pass without the change, so they do not test it"
	}
	return listener.ResultFailed, "the red-first check could not judge the tests: " + listener.CheckReason(exit, timedOut, timeout)
}

// acceptanceCheckEnv is what check.command gets beside the test environment (SPEC §2.3): the tests,
// the environment's branch ("" for the shared one, red first) and the ticket.
func acceptanceCheckEnv(tests []string, envBranch, key string) []string {
	return []string{
		"ORCH_ACCEPTANCE_TESTS=" + listener.AcceptanceTestsValue(tests),
		"ORCH_ACCEPTANCE_ENV=" + envBranch,
		"ORCH_TICKET=" + key,
	}
}

// runAcceptanceCheck runs command in dir through runner, bounded by timeout. timedOut reports a check
// that ran past it, whatever it exited with.
func runAcceptanceCheck(ctx context.Context, runner *testexec.Runner, command, dir string, env []string, timeout time.Duration) (domain.TestResult, bool, error) {
	checkCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, err := runner.Run(checkCtx, command, dir, testexec.RunOptions{Env: env})
	timedOut := ctx.Err() == nil && (errors.Is(checkCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded))
	return result, timedOut, err
}

// acceptanceWorktree makes a detached worktree of repo at sha for the check, beside the runs'
// worktrees (under the same lock), and returns its path and the function that removes it.
func acceptanceWorktree(ctx context.Context, repo *repository.Repository, name, sha string) (string, func(), error) {
	common, err := repo.CommonDir(ctx)
	if err != nil {
		return "", nil, err
	}
	state, err := persistence.StateDir()
	if err != nil {
		return "", nil, err
	}
	path := persistence.WorktreePath(state, common, name)
	if err := os.RemoveAll(path); err != nil {
		return "", nil, fmt.Errorf("cannot clear %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", nil, err
	}
	unlock, err := persistence.LockWorktrees(filepath.Dir(path))
	if err != nil {
		return "", nil, err
	}
	_ = repo.PruneWorktrees(ctx)
	_, err = repo.AddDetachedWorktree(ctx, path, sha)
	unlock()
	if err != nil {
		return "", nil, err
	}
	return path, func() {
		bg := context.WithoutCancel(ctx)
		unlock, err := persistence.LockWorktrees(filepath.Dir(path))
		if err != nil {
			return
		}
		defer unlock()
		// The check may leave files (build output): they are not a result.
		if repo.RemoveWorktree(bg, path) != nil {
			_ = os.RemoveAll(path)
			_ = repo.PruneWorktrees(bg)
		}
	}, nil
}
