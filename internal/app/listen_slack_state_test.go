package app

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/listener"
)

// slackEntryFor is a valid Slack entry of the message ts in phase, finished done when it is finished.
func slackEntryFor(ts string, phase listener.SlackPhase, at time.Time) listener.SlackEntry {
	e := listener.SlackEntry{Channel: "C0123456789", TS: ts, User: "U0123456789", Text: "fix it", Service: "billing", Phase: phase}
	switch phase {
	case listener.SlackQueued:
		e.QueuedAt = at
	case listener.SlackRunning:
		e.StartedAt = at
	case listener.SlackFinished:
		e.Outcome, e.FinishedAt = listener.ResultDone, at
	}
	return e
}

// The status counts the Slack tasks not finished by phase, and a Slack task's outcome with the
// tickets' when its slot ends (specs/slack-listener/SPEC.md §4).
func TestListenStatus_CountsSlackTasks(t *testing.T) {
	r := newSlotRunner(t, 2, io.Discard)
	var got ListenStatus
	r.onStatus = func(s ListenStatus) { got = s }
	now := time.Now().UTC()
	r.state.Slack = map[string]listener.SlackEntry{
		"C0123456789/1765270000.000100": slackEntryFor("1765270000.000100", listener.SlackQueued, now),
		"C0123456789/1765270000.000200": slackEntryFor("1765270000.000200", listener.SlackQueued, now),
		"C0123456789/1765270000.000300": slackEntryFor("1765270000.000300", listener.SlackRunning, now),
		"C0123456789/1765270000.000400": slackEntryFor("1765270000.000400", listener.SlackFinished, now),
	}
	r.runs[slackRunKey("C0123456789/1765270000.000300")] = "billing"
	r.publish()
	if got.Slack["queued"] != 2 || got.Slack["running"] != 1 || len(got.Slack) != 2 {
		t.Errorf("Slack = %v, want 2 queued and 1 running, finished not counted", got.Slack)
	}
	if len(got.Running) != 1 || got.Running[0] != "slack:C0123456789/1765270000.000300" {
		t.Errorf("Running = %v, want the Slack task's slot", got.Running)
	}

	r.mu.Lock()
	r.endedLocked(slackRunKey("C0123456789/1765270000.000400"))
	r.endedLocked(slackRunKey("C0123456789/1765270000.000100"))
	r.mu.Unlock()
	if r.outcomes["done"] != 1 || len(r.outcomes) != 1 {
		t.Errorf("outcomes = %v, want the finished Slack task's done only", r.outcomes)
	}

	// Without Slack tasks the status has no slack key.
	r.state.Slack = nil
	r.publish()
	if got.Slack != nil {
		t.Errorf("Slack = %v without Slack tasks, want none", got.Slack)
	}
}

// Retention forgets a finished Slack task like a finished ticket, with its task files and logs, and
// keeps one in progress (specs/slack-listener/SPEC.md §3.2).
func TestListenRetention_ForgetsFinishedSlackTasks(t *testing.T) {
	r, clock := retentionRunner(t, filepath.Join(t.TempDir(), "none"))
	done, running := "C0123456789/1765270000.000100", "C0123456789/1765270000.000200"
	r.state.Slack = map[string]listener.SlackEntry{
		done:    slackEntryFor("1765270000.000100", listener.SlackFinished, *clock),
		running: slackEntryFor("1765270000.000200", listener.SlackRunning, *clock),
	}
	home := filepath.Dir(r.stateFile)
	files := []string{
		"tasks/slack-C0123456789-1765270000.000100.1.json", "logs/slack-C0123456789-1765270000.000100.1.log",
		"tasks/slack-C0123456789-1765270000.000200.1.json",
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(home, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(f string) bool { _, err := os.Stat(filepath.Join(home, f)); return err == nil }

	r.retain()
	if _, ok := r.state.Slack[done]; !ok || !exists(files[0]) {
		t.Fatal("a Slack task finished just now was forgotten")
	}
	*clock = clock.Add(month + 2*24*time.Hour)
	r.retain()
	if _, ok := r.state.Slack[done]; ok || exists(files[0]) || exists(files[1]) {
		t.Error("the finished Slack task and its files must be gone after the retention")
	}
	if _, ok := r.state.Slack[running]; !ok || !exists(files[2]) {
		t.Error("the running Slack task and its file must stay")
	}
	data, err := os.ReadFile(r.stateFile)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := listener.ParseState(data); err != nil || len(st.Slack) != 1 {
		t.Errorf("the saved state must hold the running Slack task only: %v %+v", err, st.Slack)
	}
}
