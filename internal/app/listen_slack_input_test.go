package app

import (
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/slack"
)

// needsInputRunner is a runner whose Slack task waits needs_input on its first run, rounds answers
// taken; it has no Slack client, so nothing is posted.
func needsInputRunner(t *testing.T, rounds int) (*listenRunner, *strings.Builder, string) {
	t.Helper()
	var log strings.Builder
	r := newSlotRunner(t, 1, &log)
	r.slackBot = "UBOT0000001"
	const runID = "3b3001ed-2068-4e11-b487-665ab316098e"
	e := slackEntryFor("1765270000.000100", listener.SlackNeedsInput, time.Now().UTC())
	e.Attempts, e.Rounds = 1, rounds
	e.RunID, e.RunDir, e.ExpiresAt = runID, listener.RunDir("billing", runID), time.Now().Add(time.Hour)
	e.Prompt = &listener.SlackPrompt{TS: "1765280000.000001"}
	key := listener.SlackKey(e.Channel, e.TS)
	if err := r.state.AddSlack(e); err != nil {
		t.Fatal(err)
	}
	return r, &log, key
}

// replyEvent is a mention of the bot by the task's author in its thread.
func replyEvent(ts, text string) slack.Event {
	return slack.Event{Kind: slack.EventMessage, Channel: "C0123456789", TS: ts, ThreadTS: "1765270000.000100",
		User: "U0123456789", Text: "<@UBOT0000001> " + text}
}

// A reply in the thread of a task that needs input is added under "Answer in the thread:", takes a
// round, and queues the task (specs/slack-listener/SPEC.md §7.1); Slack delivering it again adds
// nothing.
func TestSlackReply_AnswersATaskThatNeedsInput(t *testing.T) {
	r, _, key := needsInputRunner(t, 0)

	r.onSlackReply(replyEvent("1765270100.000200", "ISO 8601 &amp; UTC"), key)

	e, _ := r.state.SlackEntry(key)
	if e.Phase != listener.SlackQueued || e.Rounds != 1 || e.ReplyTS != "1765270100.000200" || !e.ExpiresAt.IsZero() ||
		e.Text != "fix it\n\n"+listener.SlackAnswerLine+"\nISO 8601 & UTC" {
		t.Fatalf("after the reply the entry = %+v, want queued with the answer, one round", e)
	}
	select {
	case <-r.wake:
	default:
		t.Error("the reply did not wake the loop")
	}

	// The same reply again, the task waiting once more: it is not added twice.
	e.Phase, e.ExpiresAt = listener.SlackNeedsInput, time.Now().Add(time.Hour)
	r.state.Slack[key] = e
	r.onSlackReply(replyEvent("1765270100.000200", "ISO 8601 &amp; UTC"), key)
	if got, _ := r.state.SlackEntry(key); got.Phase != listener.SlackNeedsInput || got.Rounds != 1 || got.Text != e.Text {
		t.Errorf("a reply delivered again changed the entry: %+v", got)
	}
}

// After MaxSlackRounds answers, a reply is refused; a reply to a task that waits for no answer and an
// empty one are not read. None of them changes the entry.
func TestSlackReply_RefusedWhenTheTaskTakesNoAnswer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rounds int
		phase  listener.SlackPhase
		text   string
		want   string
	}{
		{"rounds spent", listener.MaxSlackRounds, listener.SlackNeedsInput, "more", "the task took its 3 answers"},
		{"running", 0, listener.SlackRunning, "more", "the task is running and waits for no answer"},
		{"empty", 0, listener.SlackNeedsInput, "", "an empty reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, log, key := needsInputRunner(t, tc.rounds)
			before := r.state.Slack[key]
			if tc.phase != before.Phase {
				before.Phase, before.ExpiresAt, before.StartedAt = tc.phase, time.Time{}, time.Now()
				r.state.Slack[key] = before
			}

			r.onSlackReply(replyEvent("1765270100.000200", tc.text), key)

			if got := r.state.Slack[key]; got.Phase != before.Phase || got.Rounds != before.Rounds || got.Text != before.Text || got.ReplyTS != "" {
				t.Errorf("the entry changed: %+v", got)
			}
			if !strings.Contains(log.String(), tc.want) {
				t.Errorf("the log lacks %q:\n%s", tc.want, log.String())
			}
		})
	}
}

// Run anyway on the questions queues the task with override and a round taken, even after the last
// answer; on a plan's buttons, or a second time, it changes nothing (SPEC §7.2).
func TestSlackForce_QueuesWithOverride(t *testing.T) {
	r, log, key := needsInputRunner(t, listener.MaxSlackRounds)
	click := slack.Event{Kind: slack.EventAction, ActionID: slack.ActionForce, Value: key, User: "U0AAAAAAAAA",
		Channel: "C0123456789", TS: "1765280000.000001"}

	r.onSlackAction(click)

	e, _ := r.state.SlackEntry(key)
	if e.Phase != listener.SlackQueued || e.Override != "U0AAAAAAAAA" || e.Rounds != listener.MaxSlackRounds || e.ApprovedBy != "" || !e.ExpiresAt.IsZero() {
		t.Fatalf("after Run anyway the entry = %+v, want queued with the override", e)
	}
	r.onSlackAction(click)
	if got, _ := r.state.SlackEntry(key); got.Phase != listener.SlackQueued || got.Override != "U0AAAAAAAAA" {
		t.Errorf("a second click changed the entry: %+v", got)
	}
	if !strings.Contains(log.String(), "a click on orch_force by U0AAAAAAAAA changes nothing: the task is queued") {
		t.Errorf("the log lacks the refusal of the second click:\n%s", log.String())
	}

	// Run on the questions' message, which has no Run: nothing.
	r2, _, key2 := needsInputRunner(t, 0)
	run := click
	run.ActionID, run.Value = slack.ActionRun, key2
	r2.onSlackAction(run)
	if got, _ := r2.state.SlackEntry(key2); got.Phase != listener.SlackNeedsInput || got.ApprovedBy != "" {
		t.Errorf("Run on a task that needs input changed it: %+v", got)
	}
}
