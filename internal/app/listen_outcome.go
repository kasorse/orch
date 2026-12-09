package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync/atomic"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/gitlab"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/secretscan"
)

// outcome is what is known of a finished run when its outcome is written: the run as it is on
// disk, and the result the call returned (the value of the JSON line `run --output json` writes).
type outcome struct {
	run  *domain.Run
	line runResult
	// body, when set, is the comment's body as the caller made it (the end of a pipeline watch).
	body []string
	// answer is the redacted answer of a run without development (runAnswer), "" for any other.
	answer string
}

// listenRunHook, when set, is called with the ticket's key inside the contained call of a run, just
// before the run (SetListenRunHook), in the run's own goroutine: runs of different services call it
// at the same time. It exists for the integration tests, which make it panic or hold the run;
// nothing sets it in production, and no run writes it (specs/embed/SPEC.md §2.6).
var listenRunHook atomic.Pointer[func(key string)]

// SetListenRunHook makes hook run inside every run the listener makes, before the run, and returns
// a function that puts the previous hook back. It exists for the integration tests, which live in
// another package and inject a panic with it, or a barrier that holds two runs at once (the hook
// blocks until both are in it).
func SetListenRunHook(hook func(key string)) (restore func()) {
	var next *func(key string)
	if hook != nil {
		next = &hook
	}
	previous := listenRunHook.Swap(next)
	return func() { listenRunHook.Store(previous) }
}

// execute makes one call of the run (runTask for a new ticket, resumeRun for an interrupted one) in
// the service's directory dir, in this process, and writes its outcome. The call gets a context
// derived from the listener's, so a stop reaches the step in flight (specs/embed/SPEC.md §2.5), and
// a recorder, from which the result is built exactly as the JSON line of `run --output json` is
// (§2.2). A panic in the call is contained here (§2.2): it is the run's, never the listener's.
//
// progress is true for the ticket's own run and its resume, never for a fix or review run: with
// listener.progress the context then carries the function its steps report to, and the ticket's
// writer keeps the progress comment until the call returns (specs/listener-ticket/SPEC.md §1.3).
func (r *listenRunner) execute(key, dir string, progress bool, call func(ctx context.Context) error) error {
	return r.afterRun(key, dir, r.runCall(key, progress, call))
}

// runCall makes the call as execute does and returns its result, writing nothing: the acceptance
// write step (listen_acceptance.go) decides what follows from it.
func (r *listenRunner) runCall(key string, progress bool, call func(ctx context.Context) error) runResult {
	ctx, rec := withResultRecorder(r.ctx)
	var pw *progressWriter
	if progress {
		if pw = r.startProgress(key); pw != nil {
			ctx = withProgress(ctx, pw.report)
		}
	}
	err := r.contained(key, func() error {
		if h := listenRunHook.Load(); h != nil {
			(*h)(key)
		}
		return call(ctx)
	})
	pw.stop()
	return buildResult(rec, err)
}

// contained calls f and turns a panic in it into an error: "internal error: " and the first line of
// what was panicked with, never a prompt, a diff or an environment (specs/embed/SPEC.md §6). The
// goroutine's stack goes to stderr, where the listener logs.
func (r *listenRunner) contained(key string, f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			stack := debug.Stack()
			first := oneLineText(firstLineOf(fmt.Sprint(p)), 300)
			fmt.Fprintf(r.stderr, "listen: %s: the run panicked: %s\n%s\n", key, first, stack)
			err = errors.New("internal error: " + first)
		}
	}()
	return f()
}

// afterRun decides the outcome of a run that returned res, records it and writes it to Jira.
func (r *listenRunner) afterRun(key, dir string, res runResult) error {
	return r.afterRunIn(key, dir, res, true)
}

