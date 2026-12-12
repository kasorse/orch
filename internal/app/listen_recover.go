package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
)

// recover finishes what a previous listener left half done (SPEC §9). An entry that was running goes
// on in a slot of its own, at most max_parallel at once and one per service (specs/listener-story/SPEC.md
// §3): the others wait for a slot here, before the first poll. The rest (a claim to settle, an outcome
// to write) are quick and are done here, one after the other. The Slack tasks come after the tickets
// (recoverSlack, specs/slack-listener/SPEC.md §8): a running one goes on in a slot the same way, a
// queued one stays queued for slackPass.
func (r *listenRunner) recover() error {
	if err := r.recoverTickets(); err != nil {
		return err
	}
	if !r.halted() {
		r.recoverSlack()
	}
	return nil
}

// recoverTickets is recover's walk of the tickets.
func (r *listenRunner) recoverTickets() error {
	keys := r.unfinished()
	// An Epic's plan needs every slot: the ones cut off are started again first, while nothing runs.
	slices.SortStableFunc(keys, func(a, b string) int {
		return boolRank(r.entryOf(a).Kind != listener.KindPlan) - boolRank(r.entryOf(b).Kind != listener.KindPlan)
	})
	for _, key := range keys {
		if r.halted() {
			return nil
		}
		e := r.entryOf(key)
		r.logf("%s was %s when the listener stopped", key, e.Phase)
		if e.Phase != listener.PhaseRunning {
			if err := r.recoverEntry(key); err != nil {
				return err
			}
			continue
		}
		if !r.waitForSlot(e.Service) {
			return nil
		}
		r.startRun(key, e.Service, func() error { return r.recoverEntry(key) })
	}
	return nil
}

// boolRank is 1 for true and 0 for false.
func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

// recoverEntry carries one unfinished entry to its end. A claiming one is settled by the ticket's
// status: in the start status the claim happened and the entry is claimed; else the claim did not
// happen and the cycle is closed as none rather than dropped as SPEC §9 has it, so that the
// ticket's attempts are kept (a none cycle is picked again like an unknown ticket). A status that
// cannot be read leaves it claiming, for the next poll or start.
func (r *listenRunner) recoverEntry(key string) error {
	e := r.entryOf(key)
	if e.Phase == listener.PhaseClaiming {
		status, err := r.jira.Status(r.ctx, key)
		if err != nil {
			r.isAuth(err)
			r.logf("%s: cannot read its status: %s", key, firstLineOf(err.Error()))
			return nil
		}
		if !strings.EqualFold(status, e.Status) {
			r.logf("%s was not claimed: it is in %s", key, status)
			return r.update(key, func(e *listener.Entry) { e.Phase, e.Outcome = listener.PhaseFinished, listener.ResultNone })
		}
		if err := r.update(key, func(e *listener.Entry) { e.Phase = listener.PhaseClaimed }); err != nil {
			return err
		}
		r.logf("%s claimed", key)
		e = r.entryOf(key)
	}
	switch e.Phase {
	case listener.PhaseClaimed:
		return r.recoverClaimed(key, e)
	case listener.PhaseRunning:
		return r.recoverRunning(key, e)
	case listener.PhaseChecking:
		return r.recoverChecking(key)
	}
	return nil
}

// recoverClaimed: a ticket claimed with no run goes back to the queue, no attempt counted; an
// outcome decided before any run is written.
func (r *listenRunner) recoverClaimed(key string, e listener.Entry) error {
	switch e.Outcome {
	case "":
		if e.Kind == listener.KindPlan && r.noRuns() && !r.halted() {
			// A plan cut off has nothing to resume: it is made again from the start (A10).
			r.logf("%s: its plan is made again from the start", key)
			r.startPlan(key, func() error { return r.plan(key) })
			return nil
		}
		return r.endInfra(key, errors.New("the listener stopped before its run started"))
	case listener.ResultRetry:
		return r.write(key, listener.Infrastructure(), nil)
	}
	return r.write(key, listener.Before(e.Outcome == listener.ResultBlocked), nil)
}

