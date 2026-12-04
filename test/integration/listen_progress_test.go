package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The progress comment (specs/listener-ticket/SPEC.md §1, MVP.md §51.17): with listener.progress a
// ticket's run keeps one comment on the ticket up to date, edits it once more when it ends, and the
// outcome's comment follows as before.

const progressPrefix = "[orchestrator] In progress: run "

// commentWrite is a POST or a PUT of one of the ticket's comments, with its index among all the
// listener's writes.
type commentWrite struct {
	index        int
	method, path string
	body         string
}

func commentWrites(env *listenEnv, key string) []commentWrite {
	var out []commentWrite
	for i, w := range env.jira.writes() {
		if strings.HasPrefix(w.Path, "/rest/api/2/issue/"+key+"/comment") {
			out = append(out, commentWrite{index: i, method: w.Method, path: w.Path, body: jsonBody(w.Body)})
		}
	}
	return out
}

// jsonBody is the "body" of a comment's request.
func jsonBody(raw string) string {
	var in struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return raw
	}
	return in.Body
}

// checkProgress checks that the ticket has one progress comment, created once by a POST, edited only
// by PUTs of that comment, last to the end's line, and that the outcome's comment follows. It returns
// the progress comment's id.
func checkProgress(t *testing.T, env *listenEnv, key, runID, word string) string {
	t.Helper()
	writes := commentWrites(env, key)
	var posts, puts []commentWrite
	for _, w := range writes {
		if w.method == http.MethodPost {
			posts = append(posts, w)
		} else {
			puts = append(puts, w)
		}
	}
	if len(posts) != 2 || !strings.HasPrefix(posts[0].body, progressPrefix+runID+" in billing, attempt 1 of 2.\nStep ") {
		t.Fatalf("comment POSTs = %+v, want the progress comment, then the outcome's", posts)
	}
	id := env.state().Tickets[key].Progress.Comment
	if id == "" {
		t.Fatalf("state = %+v, want the progress comment's id", env.state().Tickets[key])
	}
	end := "[orchestrator] Run " + runID + " ended: " + word + "; see the comment below."
	if len(puts) == 0 || puts[len(puts)-1].body != end {
		t.Fatalf("comment PUTs = %+v, want the last to be %q", puts, end)
	}
	for _, p := range puts {
		if p.path != "/rest/api/2/issue/"+key+"/comment/"+id {
			t.Errorf("a PUT to %s, want only the progress comment %s", p.path, id)
		}
		if p.body != end && !strings.HasPrefix(p.body, progressPrefix+runID+" in billing, attempt 1 of 2.\nStep ") {
			t.Errorf("an edit = %q", p.body)
		}
	}
	if puts[len(puts)-1].index > posts[1].index {
		t.Error("the outcome's comment came before the end's edit")
	}
	comments := env.jira.botComments(key)
	if len(comments) != 2 || comments[0] != end || !strings.HasPrefix(comments[1], "[orchestrator]\n") {
		t.Errorf("comments = %q, want the progress comment at its end and the outcome's", comments)
	}
	return id
}

// The run's comment is created once and edited as it goes and at its end; the outcome's comment
// follows, and the ticket is moved as before.
func TestListenProgress_TheRunKeepsOneCommentAndTheOutcomeFollows(t *testing.T) {
	env := newListenEnv(t, listenOptions{pPre: 0.85, progress: true})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing")

	stderr := mustListen(t, env)

	runs := env.runs()
	if len(runs) != 1 || runs[0].Status != "completed" || runs[0].MR == nil || runs[0].MR.State != "created" {
		t.Fatalf("runs = %+v, want one completed run with its merge request\nstderr:\n%s", runs, stderr)
	}
	checkProgress(t, env, "PAY-12", runs[0].ID, "done")
	// An edit that would not change the text is not sent.
	writes := commentWrites(env, "PAY-12")
	for i := 1; i < len(writes)-1; i++ {
		if writes[i].body == writes[i-1].body {
			t.Errorf("the same text was sent twice: %q", writes[i].body)
		}
	}
	if got := transitionIDs(env); !equalStrings(got, []string{"11", "23"}) {
		t.Errorf("transitions = %v, want the claim and done", got)
	}
	if e := env.state().Tickets["PAY-12"]; e.Phase != "finished" || e.Outcome != "done" || e.Attempts != 1 || e.Writes.Comment.State != "done" {
		t.Errorf("state = %+v", e)
	}
}

