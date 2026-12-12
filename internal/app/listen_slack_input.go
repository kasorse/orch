package app

import (
	"time"

	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/slack"
)

// The task needs more detail (specs/slack-listener/SPEC.md §7, §8; MVP.md §51.20), moved from
// feat/slackbridge's approve.go (866d272: askMore, Force) and Handle's thread reply, its in-memory asks
// map replaced by the entry's needs_input phase in the state. A run that ends "task needs input" (exit
// 4) frees its slot; askSlack posts its open points and assumptions with Run anyway and the entry waits
// needs_input until expires_at. onSlackReply takes a reply in the task's thread from a user of
// listener.slack.users: added to the task's text under "Answer in the thread:", at most
// MaxSlackRounds times, it queues the task again. Run anyway (onSlackAction) queues it with override:
// the next attempt's task file carries clarify_override, and that run's clarification ends overridden
// instead of stopping. Either way the next attempt is a new run (a run stopped for input has nothing
// to resume), and with mode approve a new plan: neither skips the approval.

// askSlack makes the Slack task key wait needs_input on run, which stopped for input (SPEC §7.1): the
// entry is saved with the run and expires_at, before text, the questions, is posted with Run anyway in
// the task's thread; then the message's ts is recorded. The next attempt is a new run with a progress
// message of its own. Questions whose post failed have no button: a reply in the thread still answers
// them, and they wait for their expiry.
func (r *listenRunner) askSlack(key string, run *domain.Run, text string) error {
	runKey := slackRunKey(key)
	expires := r.now().UTC().Add(r.slackExpire())
	var e listener.SlackEntry
	if err := r.updateSlack(key, func(x *listener.SlackEntry) {
		x.Phase, x.Interrupted = listener.SlackNeedsInput, false
		x.RunID, x.RunDir = run.ID, listener.RunDir(x.Service, run.ID)
		x.ExpiresAt, x.ApprovedBy, x.Prompt = expires, "", nil
		x.Progress = listener.SlackWrite{}
		e = *x
	}); err != nil {
		return err
	}
	r.mu.Lock()
	delete(r.slackRetry, key)
	r.mu.Unlock()
	r.logf("%s needs input: run %s stopped with open points; it waits for an answer in its thread or Run anyway until %s",
		runKey, run.ID, expires.Format(time.RFC3339))
	if r.slack == nil || r.slackAuth.Load() {
		return nil
	}
	ts, err := r.slack.PostButtons(r.bg, e.Channel, e.TS, text, slack.ForceButton(key))
	if err != nil {
		r.slackProblem(r.bg, key, "cannot post its questions; an answer in its thread is still taken", err)
		return nil
	}
	if !listener.ValidSlackTS(ts) {
		r.logf("%s: Slack answered the questions' post with an unexpected ts; their button is not recorded", runKey)
		return nil
	}
	return r.updateSlack(key, func(x *listener.SlackEntry) {
		if x.Phase == listener.SlackNeedsInput && x.RunID == run.ID {
			x.Prompt = &listener.SlackPrompt{TS: ts}
		}
	})
}

// onSlackReply takes a reply in the thread of the Slack task key from a user of listener.slack.users
// (SPEC §7.1), in the Socket Mode goroutine: it never starts a run. A task waiting needs_input gets the
// reply under "Answer in the thread:", a round taken, and is queued again; the reply gets :eyes: and the
// questions' button is replaced by who answered. After MaxSlackRounds answers, or when the text would
// get too long, the reply is refused with a message. A reply to a task that waits for no answer, an
// empty one, and one Slack delivers again are log lines.
func (r *listenRunner) onSlackReply(ev slack.Event, key string) {
	runKey := slackRunKey(key)
	answer := listener.SlackPlainText(ev.Text, r.slackBot)
	r.mu.Lock()
	e, ok := r.state.SlackEntry(key)
	switch {
	case !ok || e.ReplyTS == ev.TS:
		// Forgotten meanwhile, or the same reply delivered again: it was taken once.
		r.mu.Unlock()
		return
	case e.Phase != listener.SlackNeedsInput:
		r.mu.Unlock()
		r.logf("%s: a reply in its thread by %s is not read: the task is %s and waits for no answer", runKey, ev.User, slackPhaseWord(e))
		return
	case answer == "":
		r.mu.Unlock()
		r.logf("%s: an empty reply in its thread by %s is not read", runKey, ev.User)
		return
	case e.Rounds >= listener.MaxSlackRounds:
		r.mu.Unlock()
		r.logf("%s: a reply in its thread by %s is refused: the task took its %d answers", runKey, ev.User, listener.MaxSlackRounds)
		r.slackReply(key, e.Channel, e.TS, listener.SlackRoundsSpent())
		return
	}
	text, err := listener.SlackWithAnswer(e.Text, answer)
	if err != nil {
		r.mu.Unlock()
		r.logf("%s: a reply in its thread by %s is refused: %v", runKey, ev.User, err)
		r.slackReply(key, e.Channel, e.TS, listener.SlackRefusal(err, nil))
		return
	}
	next := e
	next.Text, next.Rounds, next.ReplyTS = text, e.Rounds+1, ev.TS
	next.Phase, next.QueuedAt, next.ExpiresAt, next.ApprovedBy = listener.SlackQueued, r.now().UTC(), time.Time{}, ""
	if err := r.state.SetSlack(key, next); err != nil {
		r.mu.Unlock()
		r.logf("%s: the reply is not taken: %v", runKey, err)
		return
	}
	if err := r.saveLocked(); err != nil {
		r.state.Slack[key] = e
		r.mu.Unlock()
		r.fail(err)
		return
	}
	r.mu.Unlock()
	r.publish()
	r.logf("%s: answer %d of %d by %s in its thread; the task runs again with it", runKey, next.Rounds, listener.MaxSlackRounds, ev.User)
	r.slackReact(key, ev.Channel, ev.TS, listener.SlackReactionQueued)
	if e.Prompt != nil {
		r.slackUpdate(key, e.Channel, e.Prompt.TS, listener.SlackAnswered(ev.User, next.Rounds))
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}
