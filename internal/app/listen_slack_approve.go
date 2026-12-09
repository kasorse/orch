package app

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/slack"
)

// Approve, listener.slack.mode: approve (specs/slack-listener/SPEC.md §6, §8; MVP.md §51.19), moved
// from feat/slackbridge's approve.go (866d272: plan, Decide), its in-memory pending map replaced by the
// entry's phases in the state. The first run of a task is a plan: runTask with ModePlan and the
// approval given by the caller, which stops after the decision, pending and resumable, and frees the
// slot. planSlack posts the plan with Run and Cancel and the entry waits planned until expires_at.
// onSlackAction takes a click: Run by a user of listener.slack.users queues the entry with
// approved_by, and slackPass resumes that run (--mode auto) in a slot; Cancel ends the entry
// cancelled. A second click, or one on a task already decided, expired or finished, changes nothing
// but the clicked message, which says so; a click by anyone else does nothing. expireSlack ends a
// plan nobody decided in time, expired, and removes its buttons. Only Run ever starts the planned run.

// slackApprove reports whether listener.slack.mode is approve: every new run of a Slack task is a plan.
func (r *listenRunner) slackApprove() bool {
	return r.lc != nil && r.lc.Slack != nil && r.lc.Slack.Mode == config.SlackModeApprove
}

// slackExpire is listener.slack.expire: how long a plan or a question waits.
func (r *listenRunner) slackExpire() time.Duration {
	if r.lc != nil && r.lc.Slack != nil && r.lc.Slack.Expire > 0 {
		return r.lc.Slack.Expire
	}
	return 24 * time.Hour
}

// slackPlanWaits reports whether run is a plan that stopped after its decision: pending, with its
// decision and workflow, no step run. Only a resume after Run continues it.
func slackPlanWaits(run *domain.Run) bool {
	return run != nil && run.Status == domain.RunPending && run.Decision != nil && run.Workflow != nil && len(run.Executions) == 0
}

// planSlack makes the Slack task key planned on its plan run (SPEC §6.2): the entry is saved planned,
// with the run and expires_at, before the plan is posted with Run and Cancel in the task's thread,
// then the message's ts is recorded. A plan whose post failed has no buttons: it waits for its expiry,
// as one whose post may have reached Slack does (it is never posted twice).
func (r *listenRunner) planSlack(key, dir string, run *domain.Run) error {
	runKey := slackRunKey(key)
	expires := r.now().UTC().Add(r.slackExpire())
	var e listener.SlackEntry
	if err := r.updateSlack(key, func(x *listener.SlackEntry) {
		x.Phase, x.Interrupted = listener.SlackPlanned, false
		x.RunID, x.RunDir = run.ID, listener.RunDir(x.Service, run.ID)
		x.ExpiresAt, x.ApprovedBy, x.Prompt = expires, "", nil
		e = *x
	}); err != nil {
		return err
	}
	r.mu.Lock()
	delete(r.slackRetry, key)
	r.mu.Unlock()
	r.logf("%s planned: run %s waits for Run or Cancel until %s", runKey, run.ID, expires.Format(time.RFC3339))
	if r.slack == nil || r.slackAuth.Load() {
		return nil
	}
	plan := r.slackPlanOf(key, dir, run)
	plan.ExpiresAt = expires
	ts, err := r.slack.PostButtons(r.bg, e.Channel, e.TS, listener.SlackPlanText(plan), slack.RunButton(key), slack.CancelButton(key))
	if err != nil {
		r.slackProblem(r.bg, key, "cannot post its plan; it waits for its expiry without buttons", err)
		return nil
	}
	if !listener.ValidSlackTS(ts) {
		r.logf("%s: Slack answered the plan's post with an unexpected ts; its buttons are not recorded", runKey)
		return nil
	}
	return r.updateSlack(key, func(x *listener.SlackEntry) {
		if x.Phase == listener.SlackPlanned && x.RunID == run.ID {
			x.Prompt = &listener.SlackPrompt{TS: ts}
		}
	})
}

