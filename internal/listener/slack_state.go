package listener

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

// The Slack entries of state.json (specs/slack-listener/SPEC.md §3.2): State.Slack, keyed by
// SlackKey of the message that started the task.

const (
	// maxStateSlack bounds State.Slack.
	maxStateSlack = 1000
	// MaxSlackRounds bounds the thread replies and Run anyway one task takes (SPEC §7.1).
	MaxSlackRounds = 3
)

// The results only a Slack entry ends with (SPEC §6): its plan cancelled, or left until it expired.
const (
	ResultCancelled Result = "cancelled"
	ResultExpired   Result = "expired"
)

// validSlackResult reports whether r is a result a Slack entry may hold; "" is no result yet.
func validSlackResult(r Result) bool {
	switch r {
	case "", ResultDone, ResultBlocked, ResultFailed, ResultRetry, ResultNone, ResultCancelled, ResultExpired:
		return true
	}
	return false
}

// SlackPhase is how far a Slack task got.
type SlackPhase string

const (
	// SlackQueued waits for a slot: a new message, an approved plan, or an answered question.
	SlackQueued SlackPhase = "queued"
	// SlackRunning is saved before the run starts.
	SlackRunning SlackPhase = "running"
	// SlackPlanned is a plan whose buttons wait for Run or Cancel (SPEC §6).
	SlackPlanned SlackPhase = "planned"
	// SlackNeedsInput is a run that stopped for input, waiting for a reply or Run anyway (SPEC §7).
	SlackNeedsInput SlackPhase = "needs_input"
	// SlackFinished is a task whose outcome was posted, or given up on.
	SlackFinished SlackPhase = "finished"
)

// Valid reports whether p is one of the phases.
func (p SlackPhase) Valid() bool {
	switch p {
	case SlackQueued, SlackRunning, SlackPlanned, SlackNeedsInput, SlackFinished:
		return true
	}
	return false
}

// CanAdvance reports whether a Slack task in phase p may move to phase to: queued, running, then
// finished, or planned or needs_input until a button or a reply queues it again; a running task
// whose run failed on the infrastructure is queued again. A finished task never starts again: a
// new message is a new task.
func (p SlackPhase) CanAdvance(to SlackPhase) bool {
	switch p {
	case SlackQueued:
		return to == SlackRunning || to == SlackFinished
	case SlackRunning:
		return to == SlackQueued || to == SlackPlanned || to == SlackNeedsInput || to == SlackFinished
	case SlackPlanned, SlackNeedsInput:
		return to == SlackQueued || to == SlackFinished
	}
	return false
}

// SlackWrite is the record of one message the listener posts in a task's thread: Intent is saved
// before the request, TS, the message's ts, takes its place once Slack answered. An Intent that
// stays is a message that may exist: it is never posted again.
type SlackWrite struct {
	TS     string `json:"ts,omitempty"`
	Intent bool   `json:"intent,omitempty"`
}

// SlackPrompt is the message with the buttons (SPEC §6, §7).
type SlackPrompt struct {
	TS string `json:"ts"`
}

// SlackWrites are the writes of a Slack task's outcome.
type SlackWrites struct {
	Outcome SlackWrite `json:"outcome,omitzero"`
}

