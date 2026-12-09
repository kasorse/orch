package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Approve, listener.slack.mode: approve (specs/slack-listener/SPEC.md §6, §8, §11; the cases of
// feat/slackbridge's TestBridgeApproveBeforeRun): the first run is a plan, posted with Run and
// Cancel; only Run resumes it, Cancel ends the task, a second click and a click on an expired or
// finished task change nothing but the message, an outsider's click does nothing, the expiry removes
// the buttons, and a planned task outlives a restart.

// approveEnv is a listener with mode approve whose task waits planned.
type approveEnv struct {
	env    *listenEnv
	fake   *listenSlack
	conn   *websocket.Conn
	stderr *syncBuffer
	// stop stops the listener and returns what it returned.
	stop func() error
	// planID is the plan's run, prompt the message with its buttons.
	planID, prompt string
}

// startApproveListener starts a listener of env in the background, with its Socket Mode connection.
func startApproveListener(t *testing.T, env *listenEnv, fake *listenSlack) (*websocket.Conn, *syncBuffer, func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stderr := &syncBuffer{}
	wait := env.startListener(ctx, stderr)
	conn := fake.connection(t)
	return conn, stderr, func() error {
		cancel()
		return wait()
	}
}

// slackPlanned starts a listener with mode approve, sends the task's message and waits for its plan:
// the entry planned with its buttons' message, the run pending, nothing implemented.
func slackPlanned(t *testing.T) *approveEnv {
	t.Helper()
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.85, slack: true, slackMode: "approve"})
	conn, stderr, stop := startApproveListener(t, env, fake)
	fake.mention(t, conn, listenSlackUser, listenSlackTS, "<@"+listenSlackBot+"> "+listenTask)
	waitFor(t, "the plan with its buttons", func() bool {
		e, _ := env.slackTask(listenSlackKey)
		return e.Phase == "planned" && e.Prompt != nil && e.Prompt.TS != ""
	})
	e, _ := env.slackTask(listenSlackKey)
	if e.RunID == "" || e.ExpiresAt == "" || e.ApprovedBy != "" || e.Attempts != 1 || e.Outcome != "" {
		t.Fatalf("the planned entry = %+v, want its run, expires_at, attempt 1, no approval and no outcome", e)
	}
	runs := env.runs()
	if len(runs) != 1 || runs[0].ID != e.RunID || runs[0].Status != "pending" {
		t.Fatalf("runs = %+v, want the plan %s, pending\nstderr:\n%s", runs, e.RunID, stderr.String())
	}
	if slices.Contains(invocationsOrNone(env.invocationsLog), "implement") {
		t.Fatal("the plan ran implement before anyone pressed Run")
	}
	posts := fake.requests("chat.postMessage")
	if len(posts) != 1 {
		t.Fatalf("posts = %q, want the plan only", fake.posts())
	}
	plan := posts[0].form
	if plan.Get("channel") != listenSlackChannel || plan.Get("thread_ts") != listenSlackTS ||
		!strings.HasPrefix(plan.Get("text"), "*Plan* of run `"+e.RunID+"`:\nWorkflow: ") ||
		!strings.Contains(plan.Get("text"), "Press Run to start it or Cancel to drop it, until ") {
		t.Errorf("the plan's post = %v, want the plan in the task's thread", plan)
	}
	for _, want := range []string{`"orch_run"`, `"orch_cancel"`, `"` + listenSlackKey + `"`} {
		if !strings.Contains(plan.Get("blocks"), want) {
			t.Errorf("the plan's buttons %s lack %s", plan.Get("blocks"), want)
		}
	}
	if !strings.Contains(stderr.String(), "listen: "+listenSlackSlot+" planning in billing") {
		t.Errorf("stderr lacks the plan's start line:\n%s", stderr.String())
	}
	return &approveEnv{env: env, fake: fake, conn: conn, stderr: stderr, stop: stop, planID: e.RunID, prompt: e.Prompt.TS}
}

// updatesOf are the texts of the edits of the message ts, in order.
func (f *listenSlack) updatesOf(ts string) []string {
	var out []string
	for _, c := range f.requests("chat.update") {
		if c.form.Get("ts") == ts {
			out = append(out, c.form.Get("text"))
		}
	}
	return out
}

