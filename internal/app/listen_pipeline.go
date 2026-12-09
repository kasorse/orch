package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/gitlab"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
)

// The merge request's pipeline (specs/pipeline-loop/SPEC.md, MVP.md §51.15): with listener.pipeline
// a ticket whose run opened a merge request is not done yet. It watches, holding no slot, and the
// loop reads the pipeline at every poll; Go's table (listener.PipelineVerdict) ends it done or failed.

// pipelineGitLab is what the watch reads; *gitlab.Client is it, and it only sends GET.
type pipelineGitLab interface {
	MergeRequest(ctx context.Context, project string, iid int) (domain.MergeRequest, error)
	FailedJobs(ctx context.Context, project string, pipelineID int) ([]domain.PipelineJob, error)
	JobTrace(ctx context.Context, project string, jobID int) (string, error)
	// The review loop's reads (listen_review.go).
	Discussions(ctx context.Context, project string, iid int) ([]domain.Discussion, error)
	AccessLevel(ctx context.Context, project string, userID int) (int, error)
	// The tickets reviewed before a restart that lost the state (adoptReviews).
	OpenMergeRequests(ctx context.Context, project string, authorID int, search string) ([]domain.MergeRequest, error)
}

// watchedPerSlot bounds the merge requests one poll reads, per slot: the oldest waits first.
const watchedPerSlot = 4

// startWatch takes a ticket whose run opened the merge request project!iid from running to watching
// and says so in the ticket, once. The run counts as an attempt, as it would have when done.
func (r *listenRunner) startWatch(key string, e listener.Entry, project string, iid int) error {
	e.Interrupted = false
	if e.Pipeline == nil {
		// The first run; a fix run comes back with its watch. A review run's push is watched too,
		// and is no attempt.
		if !reviewed(e) {
			e.Attempts++
			e.Retries = 0
		}
		e.Pipeline = &listener.Watch{Project: project, IID: iid}
	}
	e.Pipeline.Since = r.now().UTC()
	e.Phase = listener.PhaseWatching
	if err := r.setEntry(key, e); err != nil {
		return err
	}
	r.logf("%s: !%d is open; waiting for its pipeline", key, iid)
	if e.Writes.Watching.State != "" || r.jiraAuth.Load() || reviewed(e) {
		return nil
	}
	text := r.compose(listener.PipelineWaiting(r.mrLink(*e.Pipeline)), e.RunID)
	if err := r.update(key, func(e *listener.Entry) { e.Writes.Watching = listener.Write{State: listener.WriteIntent} }); err != nil {
		return err
	}
	id, err := r.jira.Comment(r.bg, key, text)
	switch {
	case err == nil:
		return r.update(key, func(e *listener.Entry) {
			e.Writes.Watching = listener.Write{State: listener.WriteDone, ID: id}
			r.own(e, id)
		})
	case jira.MayExist(err):
		r.isAuth(err)
		r.logf("%s: the comment may have been posted and is not repeated: %s", key, firstLineOf(err.Error()))
		return nil
	}
	r.isAuth(err)
	r.logf("%s: cannot comment: %s", key, firstLineOf(err.Error()))
	return r.update(key, func(e *listener.Entry) { e.Writes.Watching = listener.Write{} })
}

// continueWatch takes a ticket that came back to the queue with its merge request still open to
// watching again instead of a new run (specs/pipeline-loop PL06): the pipeline is judged afresh, so
// a red one gets the next fix run under the current configuration, within max_fixes. Not an attempt.
// It reports false when the cycle is a new run: no watch before, the restart label, listener.pipeline
// gone, or a merge request that is no longer open.
func (r *listenRunner) continueWatch(h domain.TicketHead, prev listener.Entry, service string) (bool, error) {
	key := h.Key
	if prev.Pipeline == nil || prev.Review != nil || prev.Service != service || r.lc.Pipeline == nil || r.pipelines == nil ||
		slices.Contains(h.Labels, r.lc.Labels.Restart) {
		return false, nil
	}
	// A ticket that was done is asked for again: that is a new run. Retry is this function's own
	// wait after GitLab could not be read.
	if o := prev.Outcome; o != listener.ResultFailed && o != listener.ResultBlocked && o != listener.ResultRetry {
		return false, nil
	}
	w := *prev.Pipeline
	w.Judged, w.Since = 0, r.now().UTC()
	carry := func(e *listener.Entry) {
		e.Pipeline, e.RunID, e.RunDir, e.TicketHash = &w, prev.RunID, prev.RunDir, prev.TicketHash
		e.Writes.Watching = prev.Writes.Watching
	}
	mr, err := r.pipelines.MergeRequest(r.ctx, w.Project, w.IID)
	if err != nil {
		// The watch is kept, so the next pick asks again.
		r.gitlabProblem(key, err)
		if err := r.update(key, carry); err != nil {
			return true, err
		}
		return true, r.endInfra(key, err)
	}
	if mr.State != domain.MRStateOpened {
		return false, nil
	}
	r.logf("%s is back in the queue with !%d open: its pipeline is looked at again", key, w.IID)
	return true, r.update(key, func(e *listener.Entry) {
		carry(e)
		e.Phase = listener.PhaseWatching
	})
}