// SlackEntry is what the listener keeps of one Slack task.
type SlackEntry struct {
	// Channel, TS and User are the message that started the task and its author.
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	User    string `json:"user"`
	// Text is the parsed text, with the answers given in the thread; at most MaxSlackText.
	Text    string     `json:"text,omitempty"`
	Ticket  string     `json:"ticket,omitempty"`
	Service string     `json:"service,omitempty"`
	Project string     `json:"project,omitempty"`
	Phase   SlackPhase `json:"phase"`
	// Attempts are the runs started; Rounds the thread replies and Run anyway taken.
	Attempts int `json:"attempts,omitempty"`
	Rounds   int `json:"rounds,omitempty"`
	// RunID and RunDir are the run in progress or the last one; RunDir is derived, checked on load.
	RunID  string `json:"run_id,omitempty"`
	RunDir string `json:"run_dir,omitempty"`
	// StartedAt is when the last run was about to start: a restart finds the run by it when RunID is
	// not known yet. Interrupted says the listener's stop cut that run off: it is resumed on restart
	// whatever its run.json shows (a ticket's Entry has the same two).
	StartedAt   time.Time `json:"started_at,omitzero"`
	Interrupted bool      `json:"interrupted,omitempty"`
	// Progress is the progress message of the run (SPEC §5.2).
	Progress SlackWrite `json:"progress,omitzero"`
	// Prompt is the message with the buttons.
	Prompt *SlackPrompt `json:"prompt,omitempty"`
	// ReplyTS is the last reply in the thread taken as an answer (SPEC §7.1): Slack delivering it
	// again adds nothing.
	ReplyTS string `json:"reply_ts,omitempty"`
	// Override is the user who pressed Run anyway, ApprovedBy the one who pressed Run.
	Override   string      `json:"override,omitempty"`
	ApprovedBy string      `json:"approved_by,omitempty"`
	Writes     SlackWrites `json:"writes,omitzero"`
	Outcome    Result      `json:"outcome,omitempty"`
	Reason     string      `json:"reason,omitempty"`
	QueuedAt   time.Time   `json:"queued_at,omitzero"`
	ExpiresAt  time.Time   `json:"expires_at,omitzero"`
	FinishedAt time.Time   `json:"finished_at,omitzero"`
}

// ValidSlackUser reports whether s has the shape of a Slack user ID (domain.ValidSlackUser: the
// run's task.source.slack is checked by the same pattern).
func ValidSlackUser(s string) bool { return domain.ValidSlackUser(s) }

// ValidSlackChannel reports whether s has the shape of a Slack channel ID.
func ValidSlackChannel(s string) bool { return domain.ValidSlackChannel(s) }

// ValidSlackTS reports whether s has the shape of a Slack message ts.
func ValidSlackTS(s string) bool { return domain.ValidSlackTS(s) }

// SlackKey is the key of the task the message ts in channel started.
func SlackKey(channel, ts string) string { return channel + "/" + ts }

// SlackEntry returns the Slack entry of key and whether there is one.
func (s State) SlackEntry(key string) (SlackEntry, bool) {
	e, ok := s.Slack[key]
	return e, ok
}

// AddSlack adds a new Slack task. A key already in the state is refused: Slack delivers an event
// again when its acknowledgement was late, and the task exists.
func (s *State) AddSlack(e SlackEntry) error {
	key := SlackKey(e.Channel, e.TS)
	if _, ok := s.Slack[key]; ok {
		return fmt.Errorf("%s is already a task", key)
	}
	if err := e.validate(); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if s.Slack == nil {
		s.Slack = map[string]SlackEntry{}
	}
	s.Slack[key] = e
	return nil
}

// SetSlack replaces the Slack entry of key with e, after checking the phase moved legally (or
// stayed).
func (s *State) SetSlack(key string, e SlackEntry) error {
	old, ok := s.Slack[key]
	if !ok {
		return fmt.Errorf("%s is not a task", key)
	}
	if old.Phase != e.Phase && !old.Phase.CanAdvance(e.Phase) {
		return fmt.Errorf("%s cannot go from %s to %s", key, old.Phase, e.Phase)
	}
	s.Slack[key] = e
	return nil
}

// DropSlack forgets the Slack task of key.
func (s *State) DropSlack(key string) { delete(s.Slack, key) }

// validateSlack checks State.Slack read back from disk.
func (s State) validateSlack() error {
	if len(s.Slack) > maxStateSlack {
		return fmt.Errorf("%d slack tasks, at most %d", len(s.Slack), maxStateSlack)
	}
	for key, e := range s.Slack {
		if key != SlackKey(e.Channel, e.TS) {
			return fmt.Errorf("slack: %q is not the entry's channel/ts", key)
		}
		if err := e.validate(); err != nil {
			return fmt.Errorf("slack %s: %w", key, err)
		}
	}
	return nil
}

