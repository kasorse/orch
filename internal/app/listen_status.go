package app

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"sort"
	"time"

	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
)

// The states of ListenStatus.State.
const (
	// listenIdle: a slot is free and the loop polls every poll_interval.
	listenIdle = "idle"
	// listenBusy: every slot is taken (or an Epic is planned), so nothing is polled until a run ends.
	listenBusy = "busy"
	// listenBackoff: the last poll failed; the next one waits up to an hour.
	listenBackoff = "backoff"
	// listenStopped: the loop ended; nothing more is published.
	listenStopped = "stopped"
)

// heartbeatFile is the status as a file in the listener's home, for a probe that cannot be a callback.
const heartbeatFile = "heartbeat.json"

// ListenStatus is what the listener is doing at At (MVP.md §51.9). It is published, to
// heartbeat.json and to the callback of WithListenStatus, at every poll, when a run starts or ends,
// and at least every poll_interval while the loop waits for a slot: while the loop is alive At is
// never older than an hour (the longest poll_interval and the longest backoff). It is a record for
// the operator's probe and metrics; the listener reads none of it back.
type ListenStatus struct {
	At    time.Time `json:"at"`
	State string    `json:"state"`
	// PollInterval is listener.poll_interval, for the host that judges how old At may be.
	PollInterval time.Duration `json:"-"`
	// LastPoll is the last search of Jira, LastPollOK the last one that answered; PollError is the
	// first line of the last failure, empty after a poll that answered.
	LastPoll   time.Time `json:"last_poll,omitzero"`
	LastPollOK time.Time `json:"last_poll_ok,omitzero"`
	PollError  string    `json:"poll_error,omitempty"`
	// Slots is listener.max_parallel; Running are the tickets in a slot, sorted.
	Slots   int      `json:"slots"`
	Running []string `json:"running"`
	// Watching are the tickets that wait for their merge request's pipeline (listener.pipeline),
	// sorted; they hold no slot.
	Watching []string `json:"watching,omitempty"`
	// Reviewing are the tickets whose merge request's threads are read (listener.review), sorted;
	// they hold no slot.
	Reviewing []string `json:"reviewing,omitempty"`
	// Checking are the tickets whose acceptance tests are run against their deployed merge request
	// (specs/acceptance/SPEC.md §2.3), sorted; each holds a slot of its tests' service, so it is in
	// Running too.
	Checking []string `json:"checking,omitempty"`
	// Outcomes counts, by outcome (done, blocked, failed, retry, none, spent, planned), the runs and
	// plans that ended in a slot since this listener started, a Slack task's included.
	Outcomes map[string]int `json:"outcomes,omitempty"`
	// Slack counts the Slack tasks not finished by phase (queued, running, planned, needs_input), with
	// listener.slack (specs/slack-listener/SPEC.md §4); a Slack task in a slot is also in Running, as
	// slack:<channel>/<ts>.
	Slack map[string]int `json:"slack,omitempty"`
}

// statusKey carries the status callback in a context (WithListenStatus).
type statusKey struct{}

// WithListenStatus returns a context for Run in which `jira listen` calls f with every status it
// publishes, one call at a time. Like WithDir it is no flag, and only the public package sets it.
func WithListenStatus(ctx context.Context, f func(ListenStatus)) context.Context {
	return context.WithValue(ctx, statusKey{}, f)
}

func listenStatusFunc(ctx context.Context) func(ListenStatus) {
	f, _ := ctx.Value(statusKey{}).(func(ListenStatus))
	return f
}

// polled records a poll's result for the status.
func (r *listenRunner) polled(err error) {
	r.mu.Lock()
	r.lastPoll = r.now()
	if err == nil {
		r.lastPollOK, r.pollErr = r.lastPoll, ""
	} else {
		r.pollErr = firstLineOf(err.Error())
	}
	r.mu.Unlock()
}

// ended counts the outcome of the cycle that just left its slot; the caller holds mu.
func (r *listenRunner) endedLocked(key string) {
	if skey, ok := slackKeyOf(key); ok {
		if e, ok := r.state.Slack[skey]; ok && e.Phase == listener.SlackFinished && e.Outcome != "" {
			r.countLocked(e.Outcome)
		}
		return
	}
	if e, ok := r.state.Tickets[key]; ok && e.Phase == listener.PhaseFinished && e.Outcome != "" && e.Review == nil {
		r.countLocked(e.Outcome)
	}
}

// countLocked counts one outcome. A ticket that goes on reviewing is counted when its outcome is
// written (write), not when its merge request is merged.
func (r *listenRunner) countLocked(o listener.Result) {
	if r.outcomes == nil {
		r.outcomes = map[string]int{}
	}
	r.outcomes[string(o)]++
}

// publish writes the status to heartbeat.json and hands it to the callback. A failure to write is
// logged once; a panic of the callback is the host's bug and is kept out of the loop.
func (r *listenRunner) publish() {
	if r.heartbeat == "" && r.onStatus == nil {
		return
	}
	r.statusMu.Lock()
	defer r.statusMu.Unlock()

	r.mu.Lock()
	s := ListenStatus{
		At: r.now(), PollInterval: r.lc.PollInterval, LastPoll: r.lastPoll, LastPollOK: r.lastPollOK,
		PollError: r.pollErr, Slots: r.maxRuns(), Running: make([]string, 0, len(r.runs)), Outcomes: maps.Clone(r.outcomes),
	}
	for key := range r.runs {
		s.Running = append(s.Running, key)
	}
	for key, e := range r.state.Tickets {
		switch e.Phase {
		case listener.PhaseWatching:
			s.Watching = append(s.Watching, key)
		case listener.PhaseReviewing:
			s.Reviewing = append(s.Reviewing, key)
		case listener.PhaseChecking:
			s.Checking = append(s.Checking, key)
		}
	}
	for _, e := range r.state.Slack {
		if e.Phase == listener.SlackFinished {
			continue
		}
		if s.Slack == nil {
			s.Slack = map[string]int{}
		}
		s.Slack[string(e.Phase)]++
	}
	switch {
	case r.stopped:
		s.State = listenStopped
	case r.pollErr != "":
		s.State = listenBackoff
	case r.planning != "" || len(r.runs) >= r.maxRuns():
		s.State = listenBusy
	default:
		s.State = listenIdle
	}
	r.mu.Unlock()
	sort.Strings(s.Running)
	sort.Strings(s.Watching)
	sort.Strings(s.Reviewing)
	sort.Strings(s.Checking)

	if r.heartbeat != "" {
		data, err := json.MarshalIndent(s, "", "  ")
		if err == nil {
			err = persistence.ReplaceFile(r.heartbeat, append(data, '\n'))
		}
		if err != nil && !r.heartbeatFailed {
			r.heartbeatFailed = true
			r.logf("cannot write %s: %s", filepath.Base(r.heartbeat), firstLineOf(err.Error()))
		}
	}
	if r.onStatus != nil {
		func() {
			defer func() {
				if p := recover(); p != nil {
					r.logf("the status callback panicked: %v", p)
				}
			}()
			r.onStatus(s)
		}()
	}
}
