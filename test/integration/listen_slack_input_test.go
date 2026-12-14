package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The task needs more detail (specs/slack-listener/SPEC.md §7, §8, §11; the cases of
// feat/slackbridge's TestNeedsInputReplyAndForce): a run that stops for input posts its open points
// with Run anyway and the task waits needs_input; a reply in the thread runs it again with the answer,
// Run anyway runs it with its clarification overridden, and with mode approve both plan again. The
// end-to-end scenario: a message, a question, a reply, a plan, Run, a merge request in the thread.

// listenSlackReplyTS is a reply in the task's thread.
const listenSlackReplyTS = "1765270100.000200"

// reply sends an app_mention of the bot by user, the message ts, in the thread of the message thread.
func (f *listenSlack) reply(t *testing.T, conn *websocket.Conn, user, ts, thread, text string) {
	t.Helper()
	event, _ := json.Marshal(map[string]string{
		"type": "app_mention", "user": user, "text": text, "ts": ts, "thread_ts": thread, "channel": listenSlackChannel, "event_ts": ts,
	})
	id := f.nextEnvelope()
	msg := fmt.Sprintf(`{"envelope_id":%q,"type":"events_api","accepts_response_payload":false,"retry_attempt":0,"retry_reason":"",`+
		`"payload":{"token":"x","team_id":"T0123456789","api_app_id":"A1","type":"event_callback","event_id":"Ev%s","event_time":1,"event":%s}}`,
		id, id, event)
	if err := f.write(conn, msg); err != nil {
		t.Fatal(err)
	}
}

// buttonPosts are the posts with the button actionID, in order.
func (f *listenSlack) buttonPosts(actionID string) []slackCall {
	var out []slackCall
	for _, c := range f.requests("chat.postMessage") {
		if strings.Contains(c.form.Get("blocks"), `"`+actionID+`"`) {
			out = append(out, c)
		}
	}
	return out
}

// reactedTo reports whether the message ts got the reaction name.
func (f *listenSlack) reactedTo(ts, name string) bool {
	return slices.ContainsFunc(f.requests("reactions.add"), func(c slackCall) bool {
		return c.form.Get("timestamp") == ts && c.form.Get("name") == name
	})
}

// slackNeedsInput sends the task's message to a listener of env and waits for its questions: the
// entry needs_input with the message that has Run anyway, the run stopped "task needs input". It
// returns the questions' message.
func slackNeedsInput(t *testing.T, env *listenEnv, fake *listenSlack, conn *websocket.Conn, stderr *syncBuffer) string {
	t.Helper()
	fake.mention(t, conn, listenSlackUser, listenSlackTS, "<@"+listenSlackBot+"> "+listenTask)
	deadline := time.Now().Add(30 * time.Second)
	for {
		e, _ := env.slackTask(listenSlackKey)
		if e.Phase == "needs_input" && e.Prompt != nil && e.Prompt.TS != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the questions with Run anyway: the entry = %+v, runs %+v, invocations %v, posts %q\nstderr:\n%s",
				e, env.runs(), invocationsOrNone(env.invocationsLog), fake.posts(), stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	e, _ := env.slackTask(listenSlackKey)
	runs := env.runs()
	if len(runs) != 1 || runs[0].ID != e.RunID || runs[0].Status != "stopped" || runs[0].FailureReason != "task needs input" {
		t.Fatalf("runs = %+v, want one stopped for input\nstderr:\n%s", runs, stderr.String())
	}
	if e.ExpiresAt == "" || e.Attempts != 1 || e.Rounds != 0 || e.Outcome != "" || e.Override != "" {
		t.Fatalf("the entry = %+v, want needs_input after one attempt, with expires_at", e)
	}
	questions := fake.buttonPosts("orch_force")
	if len(questions) != 1 {
		t.Fatalf("posts = %q, want the questions once", fake.posts())
	}
	q := questions[0].form
	if q.Get("thread_ts") != listenSlackTS || !strings.Contains(q.Get("blocks"), `"`+listenSlackKey+`"`) {
		t.Errorf("the questions' post = %v, want them in the task's thread, the button naming the task", q)
	}
	for _, want := range []string{
		"The task is not clear enough to start. Open points:\n1. Which locale is the date in?",
		"Assumed, confirm or correct:",
		"Answer in this thread (answer 1 of 3), or press Run anyway to run it with the assumptions.",
		"Run `" + e.RunID + "`.",
	} {
		if !strings.Contains(q.Get("text"), want) {
			t.Errorf("the questions lack %q:\n%s", want, q.Get("text"))
		}
	}
	if !strings.Contains(stderr.String(), "listen: "+listenSlackSlot+" needs input: run "+e.RunID) {
		t.Errorf("stderr lacks the needs-input line:\n%s", stderr.String())
	}
	return e.Prompt.TS
}

// slackTaskFile is the listener's task file of the Slack task's attempt.
func (e *listenEnv) slackTaskFile(t *testing.T, attempt int) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.wd, ".orchestrator", "listener", "tasks",
		fmt.Sprintf("slack-%s-%s.%d.json", listenSlackChannel, listenSlackTS, attempt)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The answer in the thread: the reply is added under "Answer in the thread:", the next attempt is a
// new run of that text, and it delivers. The reply gets :eyes:, the questions' button is replaced by
// who answered, and Slack delivering the reply again adds nothing.
func TestListenSlackNeedsInput_AReplyRunsAgainWithTheAnswer(t *testing.T) {
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.42, rechecks: []float64{0.55, 0.9}, slack: true})
	conn, stderr, stop := startApproveListener(t, env, fake)
	prompt := slackNeedsInput(t, env, fake, conn, stderr)

	answer := "The date is ISO 8601, in UTC &amp; <https://example.com/iso|the norm>."
	fake.reply(t, conn, listenSlackUser, listenSlackReplyTS, listenSlackTS, "<@"+listenSlackBot+"> "+answer)
	waitFor(t, "the outcome's reaction", func() bool { return fake.reactedTo(listenSlackTS, "white_check_mark") })
	// The same reply delivered again, the task finished: nothing.
	fake.reply(t, conn, listenSlackUser, listenSlackReplyTS, listenSlackTS, "<@"+listenSlackBot+"> "+answer)
	if err := stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	log := stderr.String()

	runs := env.runs()
	if len(runs) != 2 || runs[1].Status != "completed" || runs[1].MR == nil || runs[1].MR.State != "created" {
		t.Fatalf("runs = %+v, want the stopped one and a new one with its merge request\nstderr:\n%s", runs, log)
	}
	wantText := listenTask + "\n\nAnswer in the thread:\nThe date is ISO 8601, in UTC & https://example.com/iso."
	if runs[1].Task.Description != wantText {
		t.Errorf("the second run's task = %q, want %q", runs[1].Task.Description, wantText)
	}
	if runs[0].Task.Description != listenTask {
		t.Errorf("the first run's task = %q, want the message alone", runs[0].Task.Description)
	}
	e, _ := env.slackTask(listenSlackKey)
	if e.Phase != "finished" || e.Outcome != "done" || e.Attempts != 2 || e.Rounds != 1 || e.ReplyTS != listenSlackReplyTS ||
		e.RunID != runs[1].ID || e.Override != "" {
		t.Errorf("the Slack entry = %+v, want done by the second run after one answer", e)
	}
	if got := fake.updatesOf(prompt); len(got) != 1 || got[0] != "Answered by <@"+listenSlackUser+"> (answer 1 of 3): the task runs again with the answer." {
		t.Errorf("the edits of the questions = %q, want who answered", got)
	}
	if !fake.reactedTo(listenSlackReplyTS, "eyes") {
		t.Errorf("the reply got no :eyes:; reactions %v", fake.reactions())
	}
	if task := env.slackTaskFile(t, 2); strings.Contains(task, "clarify_override") || !strings.Contains(task, "Answer in the thread:") {
		t.Errorf("the second task file = %s, want the answer and no override", task)
	}
	var outcomes int
	for _, p := range fake.posts() {
		if strings.HasPrefix(p, "*Done*: merge request <") {
			outcomes++
		}
	}
	if outcomes != 1 || len(fake.buttonPosts("orch_force")) != 1 {
		t.Errorf("posts = %q, want the questions and one outcome", fake.posts())
	}
	if !strings.Contains(log, "listen: "+listenSlackSlot+": answer 1 of 3 by "+listenSlackUser+" in its thread") {
		t.Errorf("stderr lacks the answer's line:\n%s", log)
	}
	if strings.Count(log, "answer 1 of 3 by") != 1 {
		t.Errorf("the reply was taken more than once:\n%s", log)
	}
}

