package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
)

// The progress comment's writer (specs/listener-ticket/SPEC.md §1.2, §1.3).

const progressRunID = "0b5e1c2a-3d4f-4a5b-8c6d-7e8f9a0b1c2d"

// progressJira answers the comment's POST with the id 100 (or postStatus) and its PUT with 200;
// while hold is set a PUT waits for it to be closed.
type progressJira struct {
	srv *httptest.Server

	mu         sync.Mutex
	reqs       []string
	bodies     []string
	postStatus int
	hold       chan struct{}
}

func startProgressJira(t *testing.T) *progressJira {
	t.Helper()
	j := &progressJira{}
	j.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		var in struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal(raw, &in)
		j.mu.Lock()
		j.reqs = append(j.reqs, req.Method+" "+req.URL.Path)
		j.bodies = append(j.bodies, in.Body)
		status, hold := j.postStatus, j.hold
		j.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/comment"):
			if status != 0 {
				w.WriteHeader(status)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":"100"}`)
		case req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/comment/100"):
			if hold != nil {
				<-hold
			}
			fmt.Fprint(w, `{"id":"100"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(j.srv.Close)
	return j
}

func (j *progressJira) client() *jira.Client {
	return jira.NewHTTPClient(jira.Options{BaseURL: j.srv.URL, Auth: jira.AuthBasic, Timeout: 10 * time.Second},
		jira.NewCredentials(jira.AuthBasic, "bot@example.com", "token"))
}

func (j *progressJira) requests() ([]string, []string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string(nil), j.reqs...), append([]string(nil), j.bodies...)
}

func (j *progressJira) waitRequests(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if reqs, _ := j.requests(); len(reqs) >= n {
			return
		}
		if time.Now().After(deadline) {
			reqs, _ := j.requests()
			t.Fatalf("Jira got %d requests, want %d: %v", len(reqs), n, reqs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// newProgressRunner is a listener with listener.progress, a running ticket PAY-1 in billing and the
// fake Jira j.
func newProgressRunner(t *testing.T, j *progressJira, e listener.Entry) *listenRunner {
	t.Helper()
	r := newSlotRunner(t, 1, io.Discard)
	r.lc.Progress, r.lc.MaxAttempts = true, 3
	r.jira = j.client()
	r.now = func() time.Time { return time.Date(2026, 12, 4, 10, 31, 0, 0, time.UTC) }
	e.Phase, e.Service = listener.PhaseRunning, "billing"
	r.state.Tickets["PAY-1"] = e
	return r
}

func stepAt(step int, action domain.ActionType) listener.Progress {
	return listener.Progress{RunID: progressRunID, Step: step, Steps: 4, Action: action}
}

// The first value creates the comment and the next ones edit it; values reported while a request is
// in flight wait without holding the run, and only the newest is sent.
func TestProgressWriter_CreatesOnceThenEditsTheNewestValueOnly(t *testing.T) {
	j := startProgressJira(t)
	r := newProgressRunner(t, j, listener.Entry{})
	w := r.startProgress("PAY-1")
	if w == nil {
		t.Fatal("no writer with listener.progress")
	}

	w.report(stepAt(0, domain.ActionInvestigate))
	j.waitRequests(t, 1)
	waitProgress(t, r, "100")

	hold := make(chan struct{})
	j.mu.Lock()
	j.hold = hold
	j.mu.Unlock()
	w.report(stepAt(1, domain.ActionImplement))
	j.waitRequests(t, 2)
	// The edit is in flight: the run reports twice more and is not held.
	reported := make(chan struct{})
	go func() {
		w.report(stepAt(2, domain.ActionTest))
		w.report(stepAt(3, domain.ActionReview))
		close(reported)
	}()
	select {
	case <-reported:
	case <-time.After(5 * time.Second):
		t.Fatal("a step waited on Jira")
	}
	close(hold)
	j.waitRequests(t, 3)
	// The same text again is not sent.
	w.report(stepAt(3, domain.ActionReview))
	w.stop()

	r.endProgress("PAY-1", progressRunID, listener.ResultDone)

	reqs, bodies := j.requests()
	want := []string{
		"POST /rest/api/2/issue/PAY-1/comment",
		"PUT /rest/api/2/issue/PAY-1/comment/100",
		"PUT /rest/api/2/issue/PAY-1/comment/100",
		"PUT /rest/api/2/issue/PAY-1/comment/100",
	}
	if strings.Join(reqs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests = %q, want %q", reqs, want)
	}
	for i, step := range []string{"Step 1 of 4: investigate.", "Step 2 of 4: implement.", "Step 4 of 4: review."} {
		if !strings.Contains(bodies[i], step) || !strings.HasPrefix(bodies[i], listener.Marker+" In progress: run ") ||
			!strings.Contains(bodies[i], " in billing, attempt 1 of 3.") || !strings.HasSuffix(bodies[i], "Updated 2026-12-04 10:31 UTC.") {
			t.Errorf("request %d = %q, want %q", i, bodies[i], step)
		}
	}
	if end := listener.ProgressEnded(jira.Escape, progressRunID, listener.ResultDone, true); bodies[3] != end {
		t.Errorf("the end's edit = %q, want %q", bodies[3], end)
	}
	if got := r.entryOf("PAY-1").Progress; got != (listener.ProgressWrite{Comment: "100"}) {
		t.Errorf("progress = %+v, want the comment's id", got)
	}
}

func waitProgress(t *testing.T, r *listenRunner, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for r.entryOf("PAY-1").Progress.Comment != id {
		if time.Now().After(deadline) {
			t.Fatalf("progress = %+v, want comment %s", r.entryOf("PAY-1").Progress, id)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// An entry with a comment edits that one: one comment per cycle, across restarts.
func TestProgressWriter_EditsTheCommentTheCycleHas(t *testing.T) {
	j := startProgressJira(t)
	r := newProgressRunner(t, j, listener.Entry{Progress: listener.ProgressWrite{Comment: "100"}})
	w := r.startProgress("PAY-1")
	w.report(stepAt(1, domain.ActionImplement))
	w.stop()
	if reqs, _ := j.requests(); len(reqs) != 1 || reqs[0] != "PUT /rest/api/2/issue/PAY-1/comment/100" {
		t.Errorf("requests = %q, want the one edit", reqs)
	}
}

// A creation that may have reached Jira is never made again in the cycle, and an intent left by an
// earlier listener means the cycle has no progress comment.
func TestProgressWriter_AnIntentWithoutAnIDPostsNothing(t *testing.T) {
	j := startProgressJira(t)
	j.postStatus = http.StatusInternalServerError
	r := newProgressRunner(t, j, listener.Entry{})
	w := r.startProgress("PAY-1")
	w.report(stepAt(0, domain.ActionInvestigate))
	j.waitRequests(t, 1)
	w.report(stepAt(1, domain.ActionImplement))
	w.stop()
	r.endProgress("PAY-1", progressRunID, listener.ResultFailed)
	if reqs, _ := j.requests(); len(reqs) != 1 {
		t.Errorf("requests = %q, want the one POST", reqs)
	}
	if got := r.entryOf("PAY-1").Progress; got != (listener.ProgressWrite{Intent: true}) {
		t.Errorf("progress = %+v, want the intent kept", got)
	}

	if r.startProgress("PAY-1") != nil {
		t.Error("a cycle with an intent got a writer")
	}
}

// A refused creation is not one that may exist: the next value tries again.
func TestProgressWriter_ARefusedCreationIsTriedAgain(t *testing.T) {
	j := startProgressJira(t)
	j.postStatus = http.StatusBadRequest
	r := newProgressRunner(t, j, listener.Entry{})
	w := r.startProgress("PAY-1")
	w.report(stepAt(0, domain.ActionInvestigate))
	j.waitRequests(t, 1)
	j.mu.Lock()
	j.postStatus = 0
	j.mu.Unlock()
	w.report(stepAt(1, domain.ActionImplement))
	w.stop()
	if reqs, _ := j.requests(); len(reqs) != 2 || reqs[1] != "POST /rest/api/2/issue/PAY-1/comment" {
		t.Errorf("requests = %q, want two POSTs", reqs)
	}
	if got := r.entryOf("PAY-1").Progress; got != (listener.ProgressWrite{Comment: "100"}) {
		t.Errorf("progress = %+v", got)
	}
}

// Without listener.progress there is no writer, and the run's context has no progress function.
func TestProgressWriter_NothingWithoutTheKey(t *testing.T) {
	j := startProgressJira(t)
	r := newProgressRunner(t, j, listener.Entry{})
	r.lc.Progress = false
	if r.startProgress("PAY-1") != nil {
		t.Error("a writer without listener.progress")
	}
	r.endProgress("PAY-1", progressRunID, listener.ResultDone)
	if progressOf(context.Background()) != nil {
		t.Error("a context without withProgress has a progress function")
	}
	if reqs, _ := j.requests(); len(reqs) != 0 {
		t.Errorf("requests = %q, want none", reqs)
	}
}

// With listener.signature: false the comment has no marker and its id joins the entry's comments.
func TestProgressWriter_UnsignedCommentIsOwned(t *testing.T) {
	j := startProgressJira(t)
	r := newProgressRunner(t, j, listener.Entry{})
	r.lc.Unsigned = true
	w := r.startProgress("PAY-1")
	w.report(stepAt(0, domain.ActionInvestigate))
	w.stop()
	_, bodies := j.requests()
	if len(bodies) != 1 || strings.Contains(bodies[0], listener.Marker) {
		t.Errorf("bodies = %q, want one without the marker", bodies)
	}
	if e := r.entryOf("PAY-1"); len(e.Comments) != 1 || e.Comments[0] != "100" {
		t.Errorf("comments = %v, want the progress comment's id", e.Comments)
	}
}

// What the run reports at a step's start: the action's place in the workflow, the fix and what failed
// before it, and the branch.
func TestStepProgress(t *testing.T) {
	run := &domain.Run{
		ID: progressRunID, FixIterations: 1,
		Workflow: &domain.Workflow{Steps: []domain.Step{
			{Action: domain.ActionInvestigate}, {Action: domain.ActionImplement}, {Action: domain.ActionTest}, {Action: domain.ActionReview},
		}},
		Executions: []domain.StepExecution{
			{Action: domain.ActionInvestigate}, {Action: domain.ActionImplement}, {Action: domain.ActionTest},
		},
		Worktree: &domain.RunWorktree{Branch: "fix/PAY-1"},
	}
	got := stepProgress(run, domain.ActionImplement)
	want := listener.Progress{RunID: progressRunID, Step: 1, Steps: 4, Action: domain.ActionImplement, Fixes: 1, After: domain.ActionTest, Branch: "fix/PAY-1"}
	if got != want {
		t.Errorf("stepProgress = %+v, want %+v", got, want)
	}
	if got := stepProgress(run, domain.ActionReview); got.After != "" || got.Step != 3 {
		t.Errorf("a review = %+v, want no After and step 3", got)
	}

	var seen []listener.Progress
	obs := &runObserver{reporter: newReporter(io.Discard, false), progress: func(p listener.Progress) { seen = append(seen, p) }}
	obs.StepStarted(run, 3, domain.ActionImplement)
	if len(seen) != 1 || seen[0] != want {
		t.Errorf("the observer reported %+v, want %+v", seen, want)
	}
	ctx := withProgress(context.Background(), func(listener.Progress) {})
	if progressOf(ctx) == nil {
		t.Error("withProgress's function is not found")
	}
}
