package listener

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

// StateVersion is the "v" of state.json.
const StateVersion = 1

// Bounds of the state, enforced when it is read back.
const (
	maxStateTickets  = 10000
	maxStateAttempts = 1000
	maxStateReason   = 1000
	maxStateRetries  = 64
	// maxStateChildren bounds the children and the links of one plan (listener.story.max_tasks is at most 30).
	maxStateChildren = 64
)

// taskIDPattern is a task of a plan: two capital letters and two digits.
var taskIDPattern = regexp.MustCompile(`^[A-Z]{2}[0-9]{2}$`)

// Phase is how far a ticket got in its cycle (specs/jira-listener/SPEC.md §9).
type Phase string

const (
	// PhaseClaiming is saved before the claiming transition is requested: the request may have
	// reached Jira even when it reports a failure.
	PhaseClaiming Phase = "claiming"
	// PhaseClaimed is a ticket the listener holds: moved to listener.transitions.start, or found
	// spent or an Epic in the queue and about to be commented and moved without a claim.
	PhaseClaimed Phase = "claimed"
	// PhaseRunning is saved before the child is started.
	PhaseRunning Phase = "running"
	// PhaseWatching is a ticket whose run opened a merge request and whose pipeline is waited for
	// (specs/pipeline-loop/SPEC.md §4): it holds no slot, and a fix run takes it back to running.
	PhaseWatching Phase = "watching"
	// PhaseReviewing is a ticket whose merge request is open and whose review threads are read
	// (specs/review-loop/SPEC.md §4): its outcome is written, it holds no slot, and a review run
	// takes it back to running.
	PhaseReviewing Phase = "reviewing"
	// PhaseChecking is a ticket whose merge request's pipeline is green and whose acceptance tests are
	// run against the deployed branch (specs/acceptance/SPEC.md §2.3): the check holds a slot of the
	// tests' service. A check cut off goes back to watching, and is run again.
	PhaseChecking Phase = "checking"
	// PhaseFinished is a cycle whose outcome has been written, or given up on.
	PhaseFinished Phase = "finished"
)

// Valid reports whether p is one of the phases.
func (p Phase) Valid() bool {
	switch p {
	case PhaseClaiming, PhaseClaimed, PhaseRunning, PhaseWatching, PhaseReviewing, PhaseChecking, PhaseFinished:
		return true
	}
	return false
}

// CanAdvance reports whether a ticket in phase p may move to phase to: the cycle goes claiming,
// claimed, running, finished; a claimed ticket that never ran may finish, and a finished one starts
// a new cycle when it is picked again. A claimed ticket whose merge request still waits for its
// pipeline goes on watching (specs/pipeline-loop PL06). A watching ticket with acceptance tests is
// checked after its green pipeline, and a check ends it, or goes back to watching when it was cut off.
func (p Phase) CanAdvance(to Phase) bool {
	switch p {
	case PhaseClaiming:
		return to == PhaseClaimed || to == PhaseFinished
	case PhaseClaimed:
		return to == PhaseRunning || to == PhaseFinished || to == PhaseWatching
	case PhaseRunning:
		return to == PhaseFinished || to == PhaseWatching || to == PhaseReviewing
	case PhaseWatching:
		return to == PhaseRunning || to == PhaseFinished || to == PhaseReviewing || to == PhaseChecking
	case PhaseChecking:
		return to == PhaseWatching || to == PhaseRunning || to == PhaseFinished || to == PhaseReviewing
	case PhaseReviewing:
		return to == PhaseRunning || to == PhaseWatching || to == PhaseFinished
	case PhaseFinished:
		return to == PhaseClaiming
	}
	return false
}

// Result is what a cycle came to: the transition that was decided for the ticket.
type Result string