// Run anyway: the task waiting needs_input outlives a restart (SPEC §8); an outsider's click does
// nothing; Run anyway runs a new attempt whose task file carries clarify_override, and that run's
// task.clarification is overridden by the user instead of stopping again. A second click is refused.
func TestListenSlackNeedsInput_RunAnywayRunsWithTheClarificationOverridden(t *testing.T) {
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.42, rechecks: []float64{0.55, 0.55}, slack: true})
	conn, stderr, stop := startApproveListener(t, env, fake)
	prompt := slackNeedsInput(t, env, fake, conn, stderr)
	if err := stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	first := env.runs()[0].ID

	conn, stderr, stop = startApproveListener(t, env, fake)
	fake.click(t, conn, "orch_force", listenSlackOutsider, prompt, listenSlackKey)
	fake.click(t, conn, "orch_force", listenSlackUser, prompt, listenSlackKey)
	waitFor(t, "the outcome's reaction", func() bool { return fake.reactedTo(listenSlackTS, "white_check_mark") })
	fake.click(t, conn, "orch_force", listenSlackUser, prompt, listenSlackKey)
	waitFor(t, "the refusal of the second click", func() bool { return len(fake.updatesOf(prompt)) == 2 })
	if err := stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	log := stderr.String()

	runs := env.runs()
	if len(runs) != 2 || runs[0].ID != first || runs[1].Status != "completed" || runs[1].MR == nil || runs[1].MR.State != "created" {
		t.Fatalf("runs = %+v, want the stopped one and an overridden one with its merge request\nstderr:\n%s", runs, log)
	}
	if runs[1].Task.Description != listenTask {
		t.Errorf("the overridden run's task = %q, want the message as it was", runs[1].Task.Description)
	}
	c := slackRunOf(t, env.svc, runs[1].ID).Task.Clarification
	if c == nil || c.Status != "overridden" || c.OverriddenBy != "slack:"+listenSlackUser {
		t.Errorf("task.clarification = %+v, want overridden by slack:%s", c, listenSlackUser)
	}
	if c := slackRunOf(t, env.svc, first).Task.Clarification; c == nil || c.Status != "unclear" || c.OverriddenBy != "" {
		t.Errorf("the first run's task.clarification = %+v, want unclear", c)
	}
	if task := env.slackTaskFile(t, 2); !strings.Contains(task, `"clarify_override":"`+listenSlackUser+`"`) {
		t.Errorf("the second task file = %s, want clarify_override", task)
	}
	if task := env.slackTaskFile(t, 1); strings.Contains(task, "clarify_override") {
		t.Errorf("the first task file = %s, want no override", task)
	}
	e, _ := env.slackTask(listenSlackKey)
	if e.Phase != "finished" || e.Outcome != "done" || e.Override != listenSlackUser || e.Rounds != 1 || e.Attempts != 2 || e.RunID != runs[1].ID {
		t.Errorf("the Slack entry = %+v, want done by the overridden run", e)
	}
	got := fake.updatesOf(prompt)
	if len(got) != 2 || got[0] != "Run anyway by <@"+listenSlackUser+">: the next run goes on with the open points as they are." ||
		got[1] != "This task is finished: done." {
		t.Errorf("the edits of the questions = %q, want Run anyway, then the refusal (nothing for the outsider)", got)
	}
	for _, want := range []string{
		"slack: a click by " + listenSlackOutsider + ", who is not in listener.slack.users, is ignored",
		"listen: " + listenSlackSlot + ": Run anyway by " + listenSlackUser,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("stderr lacks %q:\n%s", want, log)
		}
	}
	if len(fake.buttonPosts("orch_force")) != 1 {
		t.Errorf("posts = %q, want the questions once, across the restart", fake.posts())
	}
}

