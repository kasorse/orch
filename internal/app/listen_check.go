package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/gitlab"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/projectctx"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/secretscan"
)

// The service's run of a ticket whose acceptance tests were written first, and the check after its
// green pipeline (specs/acceptance/SPEC.md §2.2, §2.3): the run gets the tests' diff as text, never a
// checkout of the tests' repository; the check runs the tests by Go against the deployed branch, and
// Go's table over its exit code ends the ticket.

// checkLog names the check's output in the ticket's run (logs/<name>.<stream>.log).
const checkLog = "acceptance-check"

// checkOutputHead starts the line keepCheckOutput writes before each check's output.
const checkOutputHead = "--- acceptance check at "

// acceptanceTestsPart is what the service's run of key is given of the tests the write step left
// (SPEC §2.2): their project and branch, and their diff base..sha read from the tests' clone,
// redacted, cut at its end to the service's limits.prompt.max_diff_bytes (at most
// domain.MaxAcceptanceDiff). configPath is the service's configuration. problem is why it cannot be
// given, "" when it can.
func (r *listenRunner) acceptanceTestsPart(key, configPath string) (*domain.AcceptanceTests, string) {
	a := r.entryOf(key).Acceptance
	if a == nil || a.Phase != listener.AcceptanceChecking || a.Base == "" || a.SHA == "" || a.Branch == "" {
		return nil, "the acceptance tests' commits are not recorded, so the service's run cannot be given them"
	}
	maxBytes := domain.MaxAcceptanceDiff
	if cfg, err := config.Load(configPath); err == nil {
		maxBytes = min(maxBytes, cfg.Limits.Prompt.DiffBytes())
	}
	dir := filepath.Join(r.servicesDir, a.Service)
	// The tests' deny list is the tests' configuration's, as for the write run's own diff.
	var extra []string
	if testsConfig, err := r.configFor(dir); err == nil {
		if cfg, err := config.Load(testsConfig); err == nil {
			extra = cfg.Context.ExtraDeny
		}
	}
	repo := &repository.Repository{Dir: dir, Executor: r.osExec}
	diff, err := acceptanceDiff(r.bg, repo, a.Base, a.SHA, projectctx.DenyMatcher(extra), maxBytes)
	if err != nil {
		r.logf("%s: cannot read the acceptance tests' diff: %s", key, firstLineOf(err.Error()))
		return nil, "the acceptance tests' diff cannot be read from the tests' clone"
	}
	return &domain.AcceptanceTests{Project: a.Project, Branch: a.Branch, Diff: diff}, ""
}

// acceptanceDiffRepo is what acceptanceDiff reads of the tests' repository.
type acceptanceDiffRepo interface {
	DiffNames(ctx context.Context, from, to string) ([]string, error)
	DiffCommits(ctx context.Context, from, to string, exclude []string) (string, error)
}

// acceptanceDiff is the tests' diff base..sha as the service's run reads it: a file on the deny list
// by name only, the rest redacted (secretscan), made valid UTF-8 without NUL, and cut at its end to
// maxBytes with a line that says so.
func acceptanceDiff(ctx context.Context, repo acceptanceDiffRepo, base, sha string, denied func(string) bool, maxBytes int) (string, error) {
	names, err := repo.DiffNames(ctx, base, sha)
	if err != nil {
		return "", err
	}
	var withheld []string
	for _, p := range names {
		if denied != nil && denied(p) {
			withheld = append(withheld, p)
		}
	}
	text, err := repo.DiffCommits(ctx, base, sha, withheld)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range withheld {
		fmt.Fprintf(&b, "Withheld (on the deny list): %q\n", p)
	}
	b.WriteString(secretscan.Redact(text))
	clean := strings.ReplaceAll(strings.ToValidUTF8(b.String(), "�"), "\x00", "")
	return cutEnd(clean, maxBytes), nil
}

// cutNoteRoom is what cutEnd keeps free for its note.
const cutNoteRoom = 160

// cutEnd is s when it fits max bytes, else its beginning up to the last line that fits, and a line
// that says how much was cut: never more than max bytes in all.
func cutEnd(s string, max int) string {
	if len(s) <= max {
		return s
	}
	keep := max - cutNoteRoom
	if keep < 0 {
		keep = 0
	}
	head := s[:keep]
	if i := strings.LastIndexByte(head, '\n'); i >= 0 {
		head = head[:i+1]
	} else {
		head = strings.ToValidUTF8(head, "")
	}
	note := fmt.Sprintf("[The diff is cut here: %d more bytes do not fit limits.prompt.max_diff_bytes.]\n", len(s)-len(head))
	if !strings.HasSuffix(head, "\n") && head != "" {
		head += "\n"
	}
	return head + note
}