// recoverRunning resumes the interrupted run, or writes the outcome of one that finished.
func (r *listenRunner) recoverRunning(key string, e listener.Entry) error {
	if a := e.Acceptance; a != nil && a.Phase == listener.AcceptanceWriting && e.Pipeline == nil && e.Review == nil {
		return r.recoverWriting(key, e)
	}
	dir := filepath.Join(r.servicesDir, e.Service)
	store := persistence.NewStore(filepath.Join(dir, runsBaseDir))
	run := r.findRun(store, dir, key, e)
	if run == nil && e.Pipeline != nil {
		// A fix run that never began: the pipeline is still red, and the next pass starts it again.
		e.Pipeline.Judged = 0
		if a := e.Acceptance; a != nil && a.Fixing {
			// An acceptance fix counted when it was due: the check runs again and counts it anew.
			next := *a
			next.Fixes = max(0, next.Fixes-1)
			e.Acceptance = &next
		}
		return r.startWatch(key, e, e.Pipeline.Project, e.Pipeline.IID)
	}
	if run == nil && reviewed(e) {
		// A review run that never began: the threads are read again.
		return r.giveRoundBack(key, e)
	}
	if run == nil {
		return r.endInfra(key, errors.New("the run it started cannot be found"))
	}
	if err := r.update(key, func(e *listener.Entry) {
		e.RunID, e.RunDir = run.ID, listener.RunDir(e.Service, run.ID)
	}); err != nil {
		return err
	}
	mrCreated := run.MR != nil && run.MR.State == domain.MRCreated
	answer := ""
	if !mrCreated {
		answer = r.runAnswer(key, dir, run)
	}
	code, kind := listener.ExitFromRun(run.Status, run.FailureReason, mrCreated || answer != "")
	line := runResult{RunID: run.ID, Status: string(run.Status), ExitCode: code, FailureReason: run.FailureReason, FailureKind: kind}

	if e.Outcome != "" && !reviewed(e) {
		// The outcome was decided before the listener stopped: only the writes not yet made. A
		// credential that stopped it then does not stop this listener again.
		d := listener.Decide(listener.RunOutcome{ExitCode: code, FailureKind: kind, FailureReason: run.FailureReason, MRCreated: mrCreated, Answered: answer != ""})
		if e.Outcome == listener.ResultRetry {
			d = listener.Infrastructure()
		}
		return r.write(key, d, &outcome{run: run, line: line, answer: answer})
	}
	// A run that did not end, or that the listener's stop cut off (a call it interrupted left a
	// cut step as a failure), goes on; one that reached a verdict of its own is written.
	resumable := run.Status == domain.RunPending || run.Status == domain.RunRunning || code == listener.ExitCancelled ||
		(e.Interrupted && run.Status != domain.RunCompleted && run.FailureReason != domain.FailureTaskNeedsInput)
	if !resumable {
		return r.afterRun(key, dir, line)
	}
	configPath, err := r.configFor(dir)
	if err != nil {
		return r.endBefore(key, listener.ResultFailed, err.Error())
	}
	r.logf("%s: resuming run %s", key, run.ID)
	return r.resume(key, dir, configPath, run.ID)
}

// recoverWriting carries a ticket the listener's stop found in its acceptance write step
// (specs/acceptance/SPEC.md §5): the write run, in the tests' service, is resumed as any run, or its
// end taken as it was; an outcome decided before the stop is written (recoverWrite). A write step
// that ends well goes on to the service's run, with the ticket's task as it was recorded.
func (r *listenRunner) recoverWriting(key string, e listener.Entry) error {
	if ended, err := r.recoverWrite(key, e); ended || err != nil || r.stopping() {
		return err
	}
	// The tests are written: the service's run, with the ticket's task as it was recorded.
	attempt := e.Attempts + 1
	task, err := readListenerTask(filepath.Join(r.tasksDir, fmt.Sprintf("%s.%d.json", key, attempt)))
	if err != nil {
		return r.endInfra(key, fmt.Errorf("its task cannot be read again: %w", err))
	}
	dir := filepath.Join(r.servicesDir, e.Service)
	serviceConfig, err := r.configFor(dir)
	if err != nil {
		return r.endBefore(key, listener.ResultFailed, err.Error())
	}
	if task, err = r.serviceTask(key, serviceConfig, task); err != nil || r.entryOf(key).Phase == listener.PhaseFinished {
		return err
	}
	return r.runService(key, e.Service, dir, serviceConfig, task, attempt, e.TicketHash)
}