// afterRunIn is afterRun; own is false for a run in another service than the ticket's (the
// acceptance write run in the tests' service), which the entry does not record as its run.
func (r *listenRunner) afterRunIn(key, dir string, res runResult, own bool) error {
	line, code := res, res.ExitCode
	e := r.entryOf(key)
	var run *domain.Run
	if listener.ValidRunID(line.RunID) {
		if loaded, err := persistence.NewStore(filepath.Join(dir, runsBaseDir)).LoadRun(line.RunID); err == nil {
			run = loaded
			if own {
				e.RunID, e.RunDir = line.RunID, listener.RunDir(e.Service, line.RunID)
			}
		} else {
			r.logf("%s: cannot read run %s: %s", key, line.RunID, firstLineOf(err.Error()))
		}
	}
	if listener.CutOff(code, r.stopping()) {
		// Cut off by the listener's stop: the run is resumed on restart.
		e.Interrupted = true
		if err := r.setEntry(key, e); err != nil {
			return err
		}
		r.logf("%s: the run was interrupted; it is resumed when the listener starts again", key)
		return nil
	}
	if e.Pipeline != nil {
		return r.afterFix(key, e, run, line)
	}
	if e.Review != nil && e.Review.Upto > 0 {
		return r.afterReview(key, e, run, line)
	}
	reason := line.FailureReason
	if reason == "" && run != nil {
		reason = run.FailureReason
	}
	mrCreated := run != nil && run.MR != nil && run.MR.State == domain.MRCreated
	answer := ""
	if code == listener.ExitOK && !mrCreated {
		answer = r.runAnswer(key, dir, run)
	}
	d := listener.Decide(listener.RunOutcome{
		ExitCode: code, FailureKind: line.FailureKind, FailureReason: reason,
		MRCreated: mrCreated, Answered: answer != "",
	})
	if d.Transition != listener.ResultNone {
		// The progress comment says the run ended before the outcome's comment follows it.
		r.endProgress(key, firstNonEmpty(line.RunID, e.RunID), d.Transition)
	}
	if d.Comment == listener.CommentMergeRequest && r.lc.Pipeline != nil && r.pipelines != nil {
		// Not done yet: the merge request's pipeline is waited for (specs/pipeline-loop/SPEC.md §4).
		if project, iid, ok := gitlab.ParseMergeRequestURL(r.gitlabBase, run.MR.URL); ok {
			return r.startWatch(key, e, project, iid)
		}
	}
	if d.Comment == listener.CommentMergeRequest && r.lc.Review != nil && r.notes != nil {
		// Done, and its merge request's threads are read from now on (specs/review-loop/SPEC.md §4).
		if project, iid, ok := gitlab.ParseMergeRequestURL(r.gitlabBase, run.MR.URL); ok {
			e.Review = &listener.ReviewWatch{Project: project, IID: iid}
		}
	}
	e.Interrupted = false
	if d.Transition == listener.ResultNone {
		// The run was cancelled by someone else: it stays where it is, to be resumed on restart.
		e.Interrupted = true
		return r.setEntry(key, e)
	}
	e.Outcome = d.Transition
	if d.Counted {
		e.Attempts++
		e.Retries = 0
	}
	if d.Backoff {
		e.Retries++
		e.NextTryAt = r.now().UTC().Add(listener.Backoff(r.lc.PollInterval, e.Retries))
	}
	if err := r.setEntry(key, e); err != nil {
		return err
	}
	if d.Stop {
		r.setStop(&apperr.ConfigError{Msg: fmt.Sprintf("the run of %s failed on a credential: %s", key, firstLineOf(firstNonEmpty(line.Error, reason)))})
	}
	if code != listener.ExitOK {
		r.logf("%s: the run ended with exit %d", key, code)
	}
	return r.write(key, d, &outcome{run: run, line: line, answer: answer})
}