// manualPipeline reports a merge request whose pipeline waits only on manual jobs.
func manualPipeline(mr domain.MergeRequest) bool {
	return mr.Pipeline != nil && mr.Pipeline.Status == "manual"
}

// startCheck is the pipeline loop's green verdict on a ticket whose acceptance tests are to be
// checked (SPEC §2.3): the check, instead of done, in a slot of the tests' service (A6), against the
// merge request's source branch. Without a free slot or with the tests' service busy the ticket
// waits for a later pass, its pipeline still green. Only the loop's goroutine starts it, as a run.
func (r *listenRunner) startCheck(key string, mr domain.MergeRequest, note string) error {
	e := r.entryOf(key)
	a := *e.Acceptance
	acc, problem := r.serviceAcceptance(e.Service)
	switch {
	case problem != "":
		return r.endCheckReport(key, problem)
	case acc == nil:
		// acceptance was taken out of the service's configuration: the ticket goes on without it (SPEC §5).
		r.logf("%s: its service has no acceptance section any more; its tests are not checked", key)
		return r.endWatch(key, listener.ResultDone, note, nil)
	}
	if note != "" && !manualPipeline(mr) {
		// Green only by the verdict's table (canceled, skipped, none, still running): the branch may not
		// be deployed, so the tests are not run against it. A manual pipeline ran every job up to its
		// manual ones (an environment's on_stop, a manual gate), so its deployment is checked: a check
		// that finds nothing deployed exits with no verdict and is reported.
		return r.endCheckReport(key, "the acceptance tests were not checked: the pipeline did not succeed ("+note+")")
	}
	if r.inSlot(key) || !r.canStart(a.Service) {
		// The ticket's run (a fix's given back to watching) has not given its slot back yet, or the
		// tests' service is busy.
		return nil
	}
	envBranch := mr.SourceBranch
	if problem := checkValuesProblem(key, envBranch, a.Tests); problem != "" {
		return r.endCheckReport(key, "the acceptance check cannot run: "+problem)
	}
	if err := r.update(key, func(e *listener.Entry) { e.Phase = listener.PhaseChecking }); err != nil {
		return err
	}
	r.logf("%s: the pipeline of !%d is green; checking its %d acceptance test(s) in %s against %s", key, e.Pipeline.IID, len(a.Tests), a.Service, envBranch)
	check := r.checkFn
	if check == nil {
		check = r.acceptanceCheck
	}
	// The pipeline that deployed what is checked: a fix's push is waited for past it.
	pipelineID := 0
	if mr.Pipeline != nil {
		pipelineID = mr.Pipeline.ID
	}
	r.startRun(key, a.Service, func() error {
		return r.afterCheck(key, envBranch, note, pipelineID, *acc, check(key, a, envBranch, *acc))
	})
	return nil
}

// endCheckReport ends a check that could not judge with Go's reason (SPEC §2.3): failed, or in a
// review round a note in the merge request.
func (r *listenRunner) endCheckReport(key, reason string) error {
	return r.endCheck(key, listener.ResultFailed, reason, listener.AcceptanceReport(jira.Escape, reason),
		listener.ReviewAcceptance(listener.CheckReport, "", reason, 0, nil))
}

// serviceAcceptance is the acceptance section of the service's configuration as it is now, nil when
// it has none; problem is why it cannot be read.
func (r *listenRunner) serviceAcceptance(service string) (*config.AcceptanceConfig, string) {
	configPath, err := r.configFor(filepath.Join(r.servicesDir, service))
	if err != nil {
		return nil, "the acceptance check cannot run: " + firstLineOf(err.Error())
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, "the acceptance check cannot run: the service's configuration does not load"
	}
	return cfg.Acceptance, ""
}

// checkValuesProblem checks what the check's environment is made of against its patterns (SPEC
// §2.3: all plain values): the ticket's key, the merge request's source branch and each test.
func checkValuesProblem(key, envBranch string, tests []string) string {
	switch {
	case !domain.ValidTicketKey(key):
		return fmt.Sprintf("%q is not an issue key", key)
	case !domain.ValidBranchName(envBranch) || strings.ContainsAny(envBranch, ", \t\n"):
		return fmt.Sprintf("the merge request's source branch %q is not a plain branch name", envBranch)
	case len(tests) == 0:
		return "no test is recorded"
	}
	for _, t := range tests {
		if !listener.ValidTestID(t) {
			return fmt.Sprintf("the test %q is not <path>#<method>", t)
		}
	}
	return ""
}