// recoverWrite is recoverWriting's write step: ended as afterWrite has it. It holds the tests' slot
// beside the service's while it lasts, as the write step does, and gives it back before the
// service's run.
func (r *listenRunner) recoverWrite(key string, e listener.Entry) (ended bool, err error) {
	a := *e.Acceptance
	if !r.holdTests(key, a.Service) {
		return true, r.endInfra(key, fmt.Errorf("a run is in progress in its tests' service %s", a.Service))
	}
	defer r.releaseTests(key)
	testsDir := filepath.Join(r.servicesDir, a.Service)
	// The write run is the ticket's own run in the tests' service, or the update of its tests' merge
	// request (Q4): findRun knows both.
	find := listener.Entry{StartedAt: e.StartedAt}
	if a.MRIID > 0 {
		find.Pipeline = &listener.Watch{Project: a.Project, IID: a.MRIID}
	}
	run := r.findRun(persistence.NewStore(filepath.Join(testsDir, runsBaseDir)), testsDir, key, find)
	if run == nil {
		return true, r.endInfra(key, errors.New("the acceptance write run it started cannot be found"))
	}
	_, mrDone := testsAt(run)
	code, kind := listener.ExitFromRun(run.Status, run.FailureReason, mrDone)
	line := runResult{RunID: run.ID, Status: string(run.Status), ExitCode: code, FailureReason: run.FailureReason, FailureKind: kind}
	if e.Outcome != "" {
		// Decided before the listener stopped: only the writes not yet made.
		d := listener.Decide(listener.RunOutcome{ExitCode: code, FailureKind: kind, FailureReason: run.FailureReason, MRCreated: mrDone})
		oc := &outcome{run: run, line: line}
		switch {
		case e.Outcome == listener.ResultRetry:
			d = listener.Infrastructure()
		case mrDone:
			// Ended after it reached the tests' merge request (endWrite): Go's reason is the comment.
			d = listener.Decision{Comment: listener.CommentFailure, Transition: e.Outcome, Counted: true}
			oc.body = listener.Failure(jira.Escape, e.Reason, "")
		}
		return true, r.write(key, d, oc)
	}
	configPath, err := r.configFor(testsDir)
	if err != nil {
		return true, r.endBefore(key, listener.ResultFailed, err.Error())
	}
	acc, problem := r.serviceAcceptance(e.Service)
	switch {
	case problem != "":
		return true, r.endBefore(key, listener.ResultFailed, problem)
	case acc == nil:
		return true, r.endInfra(key, errors.New("its service has no acceptance section any more; it goes on without one"))
	}
	resumable := run.Status == domain.RunPending || run.Status == domain.RunRunning || code == listener.ExitCancelled ||
		(e.Interrupted && run.Status != domain.RunCompleted && run.FailureReason != domain.FailureTaskNeedsInput)
	if resumable {
		r.logf("%s: resuming its acceptance write run %s", key, run.ID)
		out, logPath, closeLog := r.runLog(key, e.Attempts+1)
		defer closeLog()
		if logPath != "" {
			r.logf("%s: its output goes to %s", key, logPath)
		}
		line = r.runCall(key, false, func(ctx context.Context) error {
			return r.resumeListenerRun(ctx, testsDir, configPath, run.ID, out)
		})
	}
	return r.afterWrite(key, testsDir, configPath, *acc, line)
}