// Without listener.progress the ticket gets the requests it always got: no edit, one comment.
func TestListenProgress_WithoutTheKeyNothingIsAdded(t *testing.T) {
	env := newListenEnv(t, listenOptions{pPre: 0.85})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing")

	mustListen(t, env)

	writes := commentWrites(env, "PAY-12")
	if len(writes) != 1 || writes[0].method != http.MethodPost || strings.HasPrefix(writes[0].body, progressPrefix) {
		t.Errorf("comment writes = %+v, want the outcome's comment only", writes)
	}
	if e := env.state().Tickets["PAY-12"]; e.Progress.Comment != "" || e.Progress.Intent {
		t.Errorf("state = %+v, want no progress", e)
	}
}

// A restart that resumes the interrupted run edits the comment the cycle has: one comment per cycle.
func TestListenProgress_ARestartEditsTheSameComment(t *testing.T) {
	t.Setenv("FAKE_SLEEP_ACTION", "implement")
	t.Setenv("FAKE_SLEEP_SECONDS", "30")
	env := newListenEnv(t, listenOptions{pPre: 0.85, progress: true})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing")

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var stderr syncBuffer
	wait := env.startListener(ctx, &stderr, "--once")
	waitFor(t, "the run to reach implement and its comment", func() bool {
		implementing := false
		for _, a := range invocationsOrNone(env.invocationsLog) {
			implementing = implementing || a == "implement"
		}
		comments := env.jira.botComments("PAY-12")
		return implementing && len(comments) == 1 && strings.Contains(comments[0], ": implement")
	})
	stop()
	if err := wait(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	first := env.state().Tickets["PAY-12"]
	if first.Phase != "running" || first.Progress.Comment == "" {
		t.Fatalf("state = %+v, want a running ticket with its progress comment", first)
	}
	if comments := env.jira.botComments("PAY-12"); len(comments) != 1 || !strings.HasPrefix(comments[0], progressPrefix) {
		t.Fatalf("comments = %q, want the progress comment at its last step", comments)
	}

	t.Setenv("FAKE_SLEEP_ACTION", "")
	stderrText := mustListen(t, env)

	runs := env.runs()
	if len(runs) != 1 || runs[0].Status != "completed" {
		t.Fatalf("runs = %+v, want the one run, completed\nstderr:\n%s", runs, stderrText)
	}
	if id := checkProgress(t, env, "PAY-12", runs[0].ID, "done"); id != first.Progress.Comment {
		t.Errorf("the progress comment is %s after the restart, %s before", id, first.Progress.Comment)
	}
}

// A creation that may have reached Jira (a 500) is not repeated: the cycle has no progress comment,
// and the run and its outcome go on as without one.
func TestListenProgress_AnIntentWithoutAnIDPostsNothing(t *testing.T) {
	env := newListenEnv(t, listenOptions{pPre: 0.85, progress: true})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing")
	env.jira.commentStatus = func(body string) int {
		if strings.HasPrefix(body, progressPrefix) {
			return http.StatusInternalServerError
		}
		return 0
	}

	mustListen(t, env)

	writes := commentWrites(env, "PAY-12")
	if len(writes) != 2 || writes[0].method != http.MethodPost || !strings.HasPrefix(writes[0].body, progressPrefix) ||
		writes[1].method != http.MethodPost || strings.HasPrefix(writes[1].body, progressPrefix) {
		t.Fatalf("comment writes = %+v, want the one progress POST and the outcome's", writes)
	}
	e := env.state().Tickets["PAY-12"]
	if !e.Progress.Intent || e.Progress.Comment != "" || e.Phase != "finished" || e.Outcome != "done" {
		t.Errorf("state = %+v, want the intent kept and the ticket done", e)
	}
	if got := env.jira.statusOf("PAY-12"); got != "Ready to Review" {
		t.Errorf("PAY-12 is in %q, want Ready to Review", got)
	}
}
