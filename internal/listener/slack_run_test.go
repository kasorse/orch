package listener

import (
	"strings"
	"testing"
	"time"
)

// The outcome of a task that ended before any run names the result and why, escaped.
func TestSlackNotRun(t *testing.T) {
	got := SlackNotRun(ResultBlocked, "no service: <!channel> & <http://x|y>")
	want := "*Needs input*: the task did not run: no service: &lt;!channel&gt; &amp; &lt;http://x|y&gt;"
	if got != want {
		t.Errorf("SlackNotRun = %q, want %q", got, want)
	}
	if got := SlackNotRun(ResultFailed, " "); !strings.HasPrefix(got, "*Failed*: the task did not run: ") || strings.HasSuffix(got, ": ") {
		t.Errorf("SlackNotRun without a reason = %q", got)
	}
}

// interrupted goes with a running task only, and an older entry without the two new fields loads.
func TestSlackEntry_Interrupted(t *testing.T) {
	e := SlackEntry{Channel: "C0123456789", TS: "1765270000.000100", User: "U0123456789", Text: "fix it",
		Service: "web", Phase: SlackRunning, Interrupted: true, StartedAt: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)}
	if err := e.validate(); err != nil {
		t.Fatalf("a running interrupted task: %v", err)
	}
	e.Phase, e.QueuedAt = SlackQueued, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	if err := e.validate(); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("a queued interrupted task: %v, want refused", err)
	}
	st, err := ParseState([]byte(`{"v":1,"tickets":{},"slack":{"C0123456789/1765270000.000100":{"channel":"C0123456789","ts":"1765270000.000100","user":"U0123456789","text":"fix it","phase":"queued","queued_at":"2026-12-09T10:00:00Z"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Slack["C0123456789/1765270000.000100"]; got.Interrupted || !got.StartedAt.IsZero() {
		t.Errorf("entry = %+v", got)
	}
}