// With mode approve, Run anyway plans again: the override does not skip the approval. The new plan
// waits for Run, and the run Run resumes has its clarification overridden.
func TestListenSlackNeedsInput_RunAnywayPlansAgainWithApprove(t *testing.T) {
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.42, rechecks: []float64{0.55, 0.55}, slack: true, slackMode: "approve"})
	conn, stderr, stop := startApproveListener(t, env, fake)
	prompt := slackNeedsInput(t, env, fake, conn, stderr)

	fake.click(t, conn, "orch_force", listenSlackUser, prompt, listenSlackKey)
	waitFor(t, "the new plan with its buttons", func() bool {
		e, _ := env.slackTask(listenSlackKey)
		return e.Phase == "planned" && e.Prompt != nil && e.Prompt.TS != prompt
	})
	planned, _ := env.slackTask(listenSlackKey)
	if slices.Contains(invocationsOrNone(env.invocationsLog), "implement") {
		t.Fatal("Run anyway ran implement before anyone pressed Run")
	}
	if runs := env.runs(); len(runs) != 2 || runs[1].ID != planned.RunID || runs[1].Status != "pending" {
		t.Fatalf("runs = %+v, want the new plan pending\nstderr:\n%s", runs, stderr.String())
	}
	fake.click(t, conn, "orch_run", listenSlackUser, planned.Prompt.TS, listenSlackKey)
	waitFor(t, "the outcome's reaction", func() bool { return fake.reactedTo(listenSlackTS, "white_check_mark") })
	if err := stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}

	runs := env.runs()
	if len(runs) != 2 || runs[1].ID != planned.RunID || runs[1].Status != "completed" || runs[1].MR == nil {
		t.Fatalf("runs = %+v, want the plan resumed to its merge request\nstderr:\n%s", runs, stderr.String())
	}
	if c := slackRunOf(t, env.svc, runs[1].ID).Task.Clarification; c == nil || c.Status != "overridden" || c.OverriddenBy != "slack:"+listenSlackUser {
		t.Errorf("task.clarification = %+v, want overridden", c)
	}
	e, _ := env.slackTask(listenSlackKey)
	if e.Outcome != "done" || e.Override != listenSlackUser || e.ApprovedBy != listenSlackUser || e.Attempts != 2 {
		t.Errorf("the Slack entry = %+v, want done, overridden and approved", e)
	}
}

