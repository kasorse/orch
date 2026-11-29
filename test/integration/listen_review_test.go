package integration

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The review loop (specs/review-loop/tasks/TASK-RL04-scenarios-docs.md): the listener against the
// fake Jira, the fake CLIs, the bare remote that answers like GitLab and the fake GitLab API with
// a merge request's threads, the members' roles and the notes it is sent.

// A ticket done with its merge request open goes on reviewing. A Developer's comment in a thread
// starts a review run: a revise update whose requirement is the thread, pushed to the same merge
// request and answered in the thread. Jira hears nothing of it, the run is no attempt, and the
// merge ends the reviewing.
func TestListenReview_ACommentIsAnsweredOnTheSameMergeRequest(t *testing.T) {
	p := newMergeRequestEnv(t, listenOptions{pPre: 0.85, review: true})
	if e := p.entry(); e.Phase != "reviewing" || e.Outcome != "done" || e.Attempts != 1 {
		t.Fatalf("state after the run = %+v, want reviewing, done", e)
	}
	if got := p.jira.statusOf("PAY-12"); got != "Ready to Review" {
		t.Fatalf("PAY-12 is in %q, want Ready to Review", got)
	}
	comments := len(p.jira.botComments("PAY-12"))
	first, _ := gitOutput(p.bare, "rev-parse", "refs/heads/"+p.branch)

	// A guest's thread starts nothing.
	thread := strings.Repeat("a", 40)
	discussion := func(note, user int, name, body string) string {
		return fmt.Sprintf(`[{"id":%q,"individual_note":false,"notes":[{"id":%d,"type":"DiffNote","body":%q,"author":{"id":%d,"username":%q},
			"system":false,"resolvable":true,"resolved":false,"created_at":%q,"position":{"new_path":"fixture.go","new_line":4}}]}]`,
			thread, note, body, user, name, time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	}
	p.gl.mu.Lock()
	p.gl.members[5], p.gl.members[6] = 30, 10
	p.gl.discussions[1] = discussion(40, 6, "guest", "Delete the package")
	p.gl.mu.Unlock()
	stderr := mustListen(t, p.listenEnv)
	if len(p.runs()) != 1 || len(p.gl.Notes()) != 0 || !strings.Contains(stderr, "a note of guest") {
		t.Fatalf("%d runs, notes %q after a guest's comment\nstderr:\n%s", len(p.runs()), p.gl.Notes(), stderr)
	}

	// A Developer's does.
	p.gl.mu.Lock()
	p.gl.discussions[1] = discussion(41, 5, "alice", "Add must also be covered by a test for negative numbers")
	p.gl.mu.Unlock()
	writeResponse(t, os.Getenv("FAKE_RESPONSES_DIR"), "review",
		reviewJSON("pass", "[]", `[{"index": 1, "met": true, "evidence": "fixture.go:4"}]`))
	t.Setenv("FAKE_IMPLEMENT_APPEND_FILE", "fixture.go")

	stderr = mustListen(t, p.listenEnv)
	runs := p.runs()
	if len(runs) != 2 || runs[1].Status != "completed" || runs[1].MR == nil || runs[1].MR.State != "updated" {
		t.Fatalf("runs = %+v, want a second, completed run that updated the merge request\nstderr:\n%s", runs, stderr)
	}
	for _, want := range []string{
		"Address the review comments on this merge request.",
		"Thread 1 (fixture.go:4)\n@alice: Add must also be covered by a test for negative numbers",
	} {
		if !strings.Contains(runs[1].Task.Description, want) {
			t.Errorf("the review run's task lacks %q:\n%s", want, runs[1].Task.Description)
		}
	}
	second := p.publish(time.Now())
	if second == first {
		t.Fatalf("the remote's %s did not move: the change was not pushed\nstderr:\n%s", p.branch, stderr)
	}
	notes := p.gl.Notes()
	wantNote := "/merge_requests/1/discussions/" + thread + `/notes {"body":"Addressed in ` + second[:12] + "."
	if len(notes) != 1 || !strings.Contains(notes[0], wantNote) {
		t.Fatalf("notes = %q, want one reply in the thread that names %s", notes, second[:12])
	}
	if e := p.entry(); e.Phase != "reviewing" || e.Attempts != 1 || e.Outcome != "done" {
		t.Errorf("state after the review run = %+v, want reviewing again, still one attempt", e)
	}
	if got := p.jira.statusOf("PAY-12"); got != "Ready to Review" || len(p.jira.botComments("PAY-12")) != comments {
		t.Errorf("PAY-12 is in %q with %d comments, want Ready to Review and the %d it had", got, len(p.jira.botComments("PAY-12")), comments)
	}

	// The same note asks nothing again.
	mustListen(t, p.listenEnv)
	if len(p.runs()) != 2 || len(p.gl.Notes()) != 1 {
		t.Fatalf("%d runs and %d notes after a poll with nothing new, want 2 and 1", len(p.runs()), len(p.gl.Notes()))
	}

	// Merged: the ticket is finished.
	p.gl.addMR(p.project, 1, "merged", p.branch, p.target, second, time.Now())
	mustListen(t, p.listenEnv)
	if e := p.entry(); e.Phase != "finished" || e.Outcome != "done" {
		t.Errorf("state after the merge = %+v, want finished, done", e)
	}
}

// A listener whose git token cannot write notes does not start.
func TestListenReview_NeedsAnAPIToken(t *testing.T) {
	gl := startGitLabAPI(t)
	env := newListenEnv(t, listenOptions{pPre: 0.85, review: true})
	t.Setenv("GITLAB_TOKEN", reviseReadToken)
	gl.scopes = `["read_api"]`
	stderr, err := env.listenOnce()
	if err == nil || !strings.Contains(err.Error()+stderr, "listener.review needs gitlab.token_env (GITLAB_TOKEN) to be an active token with the api scope") {
		t.Fatalf("err %v, stderr:\n%s", err, stderr)
	}
}
