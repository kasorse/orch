package app

import (
	"context"
	"sync"

	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
)

// The progress comment (specs/listener-ticket/SPEC.md §1.2, §1.3, MVP.md §51.17): with
// listener.progress a ticket's run (and its resume) keeps one comment on the ticket up to date. The
// run knows nothing of Jira: at each step's start runObserver calls the function the listener put in
// the context, which only stores the newest value and wakes the ticket's writer. The writer, a
// goroutine of its own, sends one request at a time, the newest value only, so a slow or failing Jira
// never delays a step.

// progressFunc is what a run reports the start of each of its steps to.
type progressFunc func(listener.Progress)

type progressKey struct{}

// withProgress returns a context whose run reports each step's start to report.
func withProgress(ctx context.Context, report progressFunc) context.Context {
	return context.WithValue(ctx, progressKey{}, report)
}

// progressOf is the progress function of ctx, nil when it has none (every run but a listener's).
func progressOf(ctx context.Context) progressFunc {
	f, _ := ctx.Value(progressKey{}).(progressFunc)
	return f
}

// stepProgress is what the run says of itself at the start of action: its id, the action's place in
// the workflow and the workflow's length, the fix count and, after a failed test or review, which,
// and the branch once the worktree exists. Every value is Go's.
func stepProgress(run *domain.Run, action domain.ActionType) listener.Progress {
	p := listener.Progress{RunID: run.ID, Action: action, Fixes: run.FixIterations}
	if run.Workflow != nil {
		p.Steps = len(run.Workflow.Steps)
		for i, s := range run.Workflow.Steps {
			if s.Action == action {
				p.Step = i
				break
			}
		}
	}
	if action == domain.ActionImplement && p.Fixes > 0 && len(run.Executions) > 0 {
		if last := run.Executions[len(run.Executions)-1].Action; last == domain.ActionTest || last == domain.ActionReview {
			p.After = last
		}
	}
	if run.Worktree != nil {
		p.Branch = run.Worktree.Branch
	}
	return p
}

// progressWriter keeps the progress comment of one ticket while its run goes.
type progressWriter struct {
	r       *listenRunner
	key     string
	service string
	attempt int

	// mu guards latest, the newest value the run reported and the writer has not taken yet.
	mu     sync.Mutex
	latest *listener.Progress
	wake   chan struct{}
	quit   chan struct{}
	done   chan struct{}
	// sent is the text Jira holds, as far as the writer knows; only its goroutine reads it.
	sent string
}

// startProgress starts the writer of key's progress comment, nil without listener.progress or when
// the cycle has an intent without an id: that comment may exist, so the cycle has none (SPEC §1.2).
func (r *listenRunner) startProgress(key string) *progressWriter {
	if r.lc == nil || !r.lc.Progress {
		return nil
	}
	e := r.entryOf(key)
	if e.Progress.Intent {
		r.logf("%s: its progress comment may have been posted without an answer; this cycle has none", key)
		return nil
	}
	w := &progressWriter{
		r: r, key: key, service: e.Service, attempt: e.Attempts + 1,
		wake: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{}),
	}
	go w.loop()
	return w
}

// report is the run's progress function: it stores p and wakes the writer, never waiting on it.
func (w *progressWriter) report(p listener.Progress) {
	w.mu.Lock()
	w.latest = &p
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// stop ends the writer once the run returned and waits for its request in flight. A value it had not
// sent yet is dropped, as the end's edit (endProgress) or the resume's next step replaces it, except
// when the writer has sent nothing: then it is sent, so a run that reported a step has its comment.
func (w *progressWriter) stop() {
	if w == nil {
		return
	}
	close(w.quit)
	<-w.done
}

func (w *progressWriter) loop() {
	defer close(w.done)
	for {
		select {
		case <-w.quit:
			if p := w.take(); p != nil && w.sent == "" {
				w.send(*p)
			}
			return
		case <-w.wake:
		}
		if p := w.take(); p != nil {
			w.send(*p)
		}
	}
}

// take is the newest value not taken yet, nil when there is none.
func (w *progressWriter) take() *listener.Progress {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.latest
	w.latest = nil
	return p
}

// send writes p's text, unless Jira already holds it.
func (w *progressWriter) send(p listener.Progress) {
	r := w.r
	if r.jiraAuth.Load() {
		return
	}
	p.Service, p.Attempt, p.MaxAttempts, p.At = w.service, w.attempt, r.lc.MaxAttempts, r.now()
	text := listener.ProgressBody(jira.Escape, p, !r.lc.Unsigned)
	if text == w.sent {
		return
	}
	if r.putProgress(r.ctx, w.key, text) {
		w.sent = text
	}
}

// putProgress writes text as key's progress comment and reports whether Jira took it: an edit of the
// comment the entry records, or, when it has none, its creation, with the intent saved before the
// POST and the id after the answer (SPEC §1.2). A failure is a log line; the run and its outcome do
// not change. A creation that may have reached Jira is never made again in the cycle.
func (r *listenRunner) putProgress(ctx context.Context, key, text string) bool {
	e := r.entryOf(key)
	switch {
	case e.Progress.Comment != "":
		if err := r.jira.EditComment(ctx, key, e.Progress.Comment, text); err != nil {
			if !r.isAuth(err) && ctx.Err() == nil {
				r.logf("%s: cannot edit its progress comment: %s", key, firstLineOf(err.Error()))
			}
			return false
		}
		return true
	case e.Progress.Intent:
		return false
	}
	if err := r.update(key, func(e *listener.Entry) { e.Progress = listener.ProgressWrite{Intent: true} }); err != nil {
		r.logf("%s: no progress comment: %v", key, err)
		return false
	}
	// Not cut off by a stop: an id Jira gave is recorded, so the comment is edited and never doubled.
	id, err := r.jira.Comment(r.bg, key, text)
	switch {
	case err == nil:
		if err := r.update(key, func(e *listener.Entry) {
			e.Progress = listener.ProgressWrite{Comment: id}
			r.own(e, id)
		}); err != nil {
			r.logf("%s: cannot record its progress comment %s: %v", key, id, err)
			return false
		}
		return true
	case jira.MayExist(err):
		r.isAuth(err)
		r.logf("%s: the progress comment may have been posted and is not posted again in this cycle: %s", key, firstLineOf(err.Error()))
		return false
	}
	r.isAuth(err)
	r.logf("%s: cannot post its progress comment: %s", key, firstLineOf(err.Error()))
	if err := r.update(key, func(e *listener.Entry) { e.Progress = listener.ProgressWrite{} }); err != nil {
		r.logf("%s: %v", key, err)
	}
	return false
}

// endProgress edits key's progress comment, if the cycle has one, to the line that says the run
// runID ended with result; the outcome comment follows it (SPEC §1.1).
func (r *listenRunner) endProgress(key, runID string, result listener.Result) {
	if r.lc == nil || !r.lc.Progress || r.jiraAuth.Load() || runID == "" {
		return
	}
	if r.entryOf(key).Progress.Comment == "" {
		return
	}
	r.putProgress(r.bg, key, listener.ProgressEnded(jira.Escape, runID, result, !r.lc.Unsigned))
}
