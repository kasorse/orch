package listener

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var slackT0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

func validSlackEntry() SlackEntry {
	return SlackEntry{
		Channel: "C0123456789", TS: "1765274400.000100", User: "U0123456789",
		Text: "web: fix the login page", Service: "web", Phase: SlackQueued, QueuedAt: slackT0,
	}
}

// An older state, without slack, loads and is written back without the key.
func TestStateWithoutSlackLoadsUnchanged(t *testing.T) {
	old := `{"v":1,"tickets":{"PAY-1":{"phase":"finished","attempts":1,"outcome":"done"}}}`
	s, err := ParseState([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	data, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "slack") {
		t.Errorf("an older state gained a slack key:\n%s", data)
	}
}

func TestStateSlackRoundTrip(t *testing.T) {
	s := validState()
	queued := validSlackEntry()
	if err := s.AddSlack(queued); err != nil {
		t.Fatal(err)
	}
	planned := SlackEntry{
		Channel: "D0123456789", TS: "1765274500.000200", User: "U0123456789", Ticket: "PAY-12",
		Service: "billing", Project: "backend/billing", Phase: SlackPlanned, Attempts: 1, Rounds: 1,
		RunID: testRunID, RunDir: RunDir("billing", testRunID),
		Progress: SlackWrite{TS: "1765274600.000300"}, Prompt: &SlackPrompt{TS: "1765274700.000400"},
		Override: "W0123", ReplyTS: "1765274650.000350", QueuedAt: slackT0, ExpiresAt: slackT0.Add(24 * time.Hour),
	}
	if err := s.AddSlack(planned); err != nil {
		t.Fatal(err)
	}
	finished := validSlackEntry()
	finished.TS, finished.Phase, finished.Outcome, finished.Reason = "1765274800.000500", SlackFinished, ResultCancelled, "cancelled by U0123456789"
	finished.ApprovedBy, finished.Writes.Outcome, finished.FinishedAt = "U0123456789", SlackWrite{Intent: true}, slackT0
	if err := s.AddSlack(finished); err != nil {
		t.Fatal(err)
	}

	data, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseState(data)
	if err != nil {
		t.Fatalf("ParseState: %v\n%s", err, data)
	}
	for _, want := range []SlackEntry{queued, planned, finished} {
		e, ok := got.SlackEntry(SlackKey(want.Channel, want.TS))
		if !ok || e.Text != want.Text || e.Phase != want.Phase || e.Outcome != want.Outcome || e.Progress != want.Progress ||
			(want.Prompt != nil && (e.Prompt == nil || *e.Prompt != *want.Prompt)) || !e.ExpiresAt.Equal(want.ExpiresAt) ||
			e.Writes != want.Writes || e.Override != want.Override || e.ApprovedBy != want.ApprovedBy || e.ReplyTS != want.ReplyTS {
			t.Errorf("round trip of %s = %+v, want %+v", SlackKey(want.Channel, want.TS), e, want)
		}
	}
	if len(got.Tickets) != 1 {
		t.Errorf("tickets = %v", got.Tickets)
	}
}

// Slack delivers an event again when its acknowledgement was late: the key is refused.
func TestStateAddSlackRefusesAKnownMessage(t *testing.T) {
	s := NewState()
	if err := s.AddSlack(validSlackEntry()); err != nil {
		t.Fatal(err)
	}
	if err := s.AddSlack(validSlackEntry()); err == nil {
		t.Error("a second event for the same message was added")
	}
}

func TestSlackEntryValidation(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*SlackEntry)
		want   string
	}{
		{"channel", func(e *SlackEntry) { e.Channel = "#general" }, "not a Slack channel ID"},
		{"ts", func(e *SlackEntry) { e.TS = "../x" }, "not a Slack ts"},
		{"user", func(e *SlackEntry) { e.User = "alice" }, "not a Slack user ID"},
		{"override", func(e *SlackEntry) { e.Override = "<!channel>" }, "override"},
		{"phase", func(e *SlackEntry) { e.Phase = "waiting" }, "phase"},
		{"no task", func(e *SlackEntry) { e.Text = "" }, "its text or its ticket"},
		{"long text", func(e *SlackEntry) { e.Text = strings.Repeat("a", MaxSlackText+1) }, "text is over"},
		{"ticket", func(e *SlackEntry) { e.Ticket = "pay-1" }, "not an issue key"},
		{"service", func(e *SlackEntry) { e.Service = "../web" }, "not a service name"},
		{"project", func(e *SlackEntry) { e.Project = "a/../b" }, "not a project path"},
		{"rounds", func(e *SlackEntry) { e.Rounds = MaxSlackRounds + 1 }, "rounds"},
		{"outcome", func(e *SlackEntry) { e.Phase, e.Outcome = SlackFinished, ResultSpent }, "outcome"},
		{"finished without outcome", func(e *SlackEntry) { e.Phase = SlackFinished }, "needs an outcome"},
		{"outcome before the end", func(e *SlackEntry) { e.Outcome = ResultDone }, "finished task only"},
		{"reason", func(e *SlackEntry) { e.Phase, e.Outcome, e.Reason = SlackFinished, ResultFailed, "a\nb" }, "one line"},
		{"running without service", func(e *SlackEntry) { e.Phase, e.Service = SlackRunning, "" }, "needs its service"},
		{"queued without time", func(e *SlackEntry) { e.QueuedAt = time.Time{} }, "queued_at"},
		{"planned without run", func(e *SlackEntry) { e.Phase, e.ExpiresAt = SlackPlanned, slackT0 }, "expires_at"},
		{"run dir", func(e *SlackEntry) { e.RunID, e.RunDir = testRunID, "x" }, "run_dir"},
		{"run without dir", func(e *SlackEntry) { e.RunID = testRunID }, "go together"},
		{"progress", func(e *SlackEntry) { e.Progress = SlackWrite{TS: "1.2", Intent: true} }, "progress"},
		{"prompt", func(e *SlackEntry) { e.Prompt = &SlackPrompt{TS: "x"} }, "prompt.ts"},
		{"reply", func(e *SlackEntry) { e.ReplyTS = "<!channel>" }, "reply_ts"},
		{"outcome write", func(e *SlackEntry) { e.Writes.Outcome = SlackWrite{TS: "x"} }, "writes.outcome"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := validSlackEntry()
			tt.mutate(&e)
			s := NewState()
			s.Slack = map[string]SlackEntry{SlackKey(e.Channel, e.TS): e}
			err := s.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Validate = %v, want %q", err, tt.want)
			}
		})
	}

	s := NewState()
	e := validSlackEntry()
	s.Slack = map[string]SlackEntry{"C0123456789/1.1": e}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "channel/ts") {
		t.Errorf("a key that is not the entry's = %v", err)
	}
	s.Slack = map[string]SlackEntry{}
	for i := range maxStateSlack + 1 {
		e.TS = fmt.Sprintf("1765274400.%06d", i)
		s.Slack[SlackKey(e.Channel, e.TS)] = e
	}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "at most 1000") {
		t.Errorf("1001 slack tasks = %v", err)
	}
}