// mrLink is the watched merge request as a wiki link; the URL is built here, never stored.
func (r *listenRunner) mrLink(w listener.Watch) string {
	return listener.MRLink(w.IID, gitlab.MergeRequestURL(r.gitlabBase, w.Project, w.IID))
}

// watching are the tickets that wait for a pipeline, the longest wait first.
func (r *listenRunner) watching() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var keys []string
	for key, e := range r.state.Tickets {
		if e.Phase == listener.PhaseWatching && e.Pipeline != nil {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := r.state.Tickets[keys[i]].Pipeline.Since, r.state.Tickets[keys[j]].Pipeline.Since
		if !a.Equal(b) {
			return a.Before(b)
		}
		return keys[i] < keys[j]
	})
	return keys
}

// watchPass reads the pipeline of every watching ticket, before the poll's search. Only an error
// that the state could not be saved comes back; GitLab's are log lines and the next poll asks again.
// shortcut: the pass runs when the loop polls, so not while every slot is taken; give it its own
// timer if merge requests wait too long behind long runs.
func (r *listenRunner) watchPass() error {
	for i, key := range r.watching() {
		if r.halted() || i == watchedPerSlot*r.maxRuns() {
			return nil
		}
		if err := r.watchOne(key); err != nil {
			return listenFatal{err}
		}
	}
	return nil
}

func (r *listenRunner) watchOne(key string) error {
	e := r.entryOf(key)
	w := *e.Pipeline
	if r.lc.Pipeline == nil || r.pipelines == nil {
		// listener.pipeline was removed: the ticket ends as it would have without it.
		return r.endWatch(key, listener.ResultDone, "", nil)
	}
	mr, err := r.pipelines.MergeRequest(r.ctx, w.Project, w.IID)
	if err != nil {
		r.gitlabProblem(key, err)
		return nil
	}
	if mr.State != domain.MRStateOpened {
		// A person took over.
		return r.endWatch(key, listener.ResultDone, "the merge request is "+mr.State, nil)
	}
	state, note := listener.PipelineVerdict(mr.Pipeline, w.Judged, r.now().Sub(w.Since), r.lc.Pipeline.Timeout)
	switch state {
	case listener.PipelineWait:
		if e.Outcome != "" && !reviewed(e) {
			// Decided before the listener stopped: what is left of it is written.
			return r.endWatch(key, e.Outcome, e.Reason, nil)
		}
		return nil
	case listener.PipelineGreen:
		if a := e.Acceptance; a != nil && a.Phase == listener.AcceptanceChecking && !reviewed(e) {
			if e.Outcome != "" {
				// A check decided before the listener stopped, and its writes begun: what is left.
				return r.endWatch(key, e.Outcome, e.Reason, nil)
			}
			// The change is deployed: its acceptance tests are checked against it (specs/acceptance §2.3).
			return r.startCheck(key, mr, note)
		}
		return r.endWatch(key, listener.ResultDone, note, nil)
	case listener.PipelineReport:
		return r.endWatch(key, listener.ResultFailed, note, nil)
	}
	jobs, err := r.pipelines.FailedJobs(r.ctx, w.Project, mr.Pipeline.ID)
	if err != nil {
		r.gitlabProblem(key, err)
		return nil
	}
	fixable := listener.Fixable(jobs)
	switch {
	case len(fixable) == 0:
		return r.endWatch(key, listener.ResultFailed, "No job failed on its own script, so no fix was tried.", jobs)
	case w.Fixes >= r.lc.Pipeline.MaxFixes:
		return r.endWatch(key, listener.ResultFailed, "", jobs)
	}
	return r.startFix(key, mr.Pipeline.ID, fixable)
}

