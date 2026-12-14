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

// progressWriter keeps the progress comment of one ticket, or the progress message of one Slack task
// (specs/slack-listener/SPEC.md §5.2), while its run goes. What it writes to is its sink: the same
// writer, the same newest-value-only loop, for both.
type progressWriter struct {
	// text is a value as the sink shows it; put writes the text and reports whether the sink took
	// it; off reports that nothing more may be written to the sink (its credential was refused).
	text func(listener.Progress) string
	put  func(text string) bool
	off  func() bool

	// mu guards latest, the newest value the run reported and the writer has not taken yet.
	mu     sync.Mutex
	latest *listener.Progress
	wake   chan struct{}
	quit   chan struct{}
	done   chan struct{}
	// sent is the text the sink holds, as far as the writer knows; only its goroutine reads it.
	sent string
}

// newProgressWriter starts a writer whose sink is text, put and off.
func newProgressWriter(text func(listener.Progress) string, put func(string) bool, off func() bool) *progressWriter {
	w := &progressWriter{
		text: text, put: put, off: off,
		wake: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{}),
	}
	go w.loop()
	return w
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
	service, attempt := e.Service, e.Attempts+1
	return newProgressWriter(
		func(p listener.Progress) string {
			p.Service, p.Attempt, p.MaxAttempts, p.At = service, attempt, r.lc.MaxAttempts, r.now()
			return listener.ProgressBody(jira.Escape, p, !r.lc.Unsigned)
		},
		func(text string) bool { return r.putProgress(r.ctx, key, text) },
		r.jiraAuth.Load,
	)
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

// send writes p's text, unless the sink already holds it.
func (w *progressWriter) send(p listener.Progress) {
	if w.off() {
		return
	}
	text := w.text(p)
	if text == w.sent {
		return
	}
	if w.put(text) {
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

// slackAttempts is the attempt count a Slack task's progress names as its most: the message and its
// answers in the thread (specs/slack-listener/SPEC.md §7.1). A task the infrastructure sent back to
// the queue may go past it, and then shows its own count.
const slackAttempts = 1 + listener.MaxSlackRounds

// startSlackProgress starts the writer of the Slack task key's progress message (specs/slack-listener/
// SPEC.md §5.2): the same writer as a ticket's, with Slack as its sink, so a step never waits on
// Slack either. It is nil without a client, or when the task has an intent without a ts: that message
// may exist, so the task has none.
func (r *listenRunner) startSlackProgress(key string) *progressWriter {
	e, ok := r.slackEntry(key)
	if !ok || r.slack == nil {
		return nil
	}
	if e.Progress.Intent {
		r.logf("%s: its progress message may have been posted without an answer; the task has none", slackRunKey(key))
		return nil
	}
	service, attempt := e.Service, max(e.Attempts, 1)
	return newProgressWriter(
		func(p listener.Progress) string {
			p.Service, p.Attempt, p.MaxAttempts, p.At = service, attempt, max(attempt, slackAttempts), r.now()
			return listener.SlackProgressBody(p)
		},
		func(text string) bool { return r.putSlackProgress(r.ctx, key, text) },
		r.slackAuth.Load,
	)
}

// putSlackProgress writes text as the Slack task key's progress message and reports whether Slack
// took it: an edit of the message the entry records, or, when it has none, a post in the task's
// thread, with the intent saved before the post and the ts after the answer. A post that may have
// reached Slack is never made again; a failure is a log line, and the run goes on.
func (r *listenRunner) putSlackProgress(ctx context.Context, key, text string) bool {
	e, ok := r.slackEntry(key)
	switch {
	case !ok || r.slack == nil || r.slackAuth.Load():
		return false
	case e.Progress.TS != "":
		if err := r.slack.Update(ctx, e.Channel, e.Progress.TS, text); err != nil {
			r.slackProblem(ctx, key, "cannot edit its progress message", err)
			return false
		}
		return true
	case e.Progress.Intent:
		return false
	}
	if err := r.updateSlack(key, func(e *listener.SlackEntry) { e.Progress = listener.SlackWrite{Intent: true} }); err != nil {
		r.logf("%s: no progress message: %v", slackRunKey(key), err)
		return false
	}
	// Not cut off by a stop: a ts Slack gave is recorded, so the message is edited and never doubled.
	ts, err := r.slack.Post(r.bg, e.Channel, e.TS, text)
	if err != nil {
		r.slackProblem(r.bg, key, "cannot post its progress message", err)
		if slackNotSent(err) {
			if err := r.updateSlack(key, func(e *listener.SlackEntry) { e.Progress = listener.SlackWrite{} }); err != nil {
				r.logf("%s: %v", slackRunKey(key), err)
			}
		}
		return false
	}
	if err := r.updateSlack(key, func(e *listener.SlackEntry) { e.Progress = listener.SlackWrite{TS: ts} }); err != nil {
		r.logf("%s: cannot record its progress message %s: %v", slackRunKey(key), ts, err)
		return false
	}
	return true
}

// endSlackProgress edits the Slack task's progress message, if it has one, to the line that says the
// run runID ended with result; the outcome message follows it (SPEC §5.2).
func (r *listenRunner) endSlackProgress(key, runID string, result listener.Result) {
	if runID == "" {
		return
	}
	if e, ok := r.slackEntry(key); !ok || e.Progress.TS == "" {
		return
	}
	r.putSlackProgress(r.bg, key, listener.SlackProgressEnded(runID, result))
}