func TestSlackPhases(t *testing.T) {
	allowed := map[SlackPhase][]SlackPhase{
		SlackQueued:     {SlackRunning, SlackFinished},
		SlackRunning:    {SlackQueued, SlackPlanned, SlackNeedsInput, SlackFinished},
		SlackPlanned:    {SlackQueued, SlackFinished},
		SlackNeedsInput: {SlackQueued, SlackFinished},
		SlackFinished:   nil,
	}
	all := []SlackPhase{SlackQueued, SlackRunning, SlackPlanned, SlackNeedsInput, SlackFinished}
	for from, tos := range allowed {
		for _, to := range all {
			want := false
			for _, a := range tos {
				want = want || a == to
			}
			if got := from.CanAdvance(to); got != want {
				t.Errorf("%s → %s = %v, want %v", from, to, got, want)
			}
		}
	}

	s := NewState()
	e := validSlackEntry()
	key := SlackKey(e.Channel, e.TS)
	if err := s.AddSlack(e); err != nil {
		t.Fatal(err)
	}
	e.Phase, e.Outcome = SlackPlanned, ""
	if err := s.SetSlack(key, e); err == nil {
		t.Error("queued went to planned without a run")
	}
	e.Phase, e.Outcome = SlackFinished, ResultCancelled
	if err := s.SetSlack(key, e); err != nil {
		t.Fatal(err)
	}
	e.Phase, e.Outcome = SlackQueued, ""
	if err := s.SetSlack(key, e); err == nil {
		t.Error("a finished task was queued again")
	}
	if err := s.SetSlack("C1/1.1", e); err == nil {
		t.Error("an unknown key was set")
	}
	s.DropSlack(key)
	if _, ok := s.SlackEntry(key); ok {
		t.Error("the entry stays after DropSlack")
	}
}