// Run resumes the planned run, the same one, in a slot: it delivers its merge request and the thread
// gets the progress and the outcome. The buttons are replaced by the approval; a second click is
// refused and starts nothing.
func TestListenSlackApprove_RunResumesThePlannedRun(t *testing.T) {
	a := slackPlanned(t)
	a.fake.click(t, a.conn, "orch_run", listenSlackUser, a.prompt, listenSlackKey)
	waitFor(t, "the outcome's reaction", func() bool { return slices.Contains(a.fake.reactions(), "white_check_mark") })

	approved := "Approved by <@" + listenSlackUser + ">; the run goes on."
	if got := a.fake.updatesOf(a.prompt); len(got) != 1 || got[0] != approved {
		t.Errorf("the edits of the plan = %q, want the approval", got)
	}
	// A second click on the same buttons: the task is finished, and nothing starts.
	a.fake.click(t, a.conn, "orch_run", listenSlackUser, a.prompt, listenSlackKey)
	waitFor(t, "the refusal of the second click", func() bool { return len(a.fake.updatesOf(a.prompt)) == 2 })
	if err := a.stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, a.stderr.String())
	}
	log := a.stderr.String()

	if got := a.fake.updatesOf(a.prompt); got[1] != "This task is finished: done." {
		t.Errorf("the second click's edit = %q, want the refusal", got[1])
	}
	runs := a.env.runs()
	if len(runs) != 1 || runs[0].ID != a.planID || runs[0].Status != "completed" || runs[0].MR == nil || runs[0].MR.State != "created" {
		t.Fatalf("runs = %+v, want the plan %s resumed to its merge request\nstderr:\n%s", runs, a.planID, log)
	}
	e, _ := a.env.slackTask(listenSlackKey)
	if e.Phase != "finished" || e.Outcome != "done" || e.ApprovedBy != listenSlackUser || e.RunID != a.planID || e.Attempts != 1 ||
		e.Writes.Outcome.TS == "" || e.Progress.TS == "" {
		t.Errorf("the Slack entry = %+v, want done by the approved plan, with its progress and outcome", e)
	}
	var outcomes int
	for _, p := range a.fake.posts() {
		if strings.HasPrefix(p, "*Done*: merge request <") {
			outcomes++
		}
	}
	if outcomes != 1 {
		t.Errorf("posts = %q, want one outcome", a.fake.posts())
	}
	for _, want := range []string{
		"listen: " + listenSlackSlot + " approved by " + listenSlackUser,
		"listen: " + listenSlackSlot + ": resuming its plan " + a.planID + ", approved by " + listenSlackUser,
		"listen: " + listenSlackSlot + ": a click on orch_run by " + listenSlackUser + " changes nothing: the task is finished (done)",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("stderr lacks %q:\n%s", want, log)
		}
	}
	if !slices.Contains(invocationsOrNone(a.env.invocationsLog), "implement") {
		t.Error("implement never ran after Run")
	}
}

// Cancel ends the task: the plan's run is never resumed, and the buttons say who cancelled it. A
// click by someone not in listener.slack.users before it does nothing, and Run after it is refused.
func TestListenSlackApprove_CancelEndsTheTaskAndNothingRuns(t *testing.T) {
	a := slackPlanned(t)
	// Handled in order: the outsider's click first.
	a.fake.click(t, a.conn, "orch_run", listenSlackOutsider, a.prompt, listenSlackKey)
	a.fake.click(t, a.conn, "orch_cancel", listenSlackUser, a.prompt, listenSlackKey)
	waitFor(t, "the cancellation", func() bool {
		e, _ := a.env.slackTask(listenSlackKey)
		return e.Phase == "finished" && len(a.fake.updatesOf(a.prompt)) == 1
	})
	cancelled := "Cancelled by <@" + listenSlackUser + ">."
	if got := a.fake.updatesOf(a.prompt); got[0] != cancelled {
		t.Errorf("the edit of the plan = %q, want the cancellation (and nothing for the outsider)", got)
	}
	a.fake.click(t, a.conn, "orch_run", listenSlackUser, a.prompt, listenSlackKey)
	waitFor(t, "the refusal of Run after Cancel", func() bool { return len(a.fake.updatesOf(a.prompt)) == 2 })
	// A turn of the loop that would start a queued task.
	time.Sleep(300 * time.Millisecond)
	if err := a.stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, a.stderr.String())
	}
	log := a.stderr.String()

	if got := a.fake.updatesOf(a.prompt); got[1] != "This task was cancelled." {
		t.Errorf("the edit of Run after Cancel = %q, want the refusal", got[1])
	}
	e, _ := a.env.slackTask(listenSlackKey)
	if e.Phase != "finished" || e.Outcome != "cancelled" || e.ApprovedBy != "" || e.RunID != a.planID {
		t.Errorf("the Slack entry = %+v, want cancelled with its plan", e)
	}
	if runs := a.env.runs(); len(runs) != 1 || runs[0].Status != "pending" {
		t.Errorf("runs = %+v, want the plan only, never resumed", runs)
	}
	if slices.Contains(invocationsOrNone(a.env.invocationsLog), "implement") {
		t.Error("a cancelled plan ran implement")
	}
	if posts := a.fake.posts(); len(posts) != 1 {
		t.Errorf("posts = %q, want the plan only", posts)
	}
	if !strings.Contains(log, "slack: a click by "+listenSlackOutsider+", who is not in listener.slack.users, is ignored") {
		t.Errorf("stderr lacks the outsider's line:\n%s", log)
	}
}