// resume continues the run id of the ticket key in the service directory dir. The ticket's own run
// keeps its progress comment; a fix or review run cut off and resumed here does not.
func (r *listenRunner) resume(key, dir, configPath, id string) error {
	e := r.entryOf(key)
	out, logPath, closeLog := r.runLog(key, e.Attempts+1)
	defer closeLog()
	if logPath != "" {
		r.logf("%s: its output goes to %s", key, logPath)
	}
	own := e.Pipeline == nil && !reviewed(e)
	return r.execute(key, dir, own, func(ctx context.Context) error {
		return r.resumeListenerRun(ctx, dir, configPath, id, out)
	})
}

// ticketHash is the sha256 of the ticket's text without its discussion and labels: a person's edit
// of the summary, the description or the fields changes it, a comment or a label does not (the
// listener's own comment after every run would). "" when the text cannot be rendered; the new run then reports why.
func (r *listenRunner) ticketHash(t domain.Ticket) string {
	t.Labels = nil // rendered, but the restart and queue labels come and go without an edit
	text, err := jira.Render(t, "", r.cfg.Jira.MaxBytes)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// previousRun is the run of an earlier cycle of the ticket that this cycle continues instead of
// starting a new one: a ticket moved back to the queue after its run stopped or failed resumes it
// (its worktree and steps, under the current configuration). A run that needs input is not one: the
// new cycle's task carries the answers from the discussion. Nor is one that opened its merge request,
// nor one of a ticket that has the restart label or was edited since (hash differs from the one the
// run started with; an entry without one, from before the hash was kept, counts as unchanged).
func (r *listenRunner) previousRun(key, dir, service string, prev listener.Entry, hash string, restart bool) *domain.Run {
	if prev.Service != service || !listener.ValidRunID(prev.RunID) {
		return nil
	}
	run, err := persistence.NewStore(filepath.Join(dir, runsBaseDir)).LoadRun(prev.RunID)
	if err != nil {
		r.logf("%s: cannot read its earlier run %s, a new run starts: %s", key, prev.RunID, firstLineOf(err.Error()))
		return nil
	}
	if src := run.Task.Source; src == nil || !src.Listener || src.Key != key {
		return nil
	}
	if run.Status != domain.RunStopped && run.Status != domain.RunFailed {
		return nil
	}
	if run.FailureReason == domain.FailureTaskNeedsInput || (run.MR != nil && run.MR.State == domain.MRCreated) {
		return nil
	}
	if restart {
		r.logf("%s has the label %s: a new run starts instead of resuming %s", key, r.lc.Labels.Restart, prev.RunID)
		return nil
	}
	if prev.TicketHash != "" && prev.TicketHash != hash {
		r.logf("%s changed since its run %s: a new run starts", key, prev.RunID)
		return nil
	}
	return run
}

// findRun is the run the ticket's earlier call created: the recorded one, else the newest run of
// this ticket in the service that began after the call was about to start.
func (r *listenRunner) findRun(store *persistence.Store, dir, key string, e listener.Entry) *domain.Run {
	if e.RunID != "" {
		run, err := store.LoadRun(e.RunID)
		if err != nil {
			r.logf("%s: cannot read run %s: %s", key, e.RunID, firstLineOf(err.Error()))
			return nil
		}
		return run
	}
	found, _, _ := persistence.LoadRunDirs(filepath.Join(dir, runsBaseDir))
	var best *domain.Run
	for i := range found {
		run := found[i].Run
		src := run.Task.Source
		// The ticket's own run, or the fix or review run of the merge request it watches.
		project, iid := "", 0
		switch {
		case e.Pipeline != nil:
			project, iid = e.Pipeline.Project, e.Pipeline.IID
		case e.Review != nil:
			project, iid = e.Review.Project, e.Review.IID
		}
		fix := src != nil && src.Revise != nil && src.Revise.MR != nil && iid != 0 &&
			src.Revise.Project == project && src.Revise.MR.IID == iid
		if src == nil || !(fix || src.Listener && src.Key == key) || run.CreatedAt.Before(e.StartedAt.Add(-time.Second)) {
			continue
		}
		if best == nil || run.CreatedAt.After(best.CreatedAt) {
			best = &found[i].Run
		}
	}
	return best
}