func (e SlackEntry) validate() error {
	oneLineOf := func(s string, n int) bool {
		return len(s) <= n && !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
	}
	switch {
	case !ValidSlackChannel(e.Channel):
		return fmt.Errorf("channel %q is not a Slack channel ID", e.Channel)
	case !ValidSlackTS(e.TS):
		return fmt.Errorf("ts %q is not a Slack ts", e.TS)
	case !ValidSlackUser(e.User):
		return fmt.Errorf("user %q is not a Slack user ID", e.User)
	case e.Override != "" && !ValidSlackUser(e.Override):
		return fmt.Errorf("override %q is not a Slack user ID", e.Override)
	case e.ApprovedBy != "" && !ValidSlackUser(e.ApprovedBy):
		return fmt.Errorf("approved_by %q is not a Slack user ID", e.ApprovedBy)
	case !e.Phase.Valid():
		return fmt.Errorf("phase %q is not queued, running, planned, needs_input or finished", e.Phase)
	case len(e.Text) > MaxSlackText:
		return fmt.Errorf("text is over %d bytes", MaxSlackText)
	case e.Text == "" && e.Ticket == "":
		return errors.New("a task needs its text or its ticket")
	case e.Ticket != "" && !domain.ValidTicketKey(e.Ticket):
		return fmt.Errorf("ticket %q is not an issue key", e.Ticket)
	case e.Service != "" && !ValidService(e.Service):
		return fmt.Errorf("service %q is not a service name", e.Service)
	case e.Project != "" && (!projectPattern.MatchString(e.Project) || hasDotSegment(e.Project) || len(e.Project) > 255):
		return fmt.Errorf("project %q is not a project path", e.Project)
	case e.Attempts < 0 || e.Attempts > maxStateAttempts:
		return fmt.Errorf("attempts %d outside 0..%d", e.Attempts, maxStateAttempts)
	case e.Rounds < 0 || e.Rounds > MaxSlackRounds:
		return fmt.Errorf("rounds %d outside 0..%d", e.Rounds, MaxSlackRounds)
	case !validSlackResult(e.Outcome):
		return fmt.Errorf("outcome %q is not done, blocked, failed, retry, none, cancelled or expired", e.Outcome)
	case !oneLineOf(e.Reason, maxStateReason):
		return fmt.Errorf("reason must be one line of at most %d bytes", maxStateReason)
	case e.Phase == SlackFinished && e.Outcome == "":
		return errors.New("a finished task needs an outcome")
	case e.Phase != SlackFinished && e.Outcome != "":
		return errors.New("an outcome goes with a finished task only")
	case e.Phase == SlackRunning && e.Service == "":
		return errors.New("a running task needs its service")
	case e.Interrupted && e.Phase != SlackRunning:
		return errors.New("interrupted goes with a running task only")
	case e.Phase == SlackQueued && e.QueuedAt.IsZero():
		return errors.New("a queued task needs queued_at")
	case (e.Phase == SlackPlanned || e.Phase == SlackNeedsInput) && (e.ExpiresAt.IsZero() || e.RunID == ""):
		return errors.New("a planned or needs_input task needs its run and expires_at")
	case (e.RunID == "") != (e.RunDir == ""):
		return errors.New("run_id and run_dir go together")
	case e.RunID != "" && e.Service == "":
		return errors.New("a run needs its service")
	case e.RunID != "" && !ValidRunID(e.RunID):
		return fmt.Errorf("run_id %q is not a run id", e.RunID)
	case e.RunID != "" && e.RunDir != RunDir(e.Service, e.RunID):
		return fmt.Errorf("run_dir %q is not %q, which the service and the run id give", e.RunDir, RunDir(e.Service, e.RunID))
	case e.Prompt != nil && !ValidSlackTS(e.Prompt.TS):
		return fmt.Errorf("prompt.ts %q is not a Slack ts", e.Prompt.TS)
	case e.ReplyTS != "" && !ValidSlackTS(e.ReplyTS):
		return fmt.Errorf("reply_ts %q is not a Slack ts", e.ReplyTS)
	}
	if err := e.Progress.validate(); err != nil {
		return fmt.Errorf("progress: %w", err)
	}
	if err := e.Writes.Outcome.validate(); err != nil {
		return fmt.Errorf("writes.outcome: %w", err)
	}
	return nil
}

func (w SlackWrite) validate() error {
	switch {
	case w.TS != "" && w.Intent:
		return errors.New("a message with a ts has no intent")
	case w.TS != "" && !ValidSlackTS(w.TS):
		return fmt.Errorf("ts %q is not a Slack ts", w.TS)
	}
	return nil
}