// fixEvidenceJobs is how many failed jobs' logs one fix run is given.
const fixEvidenceJobs = 3

// startFix starts a fix run for the failed pipeline (SPEC §5): an update run of revise on the
// merge request, with the failed jobs named by Go and the ends of their logs as evidence. It takes
// a slot and the service like any run; without one free the ticket waits for a later pass. Only
// the loop's goroutine starts runs, so the slot it saw free is still free.
func (r *listenRunner) startFix(key string, pipelineID int, jobs []domain.PipelineJob) error {
	e := r.entryOf(key)
	w := *e.Pipeline
	if !r.slotFree() || !r.canStart(e.Service) {
		return nil
	}
	dir := filepath.Join(r.servicesDir, e.Service)
	configPath, err := r.configFor(dir)
	if err != nil {
		return r.endWatch(key, listener.ResultFailed, firstLineOf(err.Error()), jobs)
	}
	req := reviseRequest{
		Target:      gitlab.MergeRequestURL(r.gitlabBase, w.Project, w.IID),
		Requirement: listener.FixRequirement(jobs),
		gitlab:      r.cfg.GitLab, client: r.reviseClient,
	}
	for _, j := range jobs[:min(len(jobs), fixEvidenceJobs)] {
		trace, err := r.pipelines.JobTrace(r.ctx, w.Project, j.ID)
		if err != nil {
			r.gitlabProblem(key, err)
			return nil
		}
		req.Evidence = append(req.Evidence, reviseEvidence{Title: "The end of the log of the failed job " + j.Name, Text: trace})
	}
	fix := w.Fixes + 1
	if err := r.update(key, func(e *listener.Entry) {
		e.Phase, e.StartedAt, e.Interrupted = listener.PhaseRunning, r.now().UTC(), false
		// The run is found again by the merge request it revises (findRun), not by an id.
		e.RunID, e.RunDir = "", ""
		e.Pipeline.Fixes, e.Pipeline.Judged = fix, pipelineID
	}); err != nil {
		return err
	}
	r.logf("%s: the pipeline of !%d is red; fix run %d of %d in %s", key, w.IID, fix, r.lc.Pipeline.MaxFixes, e.Service)
	r.startRun(key, e.Service, func() error {
		out, logPath, closeLog := r.runLog(key, e.Attempts+fix)
		defer closeLog()
		if logPath != "" {
			r.logf("%s: its output goes to %s", key, logPath)
		}
		return r.execute(key, dir, false, func(ctx context.Context) error {
			return runTask(ctx, dir, configPath, "", "", "", nil, &req, nil, false, "", domain.ModeAuto,
				r.claudeAuth, r.codexAuth, false, strings.NewReader(""), plainWriter{out}, out)
		})
	})
	return nil
}

// afterFix is afterRun for a fix run: a push that updated the merge request takes the ticket back
// to watching, for the pipeline of the new commit; a provider outage too, to try the fix again
// while fixes are left; a run the guard stopped on a protected path ends the ticket blocked, the fix
// not counted (PL06); anything else ends the ticket failed. A fix run is not one of the ticket's
// attempts: listener.pipeline.max_fixes is its limit.
func (r *listenRunner) afterFix(key string, e listener.Entry, run *domain.Run, line runResult) error {
	e.Interrupted = false
	w := e.Pipeline
	switch {
	case run != nil && run.Status == domain.RunCompleted && run.MR != nil && run.MR.State == domain.MRUpdated:
		r.logf("%s: the fix was pushed to !%d", key, w.IID)
		return r.startWatch(key, e, w.Project, w.IID)
	case line.FailureKind == listener.FailureKindAuth:
		e.Interrupted = true
		if err := r.setEntry(key, e); err != nil {
			return err
		}
		r.setStop(&apperr.ConfigError{Msg: fmt.Sprintf("the fix run of %s failed on a credential: %s", key, firstLineOf(firstNonEmpty(line.Error, line.FailureReason)))})
		return nil
	case line.ExitCode == listener.ExitCancelled:
		e.Interrupted = true
		return r.setEntry(key, e)
	case line.ExitCode == listener.ExitProvider:
		r.logf("%s: the fix run failed on its provider; the pipeline is looked at again", key)
		w.Judged = 0
		return r.startWatch(key, e, w.Project, w.IID)
	}
	if err := r.setEntry(key, e); err != nil {
		return err
	}
	reason := line.FailureReason
	if reason == "" && run != nil {
		reason = run.FailureReason
	}
	if paths := listener.ProtectedPaths(reason); len(paths) > 0 {
		// Stopped by the guard: the operator's to settle, so blocked, and not one of the fixes.
		if err := r.update(key, func(e *listener.Entry) { e.Pipeline.Fixes-- }); err != nil {
			return err
		}
		return r.endWatch(key, listener.ResultBlocked, oneLineText(listener.FixBlocked(paths), 600), nil)
	}
	reason = firstLineOf(firstNonEmpty(reason, line.Error, "it ended without a push"))
	if len(reason) > 300 {
		reason = strings.ToValidUTF8(reason[:300], "")
	}
	return r.endWatch(key, listener.ResultFailed, "The fix run did not deliver: "+r.scrubText(reason), nil)
}