// A restart keeps a planned task (SPEC §8): the new listener neither plans again nor runs it, and Run
// pressed on the buttons the first listener posted resumes the plan.
func TestListenSlackApprove_ARestartKeepsAPlannedTask(t *testing.T) {
	a := slackPlanned(t)
	if err := a.stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, a.stderr.String())
	}

	conn, stderr, stop := startApproveListener(t, a.env, a.fake)
	time.Sleep(500 * time.Millisecond)
	if e, _ := a.env.slackTask(listenSlackKey); e.Phase != "planned" || e.RunID != a.planID {
		t.Fatalf("after the restart the entry = %+v, want planned on %s", e, a.planID)
	}
	if posts := a.fake.posts(); len(posts) != 1 {
		t.Fatalf("posts after the restart = %q, want the first plan only", posts)
	}
	a.fake.click(t, conn, "orch_run", listenSlackUser, a.prompt, listenSlackKey)
	waitFor(t, "the outcome's reaction", func() bool { return slices.Contains(a.fake.reactions(), "white_check_mark") })
	if err := stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	runs := a.env.runs()
	if len(runs) != 1 || runs[0].ID != a.planID || runs[0].Status != "completed" {
		t.Fatalf("runs = %+v, want the plan resumed after the restart\nstderr:\n%s", runs, stderr.String())
	}
	if e, _ := a.env.slackTask(listenSlackKey); e.Outcome != "done" || e.ApprovedBy != listenSlackUser {
		t.Errorf("the Slack entry = %+v, want done after Run", e)
	}
}

// A plan nobody decided by its expires_at ends expired at the next turn of the loop, its buttons
// replaced by the expiry's line; Run pressed after that is refused and starts nothing.
func TestListenSlackApprove_ExpiryRemovesTheButtons(t *testing.T) {
	a := slackPlanned(t)
	if err := a.stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, a.stderr.String())
	}
	// The plan's time ran out while the listener was down.
	setSlackExpiry(t, a.env, listenSlackKey, time.Now().Add(-time.Minute))

	conn, stderr, stop := startApproveListener(t, a.env, a.fake)
	waitFor(t, "the expiry", func() bool {
		e, _ := a.env.slackTask(listenSlackKey)
		return e.Phase == "finished" && len(a.fake.updatesOf(a.prompt)) == 1
	})
	if got := a.fake.updatesOf(a.prompt); got[0] != "Expired: nobody answered in time. Start a new message to run it again." {
		t.Errorf("the edit of the plan = %q, want the expiry's line", got)
	}
	a.fake.click(t, conn, "orch_run", listenSlackUser, a.prompt, listenSlackKey)
	waitFor(t, "the refusal of Run after the expiry", func() bool { return len(a.fake.updatesOf(a.prompt)) == 2 })
	time.Sleep(300 * time.Millisecond)
	if err := stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	if got := a.fake.updatesOf(a.prompt); got[1] != "This task expired: start a new message to run it again." {
		t.Errorf("the edit of Run after the expiry = %q, want the refusal", got[1])
	}
	e, _ := a.env.slackTask(listenSlackKey)
	if e.Phase != "finished" || e.Outcome != "expired" || e.ApprovedBy != "" {
		t.Errorf("the Slack entry = %+v, want expired", e)
	}
	if runs := a.env.runs(); len(runs) != 1 || runs[0].Status != "pending" {
		t.Errorf("runs = %+v, want the plan only, never resumed", runs)
	}
	if slices.Contains(invocationsOrNone(a.env.invocationsLog), "implement") {
		t.Error("an expired plan ran implement")
	}
	if !strings.Contains(stderr.String(), "listen: "+listenSlackSlot+" expired") {
		t.Errorf("stderr lacks the expiry's line:\n%s", stderr.String())
	}
}

// setSlackExpiry rewrites the expires_at of the Slack entry key in state.json, the listener stopped.
func setSlackExpiry(t *testing.T, env *listenEnv, key string, at time.Time) {
	t.Helper()
	path := filepath.Join(env.wd, ".orchestrator", "listener", "state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]json.RawMessage
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	var slack map[string]map[string]any
	if err := json.Unmarshal(st["slack"], &slack); err != nil {
		t.Fatal(err)
	}
	entry, ok := slack[key]
	if !ok {
		t.Fatalf("state.json has no Slack entry %s", key)
	}
	entry["expires_at"] = at.UTC().Format(time.RFC3339Nano)
	if st["slack"], err = json.Marshal(slack); err != nil {
		t.Fatal(err)
	}
	if data, err = json.Marshal(st); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