// The whole feature end to end, mode approve: a message, its questions, a reply in the thread, a new
// plan with the answer, Run, and the merge request in the thread. Nothing is implemented before Run,
// and Jira gets nothing.
func TestListenSlack_EndToEndAMessageAQuestionAReplyAPlanRunAndAMergeRequest(t *testing.T) {
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.42, rechecks: []float64{0.55, 0.9}, slack: true, slackMode: "approve"})
	conn, stderr, stop := startApproveListener(t, env, fake)
	questions := slackNeedsInput(t, env, fake, conn, stderr)

	fake.reply(t, conn, listenSlackUser, listenSlackReplyTS, listenSlackTS, "<@"+listenSlackBot+"> The date is ISO 8601, in UTC.")
	waitFor(t, "the plan with the answer", func() bool {
		e, _ := env.slackTask(listenSlackKey)
		return e.Phase == "planned" && e.Prompt != nil && e.Prompt.TS != questions
	})
	planned, _ := env.slackTask(listenSlackKey)
	if slices.Contains(invocationsOrNone(env.invocationsLog), "implement") {
		t.Fatal("the plan ran implement before anyone pressed Run")
	}
	plans := fake.buttonPosts("orch_run")
	if len(plans) != 1 || plans[0].form.Get("thread_ts") != listenSlackTS ||
		!strings.HasPrefix(plans[0].form.Get("text"), "*Plan* of run `"+planned.RunID+"`:") {
		t.Fatalf("the plans posted = %+v, want one, of run %s", plans, planned.RunID)
	}

	fake.click(t, conn, "orch_run", listenSlackUser, planned.Prompt.TS, listenSlackKey)
	waitFor(t, "the outcome's reaction", func() bool { return fake.reactedTo(listenSlackTS, "white_check_mark") })
	if err := stop(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	log := stderr.String()

	runs := env.runs()
	if len(runs) != 2 || runs[0].FailureReason != "task needs input" || runs[1].ID != planned.RunID ||
		runs[1].Status != "completed" || runs[1].MR == nil || runs[1].MR.State != "created" {
		t.Fatalf("runs = %+v, want the questions' run and the approved plan with its merge request\nstderr:\n%s", runs, log)
	}
	if !strings.HasSuffix(runs[1].Task.Description, "\n\nAnswer in the thread:\nThe date is ISO 8601, in UTC.") {
		t.Errorf("the planned run's task = %q, want the answer", runs[1].Task.Description)
	}
	if c := slackRunOf(t, env.svc, runs[1].ID).Task.Clarification; c != nil && c.Status != "clear" {
		t.Errorf("task.clarification = %+v, want clear after the answer", c)
	}
	e, _ := env.slackTask(listenSlackKey)
	if e.Phase != "finished" || e.Outcome != "done" || e.Attempts != 2 || e.Rounds != 1 || e.ApprovedBy != listenSlackUser || e.Override != "" {
		t.Errorf("the Slack entry = %+v, want done after one answer and Run", e)
	}

	// The thread, in order: the questions, the plan, the progress, the outcome with the merge request.
	posts := fake.posts()
	order := []string{"The task is not clear enough to start.", "*Plan* of run `" + planned.RunID + "`:", "In progress: run `" + planned.RunID + "`",
		"*Done*: merge request <"}
	at := 0
	for _, p := range posts {
		if at < len(order) && strings.HasPrefix(p, order[at]) {
			at++
		}
	}
	if at != len(order) {
		t.Errorf("posts = %q, want in order the questions, the plan, the progress and the outcome", posts)
	}
	if url := runs[1].MR.URL; url != "" && !slices.ContainsFunc(posts, func(p string) bool {
		return strings.HasPrefix(p, "*Done*: merge request <"+url+">")
	}) {
		t.Errorf("posts = %q, want the outcome with the merge request %s", posts, url)
	}
	for _, c := range fake.requests("chat.postMessage") {
		if c.form.Get("thread_ts") != listenSlackTS {
			t.Errorf("a post outside the task's thread: %v", c.form)
		}
	}
	if got := fake.updatesOf(questions); len(got) != 1 || !strings.HasPrefix(got[0], "Answered by <@"+listenSlackUser+">") {
		t.Errorf("the edits of the questions = %q, want who answered", got)
	}
	if got := fake.updatesOf(planned.Prompt.TS); len(got) != 1 || got[0] != "Approved by <@"+listenSlackUser+">; the run goes on." {
		t.Errorf("the edits of the plan = %q, want the approval", got)
	}
	if w := env.jira.writes(); len(w) != 0 {
		t.Errorf("Jira writes = %+v, want none for a Slack task", w)
	}
}