// write is the end of a cycle (SPEC §8): the comment and the transition for the outcome recorded in
// the entry, each with its intent in the state before the request, and the status read again before
// the transition. A write that is already recorded is not made again, and one with an intent and no
// result is not repeated: it may have reached Jira. A failed write is a log line, not a retry loop.
func (r *listenRunner) write(key string, d listener.Decision, oc *outcome) error {
	e := r.entryOf(key)
	target := r.transitionName(e.Outcome)
	startStatus := e.Status
	if startStatus == "" {
		startStatus = r.lc.Transitions.Start
	}

	moved := ""
	canMove := target != "" && e.Writes.Transition.State == ""
	if canMove || (d.Comment != listener.CommentNone && e.Writes.Comment.State == "") {
		status, err := r.jira.Status(r.bg, key)
		switch {
		case err != nil:
			r.isAuth(err)
			r.logf("%s: cannot read its status, so it is not moved: %s", key, firstLineOf(err.Error()))
			canMove = false
		case !strings.EqualFold(status, startStatus):
			moved = status
			canMove = false
			r.logf("%s: it is in %s now, not in %s: the outcome is commented, the ticket is not moved", key, status, startStatus)
		}
	}

	if d.Comment != listener.CommentNone && e.Writes.Comment.State == "" && !r.jiraAuth.Load() {
		var after []string
		if moved != "" && target != "" {
			after = []string{"", listener.Moved(jira.Escape, moved, target)}
		}
		text := r.commentText(key, e, d, oc, after)
		if err := r.update(key, func(e *listener.Entry) { e.Writes.Comment = listener.Write{State: listener.WriteIntent} }); err != nil {
			return err
		}
		id, err := r.jira.Comment(r.bg, key, text)
		switch {
		case err == nil:
			if err := r.update(key, func(e *listener.Entry) {
				e.Writes.Comment = listener.Write{State: listener.WriteDone, ID: id}
				r.own(e, id)
			}); err != nil {
				return err
			}
		case jira.MayExist(err):
			r.isAuth(err)
			r.logf("%s: the comment may have been posted and is not repeated: %s", key, firstLineOf(err.Error()))
		default:
			r.isAuth(err)
			r.logf("%s: cannot comment: %s", key, firstLineOf(err.Error()))
			if err := r.update(key, func(e *listener.Entry) { e.Writes.Comment = listener.Write{} }); err != nil {
				return err
			}
		}
		e = r.entryOf(key)
	}

	to := ""
	if canMove && !r.jiraAuth.Load() {
		to = r.moveTicket(key, target)
	}
	// A ticket done with its merge request open goes on reviewing (listener.review).
	end := listener.PhaseFinished
	if e.Review != nil && e.Outcome == listener.ResultDone {
		end = listener.PhaseReviewing
	}
	if e.Phase != end {
		if err := r.update(key, func(e *listener.Entry) { e.Phase = end }); err != nil {
			return err
		}
		if end == listener.PhaseReviewing {
			r.mu.Lock()
			r.countLocked(e.Outcome)
			r.mu.Unlock()
		}
	}
	switch {
	case to != "" && oc != nil && oc.run != nil && oc.run.MR != nil && oc.run.MR.State == domain.MRCreated:
		r.logf("%s → %s (!%d)", key, to, oc.run.MR.IID)
	case to != "":
		r.logf("%s → %s", key, to)
	default:
		r.logf("%s finished: %s", key, e.Outcome)
	}
	return nil
}

// moveTicket makes the transition named target and returns the status it names, or "" when the
// ticket was not moved.
func (r *listenRunner) moveTicket(key, target string) string {
	transitions, err := r.jira.Transitions(r.bg, key)
	if err != nil {
		r.isAuth(err)
		r.logf("%s: cannot read its transitions, so it is not moved: %s", key, firstLineOf(err.Error()))
		return ""
	}
	chosen, ok := findTransition(transitions, target)
	if !ok {
		names := make([]string, len(transitions))
		for i, t := range transitions {
			names[i] = t.Name
		}
		r.logf("%s has no transition %q (available: %s)", key, target, strings.Join(names, ", "))
		return ""
	}
	if err := r.update(key, func(e *listener.Entry) { e.Writes.Transition = listener.Write{State: listener.WriteIntent} }); err != nil {
		r.logf("%v", err)
		return ""
	}
	if err := r.jira.Transition(r.bg, key, chosen.ID); err != nil {
		r.isAuth(err)
		if jira.MayExist(err) {
			r.logf("%s may have been moved by %q and is not moved again: %s", key, chosen.Name, firstLineOf(err.Error()))
		} else {
			r.logf("%s cannot be moved by %q: %s", key, chosen.Name, firstLineOf(err.Error()))
			_ = r.update(key, func(e *listener.Entry) { e.Writes.Transition = listener.Write{} })
		}
		return ""
	}
	_ = r.update(key, func(e *listener.Entry) { e.Writes.Transition = listener.Write{State: listener.WriteDone} })
	if chosen.To != "" {
		return chosen.To
	}
	return chosen.Name
}