const (
	ResultDone    Result = "done"
	ResultBlocked Result = "blocked"
	ResultFailed  Result = "failed"
	ResultRetry   Result = "retry"
	// ResultNone is a cycle that was interrupted: the ticket stays where it is.
	ResultNone Result = "none"
	// ResultSpent is a ticket whose attempts were used up: one comment and the failed transition.
	ResultSpent Result = "spent"
	// ResultPlanned is an Epic whose children were created: one comment, and no transition, the Epic
	// stays where the claim put it (specs/listener-story/SPEC.md §9).
	ResultPlanned Result = "planned"
)

// Valid reports whether r is a result a state may hold; "" is no result yet.
func (r Result) Valid() bool {
	switch r {
	case "", ResultDone, ResultBlocked, ResultFailed, ResultRetry, ResultNone, ResultSpent, ResultPlanned:
		return true
	}
	return false
}

// Values of Write.State.
const (
	// WriteIntent is saved before the request: it may have reached Jira, so it is never repeated.
	WriteIntent = "intent"
	// WriteDone is a request Jira answered.
	WriteDone = "done"
)

// Write is the record of one write to Jira. State is empty until the intent is saved, and ID, the
// comment's id, goes with WriteDone for a comment only.
type Write struct {
	State string `json:"state,omitempty"`
	ID    string `json:"id,omitempty"`
}

// Writes are the two writes of a cycle's outcome, and before them the comment that says the
// merge request's pipeline is waited for.
type Writes struct {
	Comment    Write `json:"comment,omitzero"`
	Transition Write `json:"transition,omitzero"`
	Watching   Write `json:"watching,omitzero"`
	// Written is the comment at the acceptance write step's end (specs/acceptance §6).
	Written Write `json:"written,omitzero"`
}

// ProgressWrite is the record of the creation of a progress comment. Intent is saved before the
// request; Comment, the id, takes its place once Jira answered. An Intent that stays is a comment
// that may exist: it is never posted again in the cycle. The edits of the comment are safe to
// repeat and leave no record.
type ProgressWrite struct {
	Comment string `json:"comment,omitempty"`
	Intent  bool   `json:"intent,omitempty"`
}

// MaxPipelineFixes is the most fix runs one merge request gets (listener.pipeline.max_fixes).
const MaxPipelineFixes = 5

// Watch is the merge request whose pipeline a ticket waits for (specs/pipeline-loop/SPEC.md §4).
type Watch struct {
	// Project and IID name the merge request; its URL is built from them, never stored.
	Project string `json:"project"`
	IID     int    `json:"iid"`
	// Since is when the wait for the current pipeline began: the run's end, or the last fix's.
	Since time.Time `json:"since"`
	// Fixes are the fix runs started for this merge request.
	Fixes int `json:"fixes,omitempty"`
	// Judged is the id of the pipeline the last fix run answered: the next one must be another.
	Judged int `json:"judged,omitempty"`
}

// MaxOwnComments bounds Entry.Comments.
const MaxOwnComments = 64

// MaxReviewRounds is the most review runs one merge request gets (listener.review.max_rounds).
const MaxReviewRounds = 10

// maxReviewNotes bounds the threads of one round and the notes written for it.
const maxReviewNotes = 64

// MaxNoteText bounds one note the listener writes to a merge request.
const MaxNoteText = 8 << 10

// ReviewWatch is the merge request whose threads a ticket answers (specs/review-loop/SPEC.md §4).
type ReviewWatch struct {
	Project string `json:"project"`
	IID     int    `json:"iid"`
	// Seen is the id of the newest note a round answered: only a newer one starts a run.
	Seen int `json:"seen,omitempty"`
	// Rounds are the review runs started for this merge request.
	Rounds int `json:"rounds,omitempty"`
	// Upto and Threads are the round in progress: the newest note it took and the threads it took.
	Upto    int      `json:"upto,omitempty"`
	Threads []string `json:"threads,omitempty"`
	// Notes are the notes of the last round, each with its intent saved before the request.
	Notes []NoteWrite `json:"notes,omitempty"`
}