// acceptanceCheck runs the ticket's check against envBranch (SPEC §2.3): in a worktree of the tests'
// clone at the recorded sha, under the tests' configuration, with ORCH_ACCEPTANCE_TESTS,
// ORCH_ACCEPTANCE_ENV and ORCH_TICKET.
func (r *listenRunner) acceptanceCheck(key string, a listener.Acceptance, envBranch string, acc config.AcceptanceConfig) checkRun {
	res, err := r.checkout.prepare(r.ctx, a.Service, a.Project)
	if err != nil {
		if r.stopping() {
			return checkRun{cut: true}
		}
		r.logf("%s: cannot check out its tests' repository %s: %s", key, a.Project, firstLineOf(err.Error()))
		return checkRun{problem: "cannot run: the tests' repository cannot be checked out"}
	}
	configPath, err := r.configFor(res.Dir)
	if err != nil {
		return checkRun{problem: "cannot run: the tests' service has no configuration"}
	}
	return r.runCheckAt(key, "the acceptance check", res.Dir, configPath, "acceptance-"+key, a.SHA,
		acceptanceCheckEnv(a.Tests, envBranch, key), acc)
}

// checkVerdict is Go's table over a check (SPEC §2.3) and, for report, the reason the comment gives.
func checkVerdict(c checkRun, timeout time.Duration) (listener.CheckState, string) {
	if c.problem != "" {
		return listener.CheckReport, "the acceptance check " + c.problem
	}
	state := listener.CheckVerdict(c.result.ExitCode, c.timedOut)
	if state == listener.CheckReport {
		return state, listener.CheckReason(c.result.ExitCode, c.timedOut, timeout)
	}
	return state, ""
}

// afterCheck ends the ticket by its check's verdict (SPEC §2.3): green is the final comment with both
// merge requests and done (then reviewing, as any done ticket); red makes an acceptance fix run due
// while acceptance.max_fixes lasts (§4), which the loop starts, else blocked with the tests named;
// report is failed with Go's reason. After a review round (Q2) each verdict is a note in the merge
// request instead, and the ticket goes back to reviewing. The output stays in the ticket's run,
// redacted, never in a comment (§7). A check the listener's stop cut off decided nothing: the ticket stays checking, and on
// restart waits for its green pipeline again (recoverChecking). pipelineID is the pipeline that
// deployed what was checked (0 for none).
func (r *listenRunner) afterCheck(key, envBranch, note string, pipelineID int, acc config.AcceptanceConfig, c checkRun) error {
	if c.cut || r.stopping() {
		r.logf("%s: its acceptance check was cut off; it runs again when the listener starts again", key)
		return nil
	}
	e := r.entryOf(key)
	a := *e.Acceptance
	if c.ran {
		r.keepCheckOutput(key, e, c)
	}
	state, reason := checkVerdict(c, acc.CheckTimeout)
	switch state {
	case listener.CheckGreen:
		r.logf("%s: its acceptance tests pass against %s", key, envBranch)
		if reviewed(e) {
			return r.endRoundWatchNote(key, listener.ResultDone, listener.ReviewAcceptance(state, envBranch, "", a.Fixes, a.Tests))
		}
		return r.endWatchWith(key, listener.ResultDone, note, func(e listener.Entry, w listener.Watch, run *domain.Run) []string {
			body := r.mergeRequestBody(e.Service, run)
			if line := listener.PipelineLine(w.Fixes, note); line != "" {
				body = append(body, line)
			}
			return append(body, listener.AcceptanceDone(jira.Escape, r.mrLink(w), r.testsLink(a), a.Tests)...)
		})
	case listener.CheckRed:
		r.logf("%s: its acceptance tests failed against %s", key, envBranch)
		if limit := min(acc.MaxFixes, listener.MaxAcceptanceFixes); a.Fixes < limit {
			return r.dueAcceptanceFix(key, envBranch, pipelineID, limit, c)
		}
		return r.endCheck(key, listener.ResultBlocked, acceptanceRedReason,
			listener.AcceptanceRed(jira.Escape, envBranch, a.Fixes, a.Tests), listener.ReviewAcceptance(state, envBranch, "", a.Fixes, a.Tests))
	}
	r.logf("%s: its acceptance check could not judge: %s", key, reason)
	return r.endCheckReport(key, reason)
}

// endCheck ends a ticket whose check (or acceptance fix) did not pass, with body as the comment; in
// a review round (Q2) note is said in the merge request instead, and the ticket goes back to
// reviewing.
func (r *listenRunner) endCheck(key string, result listener.Result, reason string, body []string, note string) error {
	if reviewed(r.entryOf(key)) {
		return r.endRoundWatchNote(key, result, note)
	}
	return r.endWatchWith(key, result, oneLineText(reason, 900), func(listener.Entry, listener.Watch, *domain.Run) []string { return body })
}