// transitionName is the configured transition for a result, "" for none.
func (r *listenRunner) transitionName(res listener.Result) string {
	t := r.lc.Transitions
	switch res {
	case listener.ResultDone:
		return t.Done
	case listener.ResultBlocked:
		return t.Blocked
	case listener.ResultFailed, listener.ResultSpent:
		return t.Failed
	case listener.ResultRetry:
		return t.Retry
	}
	return ""
}

// commentText is the comment of an outcome as it is posted, with the lines of after at its end: an
// answer's has a form and a bound of its own (listener.Answer), every other one is composed.
func (r *listenRunner) commentText(key string, e listener.Entry, d listener.Decision, oc *outcome, after []string) string {
	if d.Comment == listener.CommentAnswer && oc != nil {
		return listener.Answer(jira.Escape, oc.line.RunID, workflowStages(oc.run), oc.answer, !r.lc.Unsigned, after...)
	}
	body, runID := r.commentBody(key, e, d, oc)
	return r.compose(append(body, after...), runID)
}

// commentBody is the body of the comment for an outcome, and the run id its last line names.
func (r *listenRunner) commentBody(key string, e listener.Entry, d listener.Decision, oc *outcome) ([]string, string) {
	if oc == nil {
		// Before any run: the reason the entry recorded, or the spent notice.
		if e.Outcome == listener.ResultSpent {
			return listener.Spent(jira.Escape, key, e.Attempts), ""
		}
		// An Epic's plan says what it created, from its plan.json (SPEC §9).
		if body, ok := r.planBody(e); ok {
			return body, ""
		}
		return listener.Blocked(jira.Escape, e.Reason), ""
	}
	run := oc.run
	runID := oc.line.RunID
	if oc.body != nil {
		return oc.body, runID
	}
	switch d.Comment {
	case listener.CommentMergeRequest:
		return r.mergeRequestBody(e.Service, run), runID
	case listener.CommentNeedsInput:
		return listener.NeedsInput(jira.Escape, r.openPoints(run), r.assumedPoints(run), r.queueStatus()), runID
	case listener.CommentFailure:
		return r.failureBody(run, oc.line), runID
	}
	msg := oc.line.Error
	if msg == "" && run != nil {
		msg = run.FailureReason
	}
	return listener.Error(jira.Escape, r.scrubText(msg)), runID
}

// queueStatus is the status a ticket is moved back to after the questions are answered.
func (r *listenRunner) queueStatus() string {
	if len(r.lc.Query.Statuses) > 0 {
		return r.lc.Query.Statuses[0]
	}
	return r.lc.Transitions.Retry
}

// scrubText is model-written text, or the withheld notice when it looks like a secret.
func (r *listenRunner) scrubText(s string) string {
	if findings, _ := secretscan.Scan("comment", []byte(s)); len(findings) > 0 {
		return listener.Withheld
	}
	return s
}

// openPoints are the questions of the points no round answered.
func (r *listenRunner) openPoints(run *domain.Run) []string {
	if run == nil {
		return nil
	}
	var points []string
	for _, p := range run.Task.Clarification.Open() {
		points = append(points, r.scrubText(p.Question))
	}
	return points
}

// assumedPoints are the points a round settled by an assumption: a person should confirm or correct them.
func (r *listenRunner) assumedPoints(run *domain.Run) []listener.Assumption {
	if run == nil {
		return nil
	}
	var assumed []listener.Assumption
	for _, p := range run.Task.Clarification.Assumed() {
		assumed = append(assumed, listener.Assumption{Question: r.scrubText(p.Question), Answer: r.scrubText(p.Answer)})
	}
	return assumed
}