// NoteWrite is one note to a merge request: a reply in Thread, or a new thread when it is "".
// State is "" until the intent is saved; a note with an intent is never sent again.
type NoteWrite struct {
	Thread string `json:"thread,omitempty"`
	Text   string `json:"text"`
	State  string `json:"state,omitempty"`
}

// Entry is what the listener keeps of one ticket.
type Entry struct {
	// Attempts are the finished runs of the ticket that count (SPEC §8); they survive a new cycle.
	Attempts int `json:"attempts"`
	// Retries are the infrastructure failures in a row, which set NextTryAt; a run that counts resets it.
	Retries int    `json:"retries,omitempty"`
	Service string `json:"service,omitempty"`
	// Status is the name of the status the claim moves the ticket to, or for a ticket finished before
	// any claim (spent, an Epic) the queue's status it was found in: where the ticket must still be
	// when the outcome is written (D13).
	Status string `json:"status,omitempty"`
	Phase  Phase  `json:"phase"`
	// StartedAt is when the child was about to start; the run is found by it when RunID is not known.
	StartedAt time.Time `json:"started_at,omitzero"`
	// Interrupted says the child ended because the listener was told to stop: its run is resumed on
	// restart whatever status run.json shows (a call cut off by the interrupt fails the run).
	Interrupted bool   `json:"interrupted,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	// RunDir is derived from Service and RunID (RunDir) and checked on load, never trusted as a path.
	RunDir string `json:"run_dir,omitempty"`
	// TicketHash is the sha256 of the ticket's text without its discussion when the run started: a
	// later cycle resumes that run only while the ticket still hashes the same.
	TicketHash string `json:"ticket_hash,omitempty"`
	Outcome    Result `json:"outcome,omitempty"`
	// Reason is the one-line cause of an outcome decided before any run (a service that could not be
	// found, a ticket too long): what the comment says.
	Reason string `json:"reason,omitempty"`
	Writes Writes `json:"writes,omitzero"`
	// Comments are the ids of the comments the listener wrote on the ticket without its marker
	// (listener.signature: false), the newest last, kept from cycle to cycle: how it tells them from
	// a person's written with the same account. At most MaxOwnComments.
	Comments []string `json:"comments,omitempty"`
	// Progress is the cycle's progress comment (listener.progress, specs/listener-ticket/SPEC.md
	// §1.2). A new cycle starts without it, and so does every entry an older state holds.
	Progress  ProgressWrite `json:"progress,omitzero"`
	NextTryAt time.Time     `json:"next_try_at,omitzero"`
	// FinishedAt is when the retention pass first saw the cycle finished, not when it ended: the
	// entry is forgotten listener.retention after it. A new cycle starts without it.
	FinishedAt time.Time `json:"finished_at,omitzero"`
	// Kind is KindPlan for an Epic that is planned (specs/listener-story/SPEC.md §9): its run fields
	// stay empty. "" is a ticket that runs, which is every entry an older state holds.
	Kind string `json:"kind,omitempty"`
	// PlanDir is the directory of the plan's artifacts, PlanDir(key, n), checked on load and never
	// trusted as a path.
	PlanDir string `json:"plan_dir,omitempty"`
	// Children and Links are the writes of a plan to Jira, each with its intent saved before the
	// request (specs/listener-story/SPEC.md §8.3): a creation or a link that may have reached Jira is
	// never made again.
	Children []Child     `json:"children,omitempty"`
	Links    []ChildLink `json:"links,omitempty"`
	// Pipeline is set from the moment the ticket starts watching its merge request's pipeline and
	// stays through its fix runs.
	Pipeline *Watch `json:"pipeline,omitempty"`
	// Review is set from the moment the ticket's outcome is written with its merge request open and
	// stays until the merge request is merged or closed.
	Review *ReviewWatch `json:"review,omitempty"`
	// Acceptance is the ticket's acceptance tests (specs/acceptance/SPEC.md §5): set at the claim of a
	// ticket that wants them, kept for the ticket's life. An older state has none.
	Acceptance *Acceptance `json:"acceptance,omitempty"`
}

// Child is the creation of one child issue: the plan's task, and the issue's key once Jira answered.
// Intent says the creation was requested and no answer is known: the issue may exist.
type Child struct {
	Task   string `json:"task"`
	Key    string `json:"key,omitempty"`
	Intent bool   `json:"intent,omitempty"`
}

// ChildLink is the link between two children: task Blocked waits for task Blocker. State is
// WriteIntent before the request and WriteDone after Jira answered.
type ChildLink struct {
	Blocked string `json:"blocked"`
	Blocker string `json:"blocker"`
	State   string `json:"state"`
}

// ChildKey is the key of the issue created for task, "" when there is none.
func (e Entry) ChildKey(task string) string {
	for _, c := range e.Children {
		if c.Task == task {
			return c.Key
		}
	}
	return ""
}

// CreatedKeys are the keys of the children created, in the order they were made.
func (e Entry) CreatedKeys() []string {
	var keys []string
	for _, c := range e.Children {
		if c.Key != "" {
			keys = append(keys, c.Key)
		}
	}
	return keys
}

// InDoubt is what a plan wrote that may have reached Jira without an answer: the tasks whose
// creation has an intent and no key, and the links with an intent.
func (e Entry) InDoubt() (tasks []string, links []Link) {
	for _, c := range e.Children {
		if c.Intent && c.Key == "" {
			tasks = append(tasks, c.Task)
		}
	}
	for _, l := range e.Links {
		if l.State == WriteIntent {
			links = append(links, Link{Blocked: l.Blocked, Blocker: l.Blocker})
		}
	}
	return tasks, links
}

// State is state.json: per ticket key, the Entry, and with listener.slack, per message that
// started a task, the SlackEntry (specs/slack-listener/SPEC.md §3.2). A state without Slack tasks
// has no "slack" key, as before.
type State struct {
	V       int                   `json:"v"`
	Tickets map[string]Entry      `json:"tickets"`
	Slack   map[string]SlackEntry `json:"slack,omitempty"`
}

// NewState is an empty state.
func NewState() State { return State{V: StateVersion, Tickets: map[string]Entry{}} }

var runIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidRunID reports whether s has the shape of a run id.
func ValidRunID(s string) bool { return runIDPattern.MatchString(s) }

// RunDir is the run directory of runID in the service's checkout, relative to the services
// directory, always with forward slashes.
func RunDir(service, runID string) string { return service + "/.orchestrator/runs/" + runID }

// Entry returns the entry of key and whether there is one.
func (s State) Entry(key string) (Entry, bool) {
	e, ok := s.Tickets[key]
	return e, ok
}

// Begin starts a new cycle for key: phase claiming, the attempts kept, everything else of the
// previous cycle forgotten. It is refused for a ticket whose cycle is not finished.
func (s *State) Begin(key string) error {
	e, ok := s.Tickets[key]
	if ok && !e.Phase.CanAdvance(PhaseClaiming) {
		return fmt.Errorf("%s is %s: its cycle is not finished", key, e.Phase)
	}
	s.Tickets[key] = Entry{Attempts: e.Attempts, Retries: e.Retries, Phase: PhaseClaiming, Comments: e.Comments}
	return nil
}

// Set replaces the entry of key with e, after checking the phase moved legally (or stayed).
func (s *State) Set(key string, e Entry) error {
	old, ok := s.Tickets[key]
	if ok && old.Phase != e.Phase && !old.Phase.CanAdvance(e.Phase) {
		return fmt.Errorf("%s cannot go from %s to %s", key, old.Phase, e.Phase)
	}
	s.Tickets[key] = e
	return nil
}

// Drop forgets key.
func (s *State) Drop(key string) { delete(s.Tickets, key) }

// Unfinished are the keys whose cycle is not finished, sorted.
func (s State) Unfinished() []string {
	var keys []string
	for k, e := range s.Tickets {
		if e.Phase != PhaseFinished {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

// Spent reports whether the ticket used up max attempts.
func (e Entry) Spent(max int) bool { return e.Attempts >= max }

// Waiting reports whether the ticket must not be picked yet: its NextTryAt is still ahead.
func (e Entry) Waiting(now time.Time) bool { return !e.NextTryAt.IsZero() && now.Before(e.NextTryAt) }

// Backoff is the wait after n failures in a row (n >= 1) when base is the poll interval: base,
// then doubling, at most an hour.
func Backoff(base time.Duration, n int) time.Duration {
	if base <= 0 {
		base = time.Minute
	}
	d := base
	for i := 1; i < n && d < time.Hour; i++ {
		d *= 2
	}
	return min(d, time.Hour)
}

// Validate checks a state read back from disk (SPEC §9).
func (s State) Validate() error {
	if s.V != StateVersion {
		return fmt.Errorf("v is %d, want %d", s.V, StateVersion)
	}
	if len(s.Tickets) > maxStateTickets {
		return fmt.Errorf("%d tickets, at most %d", len(s.Tickets), maxStateTickets)
	}
	for key, e := range s.Tickets {
		if !domain.ValidTicketKey(key) {
			return fmt.Errorf("%q is not an issue key", key)
		}
		if err := e.validate(); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if e.PlanDir != "" && !ValidPlanDir(key, e.PlanDir) {
			return fmt.Errorf("%s: plan_dir %q is not plans/%s.<n>", key, e.PlanDir, key)
		}
	}
	return s.validateSlack()
}

func (e Entry) validate() error {
	switch {
	case !e.Phase.Valid():
		return fmt.Errorf("phase %q is not claiming, claimed, running, watching, reviewing, checking or finished", e.Phase)
	case e.Attempts < 0 || e.Attempts > maxStateAttempts:
		return fmt.Errorf("attempts %d outside 0..%d", e.Attempts, maxStateAttempts)
	case e.Retries < 0 || e.Retries > maxStateRetries:
		return fmt.Errorf("retries %d outside 0..%d", e.Retries, maxStateRetries)
	case e.Service != "" && !ValidService(e.Service):
		return fmt.Errorf("service %q is not a service name", e.Service)
	case len(e.Status) > 255 || strings.ContainsFunc(e.Status, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return errors.New("status must be one line of at most 255 bytes")
	case len(e.Comments) > MaxOwnComments || slices.ContainsFunc(e.Comments, func(id string) bool {
		return id == "" || len(id) > 64 || strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r == 0x7f })
	}):
		return fmt.Errorf("comments must be at most %d ids", MaxOwnComments)
	case !e.Outcome.Valid():
		return fmt.Errorf("outcome %q is not done, blocked, failed, retry, none, spent or planned", e.Outcome)
	case len(e.Reason) > maxStateReason || strings.ContainsFunc(e.Reason, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return fmt.Errorf("reason must be one line of at most %d bytes", maxStateReason)
	case e.Interrupted && e.Phase != PhaseRunning:
		return errors.New("interrupted goes with a running ticket only")
	case e.Phase == PhaseRunning && e.Service == "":
		return errors.New("a running ticket needs its service")
	case e.Phase == PhaseWatching && (e.Pipeline == nil || e.Service == ""):
		return errors.New("a watching ticket needs its pipeline and its service")
	case e.Phase == PhaseReviewing && (e.Review == nil || e.Service == ""):
		return errors.New("a reviewing ticket needs its review and its service")
	case e.Phase == PhaseChecking && (e.Pipeline == nil || e.Service == "" || e.Acceptance == nil || e.Acceptance.Phase != AcceptanceChecking):
		return errors.New("a checking ticket needs its pipeline, its service and its acceptance tests to check")
	case (e.Pipeline != nil || e.Review != nil) && e.Kind == KindPlan:
		return errors.New("a plan has no pipeline and no review")
	case e.Phase == PhaseFinished && e.Outcome == "":
		return errors.New("a finished ticket needs an outcome")
	case (e.RunID == "") != (e.RunDir == ""):
		return errors.New("run_id and run_dir go together")
	case !e.NextTryAt.IsZero() && e.Outcome != ResultRetry:
		return errors.New("next_try_at goes with the outcome retry only")
	case e.Kind != "" && e.Kind != KindPlan:
		return fmt.Errorf("kind %q is not %s", e.Kind, KindPlan)
	case e.PlanDir != "" && e.Kind != KindPlan:
		return errors.New("plan_dir goes with kind plan only")
	case e.Kind == KindPlan && (e.Phase == PhaseRunning || e.Service != "" || e.RunID != ""):
		return errors.New("a plan has no run and no service")
	case (len(e.Children) > 0 || len(e.Links) > 0) && e.Kind != KindPlan:
		return errors.New("children and links go with kind plan only")
	case len(e.Children) > maxStateChildren || len(e.Links) > maxStateChildren:
		return fmt.Errorf("a plan has at most %d children and %d links", maxStateChildren, maxStateChildren)
	}
	for i, c := range e.Children {
		switch {
		case !taskIDPattern.MatchString(c.Task):
			return fmt.Errorf("children[%d]: task %q is not a task ID", i, c.Task)
		case c.Key != "" && !domain.ValidTicketKey(c.Key):
			return fmt.Errorf("children[%d]: key %q is not an issue key", i, c.Key)
		case c.Key == "" && !c.Intent:
			return fmt.Errorf("children[%d]: a child needs its key or its intent", i)
		case c.Key != "" && c.Intent:
			return fmt.Errorf("children[%d]: a child with a key has no intent", i)
		}
	}
	for i, l := range e.Links {
		switch {
		case !taskIDPattern.MatchString(l.Blocked) || !taskIDPattern.MatchString(l.Blocker) || l.Blocked == l.Blocker:
			return fmt.Errorf("links[%d]: %q and %q are not two task IDs", i, l.Blocked, l.Blocker)
		case l.State != WriteIntent && l.State != WriteDone:
			return fmt.Errorf("links[%d]: state %q is not intent or done", i, l.State)
		}
	}
	if e.RunID != "" {
		switch {
		case e.Service == "":
			return errors.New("a run needs its service")
		case !ValidRunID(e.RunID):
			return fmt.Errorf("run_id %q is not a run id", e.RunID)
		case e.RunDir != RunDir(e.Service, e.RunID):
			return fmt.Errorf("run_dir %q is not %q, which the service and the run id give", e.RunDir, RunDir(e.Service, e.RunID))
		}
	}
	if w := e.Pipeline; w != nil {
		switch {
		case w.Project == "" || len(w.Project) > 255 || strings.ContainsFunc(w.Project, func(r rune) bool { return r <= ' ' || r == 0x7f }):
			return errors.New("pipeline.project is not a project path")
		case w.IID <= 0 || w.Judged < 0 || w.Since.IsZero():
			return errors.New("pipeline needs iid and since")
		case w.Fixes < 0 || w.Fixes > MaxPipelineFixes:
			return fmt.Errorf("pipeline.fixes %d outside 0..%d", w.Fixes, MaxPipelineFixes)
		}
	}
	if w := e.Review; w != nil {
		switch {
		case w.Project == "" || len(w.Project) > 255 || strings.ContainsFunc(w.Project, func(r rune) bool { return r <= ' ' || r == 0x7f }):
			return errors.New("review.project is not a project path")
		case w.IID <= 0 || w.Seen < 0 || w.Upto < 0:
			return errors.New("review needs iid")
		case w.Rounds < 0 || w.Rounds > MaxReviewRounds:
			return fmt.Errorf("review.rounds %d outside 0..%d", w.Rounds, MaxReviewRounds)
		case len(w.Threads) > maxReviewNotes || len(w.Notes) > maxReviewNotes+1:
			return fmt.Errorf("review holds at most %d threads", maxReviewNotes)
		}
		for i, n := range w.Notes {
			switch {
			case n.Text == "" || len(n.Text) > MaxNoteText:
				return fmt.Errorf("review.notes[%d]: text is empty or over %d bytes", i, MaxNoteText)
			case n.State != "" && n.State != WriteIntent && n.State != WriteDone:
				return fmt.Errorf("review.notes[%d]: state %q is not intent or done", i, n.State)
			}
		}
		for i, id := range append(w.Threads[:len(w.Threads):len(w.Threads)], noteThreads(w.Notes)...) {
			if id == "" || len(id) > 64 || strings.Trim(id, "0123456789abcdef") != "" {
				return fmt.Errorf("review: thread %d has the id %q", i, id)
			}
		}
	}
	if a := e.Acceptance; a != nil {
		if e.Kind == KindPlan {
			return errors.New("a plan has no acceptance tests")
		}
		if err := a.validate(); err != nil {
			return fmt.Errorf("acceptance: %w", err)
		}
		if e.Service != "" && strings.EqualFold(e.Service, a.Service) {
			return errors.New("acceptance: the tests' service is the ticket's own service")
		}
	}
	if err := e.Progress.validate(); err != nil {
		return fmt.Errorf("progress: %w", err)
	}
	if e.Progress != (ProgressWrite{}) && e.Kind == KindPlan {
		return errors.New("a plan has no progress comment")
	}
	if err := e.Writes.Written.validate(true); err != nil {
		return fmt.Errorf("writes.written: %w", err)
	}
	if err := e.Writes.Watching.validate(true); err != nil {
		return fmt.Errorf("writes.watching: %w", err)
	}
	if err := e.Writes.Comment.validate(true); err != nil {
		return fmt.Errorf("writes.comment: %w", err)
	}
	if err := e.Writes.Transition.validate(false); err != nil {
		return fmt.Errorf("writes.transition: %w", err)
	}
	return nil
}

// noteThreads are the threads the notes reply in.
func noteThreads(notes []NoteWrite) []string {
	var out []string
	for _, n := range notes {
		if n.Thread != "" {
			out = append(out, n.Thread)
		}
	}
	return out
}

func (p ProgressWrite) validate() error {
	switch {
	case p.Comment != "" && p.Intent:
		return errors.New("a comment with an id has no intent")
	case len(p.Comment) > 20 || strings.Trim(p.Comment, "0123456789") != "":
		return fmt.Errorf("comment %q is not a number", p.Comment)
	}
	return nil
}

func (w Write) validate(comment bool) error {
	switch w.State {
	case "", WriteIntent:
		if w.ID != "" {
			return errors.New("an id goes with state done only")
		}
	case WriteDone:
		if (w.ID != "") != comment {
			return errors.New("an id goes with a done comment only")
		}
		if len(w.ID) > 20 || strings.Trim(w.ID, "0123456789") != "" {
			return fmt.Errorf("id %q is not a number", w.ID)
		}
	default:
		return fmt.Errorf("state %q is not intent or done", w.State)
	}
	return nil
}

// ParseState reads state.json strictly: one JSON object, no unknown key, nothing after it, and
// every field valid.
func ParseState(data []byte) (State, error) {
	var s State
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return State{}, fmt.Errorf("the listener state is not valid: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return State{}, errors.New("the listener state has data after its JSON object")
	}
	if s.Tickets == nil {
		s.Tickets = map[string]Entry{}
	}
	if err := s.Validate(); err != nil {
		return State{}, fmt.Errorf("the listener state is not valid: %w", err)
	}
	return s, nil
}

// Marshal is the bytes of state.json, validated first.
func (s State) Marshal() ([]byte, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