// gitlabProblem logs a failed read of GitLab; a refused token stops the listener like any credential.
func (r *listenRunner) gitlabProblem(key string, err error) {
	var ge *apperr.GitLabError
	if errors.As(err, &ge) && ge.Kind == apperr.GitLabAuth {
		r.setStop(&apperr.ConfigError{Msg: "GitLab refused gitlab.api_token_env: " + firstLineOf(err.Error())})
		return
	}
	if r.ctx.Err() == nil {
		r.logf("%s: cannot read its merge request's pipeline: %s", key, firstLineOf(err.Error()))
	}
}

// endWatch ends a watching ticket: the outcome and its note in the entry, then the comment and the
// transition by write, which repeats neither (SPEC §4, §6).
func (r *listenRunner) endWatch(key string, result listener.Result, note string, jobs []domain.PipelineJob) error {
	if reviewed(r.entryOf(key)) {
		return r.endRoundWatch(key, result, note, jobs)
	}
	return r.endWatchWith(key, result, note, func(e listener.Entry, w listener.Watch, run *domain.Run) []string {
		if result == listener.ResultDone {
			body := r.mergeRequestBody(e.Service, run)
			if line := listener.PipelineLine(w.Fixes, note); line != "" {
				body = append(body, line)
			}
			return body
		}
		lines := make([]listener.JobLine, len(jobs))
		for i, j := range jobs {
			lines[i] = listener.JobLine{Job: j, URL: gitlab.JobURL(r.gitlabBase, w.Project, j.ID)}
		}
		return listener.PipelineRed(jira.Escape, r.mrLink(w), w.Fixes, note, lines)
	})
}

// endWatchWith ends a watching (or checking) ticket with result: the outcome and its note in the
// entry, then the comment body gives and the transition by write, which repeats neither. A done
// ticket with listener.review goes on reviewing its merge request.
func (r *listenRunner) endWatchWith(key string, result listener.Result, note string, body func(e listener.Entry, w listener.Watch, run *domain.Run) []string) error {
	if err := r.update(key, func(e *listener.Entry) {
		e.Outcome, e.Reason = result, note
		if result == listener.ResultDone && r.lc.Review != nil && r.notes != nil {
			e.Review = &listener.ReviewWatch{Project: e.Pipeline.Project, IID: e.Pipeline.IID}
		}
	}); err != nil {
		return err
	}
	e := r.entryOf(key)
	w := *e.Pipeline
	var run *domain.Run
	if e.RunID != "" {
		store := persistence.NewStore(filepath.Join(r.servicesDir, e.Service, runsBaseDir))
		if loaded, err := store.LoadRun(e.RunID); err == nil {
			run = loaded
		}
	}
	d := listener.Decision{Comment: listener.CommentMergeRequest, Transition: result}
	if result != listener.ResultDone {
		d.Comment = listener.CommentFailure
	}
	if err := r.write(key, d, &outcome{run: run, line: runResult{RunID: e.RunID}, body: body(e, w, run)}); err != nil {
		return err
	}
	r.mu.Lock()
	// A ticket ended in a slot (a fix run's, a check's) is counted when it leaves the slot.
	if _, inSlot := r.runs[key]; !inSlot {
		r.endedLocked(key)
	}
	r.mu.Unlock()
	return nil
}