// mergeRequestBody is the comment of a delivered run: the merge request, its title, and what the
// run found.
func (r *listenRunner) mergeRequestBody(service string, run *domain.Run) []string {
	if run == nil || run.MR == nil {
		return []string{"The run opened a merge request."}
	}
	title := ""
	if run.Commit != "" && service != "" {
		repo := &repository.Repository{Dir: filepath.Join(r.servicesDir, service), Executor: r.osExec}
		if subject, err := repo.CommitSubject(r.bg, run.Commit); err == nil {
			title = r.scrubText(subject)
		}
	}
	if title == "" && run.Worktree != nil {
		title = run.Worktree.Branch
	}
	found := domain.ComputeOutcome(*run, nil)
	c := jira.MergeRequestComment{IID: run.MR.IID, URL: run.MR.URL, Title: title, Review: string(found.ReviewVerdict)}
	if p := found.TestsPassedFinal; p != nil {
		c.Tests = map[bool]string{true: "passed", false: "failed"}[*p]
	}
	if found.Usage.Calls > 0 {
		c.Cost = fmt.Sprintf("$%.2f", found.Usage.CostUSD)
		if found.Usage.PartialCalls > 0 {
			c.Cost += " or more"
		}
	}
	return strings.Split(c.Wiki(), "\n")
}

// failureBody is the comment of a run that did not deliver (SPEC §8): why, and the last test or
// check that failed, or the review's verdict and its issues, or why there is no merge request.
func (r *listenRunner) failureBody(run *domain.Run, line runResult) []string {
	reason := line.FailureReason
	if reason == "" && run != nil {
		reason = run.FailureReason
	}
	var last string
	var review []string
	if run != nil {
		if mr := run.MR; mr != nil && reason == "" {
			reason = firstNonEmpty(mr.Error, mr.Skipped)
		}
		last = lastFailure(run)
		review = r.reviewLines(run)
	}
	if reason == "" {
		reason = firstNonEmpty(line.Error, "the run ended without a merge request")
	}
	body := listener.Failure(jira.Escape, r.scrubText(reason), r.scrubText(last))
	return append(body, review...)
}

// lastFailure names the last test or check that failed, "" when none did.
func lastFailure(run *domain.Run) string {
	for i := len(run.Executions) - 1; i >= 0; i-- {
		ex := run.Executions[i]
		if ex.Action != domain.ActionTest || ex.TestResult == nil {
			continue
		}
		t := ex.TestResult
		switch {
		case t.Success:
			return ""
		case t.FailedCheck != "":
			return fmt.Sprintf("check %s failed (exit %d)", t.FailedCheck, t.ExitCode)
		case len(t.FailedTests) > 0:
			names := t.FailedTests
			if len(names) > 5 {
				names = names[:5]
			}
			return fmt.Sprintf("%s failed (exit %d): %s", t.Command, t.ExitCode, strings.Join(names, ", "))
		}
		return fmt.Sprintf("%s failed (exit %d)", t.Command, t.ExitCode)
	}
	if p := run.PreRunTest; p != nil && !p.Success {
		return fmt.Sprintf("the test command %s was already failing before the run (exit %d)", p.Command, p.ExitCode)
	}
	return ""
}

// reviewLines is the verdict of the last review and its issues, when it failed.
func (r *listenRunner) reviewLines(run *domain.Run) []string {
	for i := len(run.Executions) - 1; i >= 0; i-- {
		ex := run.Executions[i]
		if ex.Action != domain.ActionReview || ex.ReviewResult == nil {
			continue
		}
		if ex.ReviewResult.Decide() != domain.ReviewFail {
			return nil
		}
		var issues []string
		for _, is := range ex.ReviewResult.Issues {
			if len(issues) == 5 {
				break
			}
			issues = append(issues, r.scrubText(fmt.Sprintf("%s %s: %s", is.Severity, is.File, is.Description)))
		}
		return listener.Review(jira.Escape, string(domain.ReviewFail), issues)
	}
	return nil
}