// testsLink is the tests' Draft merge request as a wiki link, or their branch when its iid is not
// known.
func (r *listenRunner) testsLink(a listener.Acceptance) string {
	if a.MRIID > 0 {
		return listener.MRLink(a.MRIID, gitlab.MergeRequestURL(r.gitlabBase, a.Project, a.MRIID))
	}
	return "on branch " + jira.Escape(oneLineText(a.Branch, 255))
}

// keepCheckOutput appends the end of the check's output, redacted, to the ticket's run
// (logs/acceptance-check.{stdout,stderr}.log), each check under a line of its own. It never reaches a
// comment, the state or a log line (SPEC §7).
func (r *listenRunner) keepCheckOutput(key string, e listener.Entry, c checkRun) {
	if !listener.ValidRunID(e.RunID) {
		r.logf("%s: the acceptance check's output is not kept: the ticket's run is not known", key)
		return
	}
	head := fmt.Sprintf("%s%s: exit %d", checkOutputHead, r.now().UTC().Format(time.RFC3339), c.result.ExitCode)
	if c.timedOut {
		head += ", timed out"
	}
	head += " ---\n"
	store := persistence.NewStore(filepath.Join(r.servicesDir, e.Service, runsBaseDir))
	tail := checkTailOf(c)
	for _, s := range []struct{ stream, text string }{{"stdout", tail.stdout}, {"stderr", tail.stderr}} {
		text := s.text
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		if err := store.AppendCallLog(e.RunID, checkLog, s.stream, head+text); err != nil {
			r.logf("%s: the acceptance check's output is not kept: %s", key, firstLineOf(err.Error()))
			return
		}
	}
}

// tailOf is the end of s, at most n bytes, starting at a line when it is cut, valid UTF-8.
func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	tail := s[len(s)-n:]
	if i := strings.IndexByte(tail, '\n'); i >= 0 && i < len(tail)-1 {
		tail = tail[i+1:]
	}
	return strings.ToValidUTF8(tail, "")
}

// recoverChecking takes a ticket the listener's stop found checking back to watching (SPEC §5): the
// check writes nothing, so the green pipeline runs it again. An outcome it had decided is forgotten
// while nothing of it was written; one with a write begun is kept, and the watch writes what is left.
func (r *listenRunner) recoverChecking(key string) error {
	return r.update(key, func(e *listener.Entry) {
		e.Phase = listener.PhaseWatching
		if e.Writes.Comment.State == "" && e.Writes.Transition.State == "" {
			e.Outcome, e.Reason = "", ""
			if e.Review != nil && !reviewed(*e) {
				e.Review = nil
			}
		}
	})
}

// loadServiceConfig loads a service's configuration as a run does (chain.go's checkConfig): the org
// layer merged, then validated, so test.env_pass and test.sandbox set by the org reach the check.
func loadServiceConfig(path string) (config.Config, error) {
	orgPath, _ := config.FindOrgConfig(orgConfigEtcPath, os.Getenv)
	cfg, _, err := config.LoadLayered(path, orgPath)
	if err != nil {
		return config.Config{}, err
	}
	return cfg, config.Validate(cfg)
}

// acceptanceRedReason is the reason of a ticket whose acceptance tests stay red (SPEC §2.3).
const acceptanceRedReason = "the acceptance tests failed against the deployed branch"

// endDecidedCheck finishes the writes of a check (or acceptance fix) decided before the listener
// stopped, whose outcome recoverChecking kept, with an acceptance comment rather than the pipeline's:
// the done one with both merge requests, the red one with the tests, else the reason as it was kept.
func (r *listenRunner) endDecidedCheck(key string, mr domain.MergeRequest) error {
	e := r.entryOf(key)
	a := *e.Acceptance
	result, reason := e.Outcome, e.Reason
	return r.endWatchWith(key, result, reason, func(e listener.Entry, w listener.Watch, run *domain.Run) []string {
		switch {
		case result == listener.ResultDone:
			return append(r.mergeRequestBody(e.Service, run), listener.AcceptanceDone(jira.Escape, r.mrLink(w), r.testsLink(a), a.Tests)...)
		case reason == acceptanceRedReason:
			return listener.AcceptanceRed(jira.Escape, mr.SourceBranch, a.Fixes, a.Tests)
		case result == listener.ResultFailed:
			return listener.Failure(jira.Escape, reason, "")
		}
		return listener.Blocked(jira.Escape, reason)
	})
}