// slackPlanOf is what the plan message shows (SPEC §6.2), read from the run and its decision.json: the
// workflow, the complexity, each stage's probability and threshold, and the decision's cost.
func (r *listenRunner) slackPlanOf(key, dir string, run *domain.Run) listener.SlackPlan {
	p := listener.SlackPlan{RunID: run.ID}
	if run.Workflow != nil {
		for _, s := range run.Workflow.Steps {
			p.Workflow = append(p.Workflow, s.Action)
		}
	}
	stages := []domain.StageOutcome(nil)
	if run.Decision != nil {
		p.Complexity = string(run.Decision.Complexity.Selected)
		stages = run.Decision.Stages.Stages
	}
	trace, _, err := persistence.NewStore(filepath.Join(dir, runsBaseDir)).LoadDecision(run.ID)
	if err != nil {
		r.logf("%s: cannot read the decision of run %s, the plan shows less: %s", slackRunKey(key), run.ID, firstLineOf(err.Error()))
	} else {
		if trace.Complexity.Selected != "" {
			p.Complexity = string(trace.Complexity.Selected)
		}
		if len(trace.Stages) > 0 {
			stages = trace.Stages
		}
		p.Cost = domain.ComputeOutcome(*run, &trace).DecisionOverhead.CostUSD
	}
	for _, s := range stages {
		ps := listener.SlackPlanStage{Stage: string(s.Stage), Enabled: s.Enabled}
		if s.Probability != nil {
			ps.Probability = *s.Probability
		}
		if s.Threshold != nil {
			ps.Threshold, ps.HasThreshold = *s.Threshold, true
		}
		p.Stages = append(p.Stages, ps)
	}
	return p
}

// onSlackAction takes a click on a button by a user of listener.slack.users (SPEC §6.3, §7.2), in the
// Socket Mode goroutine: it never starts a run. Run on a planned task's buttons queues it with
// approved_by and wakes the loop; Cancel ends it cancelled; Run anyway on the questions of a task that
// needs input queues it with override, a round taken, and wakes the loop. Anything else - a second
// click, a click on a task already decided, expired or finished, a button of another phase - starts
// nothing.
func (r *listenRunner) onSlackAction(ev slack.Event) {
	// The phase each button decides.
	var phase listener.SlackPhase
	switch ev.ActionID {
	case slack.ActionRun, slack.ActionCancel:
		phase = listener.SlackPlanned
	case slack.ActionForce:
		phase = listener.SlackNeedsInput
	default:
		r.logf("slack: a click on %s in %s is ignored", ev.ActionID, ev.Channel)
		return
	}
	key := ev.Value
	channel, ts, _ := strings.Cut(key, "/")
	if !listener.ValidSlackChannel(channel) || !listener.ValidSlackTS(ts) || channel != ev.Channel {
		r.logf("slack: a click in %s names no task of this channel; it is ignored", ev.Channel)
		return
	}
	runKey := slackRunKey(key)
	r.mu.Lock()
	e, ok := r.state.SlackEntry(key)
	if !ok {
		r.mu.Unlock()
		r.logf("slack: a click on %s, which is not a task (forgotten, or never one), is ignored", runKey)
		return
	}
	// The buttons of the plan or the questions the entry waits on: the recorded message, or any of this
	// task's while its ts is not recorded yet (the click came before the post's answer was saved).
	onPrompt := e.Prompt == nil || e.Prompt.TS == ev.TS
	if e.Phase != phase || !onPrompt {
		r.mu.Unlock()
		r.logf("%s: a click on %s by %s changes nothing: the task is %s", runKey, ev.ActionID, ev.User, slackPhaseWord(e))
		r.slackUpdate(key, ev.Channel, ev.TS, listener.SlackClickRefused(e))
		return
	}
	next, now := e, r.now().UTC()
	next.ExpiresAt = time.Time{}
	var text string
	switch ev.ActionID {
	case slack.ActionRun:
		next.Phase, next.QueuedAt, next.ApprovedBy = listener.SlackQueued, now, ev.User
		text = listener.SlackApproved(ev.User)
	case slack.ActionForce:
		// Run anyway (SPEC §7.2): the next attempt's task file carries clarify_override. It takes a
		// round, even the one after the last answer; with mode approve it plans again.
		next.Phase, next.QueuedAt, next.Override, next.ApprovedBy = listener.SlackQueued, now, ev.User, ""
		next.Rounds = min(e.Rounds+1, listener.MaxSlackRounds)
		text = listener.SlackForced(ev.User)
	default:
		next.Phase, next.Outcome, next.FinishedAt = listener.SlackFinished, listener.ResultCancelled, now
		next.Reason = "cancelled by " + ev.User
		text = listener.SlackCancelled(ev.User)
	}
	if err := r.state.SetSlack(key, next); err != nil {
		r.mu.Unlock()
		r.logf("%s: the click is not taken: %v", runKey, err)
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
	switch ev.ActionID {
	case slack.ActionRun:
		r.logf("%s approved by %s: run %s is resumed in a slot", runKey, ev.User, e.RunID)
	case slack.ActionForce:
		r.logf("%s: Run anyway by %s: the next run goes on with the open points of run %s", runKey, ev.User, e.RunID)
	default:
		r.logf("%s cancelled by %s; run %s stays as it was planned", runKey, ev.User, e.RunID)
	}
	r.slackUpdate(key, ev.Channel, ev.TS, text)
	if next.Phase == listener.SlackQueued {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

// slackPhaseWord is the entry's phase for a log line, with the outcome of a finished one.
func slackPhaseWord(e listener.SlackEntry) string {
	if e.Phase == listener.SlackFinished {
		return string(e.Phase) + " (" + string(e.Outcome) + ")"
	}
	return string(e.Phase)
}

// expireSlack ends the plans and questions nobody answered by their expires_at (SPEC §6.4, §7.1):
// finished expired, saved, then their buttons are replaced by the expiry's line. It runs at each turn of
// the loop; nothing is started.
func (r *listenRunner) expireSlack() {
	if r.slack == nil {
		return
	}
	type ended struct {
		key, channel string
		prompt       *listener.SlackPrompt
	}
	r.mu.Lock()
	now := r.now().UTC()
	var list []ended
	old := map[string]listener.SlackEntry{}
	for key, e := range r.state.Slack {
		if (e.Phase != listener.SlackPlanned && e.Phase != listener.SlackNeedsInput) || now.Before(e.ExpiresAt) {
			continue
		}
		next := e
		next.Phase, next.Outcome, next.FinishedAt = listener.SlackFinished, listener.ResultExpired, now
		next.Reason = "nobody answered in time"
		if e.Phase == listener.SlackPlanned {
			next.Reason = "nobody pressed Run or Cancel in time"
		}
		if err := r.state.SetSlack(key, next); err != nil {
			r.logf("%s: %v", slackRunKey(key), err)
			continue
		}
		old[key] = e
		list = append(list, ended{key: key, channel: e.Channel, prompt: e.Prompt})
	}
	if len(list) == 0 {
		r.mu.Unlock()
		return
	}
	if err := r.saveLocked(); err != nil {
		for key, e := range old {
			r.state.Slack[key] = e
		}
		r.mu.Unlock()
		r.fail(err)
		return
	}
	r.mu.Unlock()
	r.publish()
	for _, x := range list {
		r.logf("%s expired: nobody answered in time", slackRunKey(x.key))
		if x.prompt != nil {
			r.slackUpdate(x.key, x.channel, x.prompt.TS, listener.SlackExpired())
		}
	}
}

// slackUpdate replaces the message ts in channel (the one with the buttons) by text, without buttons;
// a failure is a log line. An edit is safe to repeat.
func (r *listenRunner) slackUpdate(key, channel, ts, text string) {
	if r.slack == nil || r.slackAuth.Load() {
		return
	}
	if err := r.slack.Update(r.bg, channel, ts, text); err != nil {
		r.slackProblem(r.bg, key, "cannot update the message with the buttons", err)
	}
}
