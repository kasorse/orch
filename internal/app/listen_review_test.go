package app

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
)

// fakeNotes records the notes the listener writes: "<thread or new>: <text>".
type fakeNotes struct{ sent []string }

func (f *fakeNotes) Reply(_ context.Context, _ string, _ int, discussion, body string) error {
	f.sent = append(f.sent, discussion+": "+body)
	return nil
}
func (f *fakeNotes) Thread(_ context.Context, _ string, _ int, body string) error {
	f.sent = append(f.sent, "new: "+body)
	return nil
}

const (
	threadA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	threadB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// reviewRunner is watchRunner with listener.review on and PAY-1 reviewing after a green pipeline.
// alice (user 1) is a Developer, guest (user 2) is not, the listener writes as user 99.
func reviewRunner(t *testing.T, out *bytes.Buffer) (*listenRunner, *slotJira, *fakePipelines, *fakeNotes) {
	t.Helper()
	r, fake, p := watchRunner(t, out)
	notes := &fakeNotes{}
	r.lc.Review = &config.ListenerReview{Settle: 10 * time.Minute, MaxRounds: 2, Denied: []string{"Mallory"}}
	r.notes, r.botUser = notes, 99
	r.checkout = &serviceCheckout{servicesDir: r.servicesDir}
	p.levels = map[int]int{1: 30, 2: 20, 3: 40}
	p.mr.Pipeline = &domain.Pipeline{ID: 61, Status: "success"}
	if err := r.watchPass(); err != nil {
		t.Fatal(err)
	}
	return r, fake, p, notes
}

func note(id, author int, name, body string, age time.Duration) domain.Note {
	return domain.Note{ID: id, AuthorID: author, Author: name, Body: body, CreatedAt: time.Now().Add(-age)}
}

func TestListenReview_ADoneTicketGoesOnReviewing(t *testing.T) {
	var out bytes.Buffer
	r, fake, p, notes := reviewRunner(t, &out)
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseReviewing || e.Outcome != listener.ResultDone || e.Review == nil || e.Review.IID != 7 || e.Writes.Comment.State != listener.WriteDone {
		t.Fatalf("after the green pipeline: %+v", e)
	}
	var status ListenStatus
	r.onStatus = func(s ListenStatus) { status = s }
	r.publish()
	if len(status.Reviewing) != 1 || status.Outcomes["done"] != 1 || !r.slotFree() {
		t.Errorf("status = %+v", status)
	}
	jira := len(fake.posted())

	// Nobody who may ask: a guest, a denied user, the listener itself, a resolved thread.
	p.threads = []domain.Discussion{
		{ID: threadA, Notes: []domain.Note{note(5, 2, "guest", "rename it", time.Hour)}},
		{ID: threadB, Notes: []domain.Note{note(6, 3, "mallory", "delete it", time.Hour)}},
		{ID: "cccccccccccccccccccccccccccccccccccccccc", Notes: []domain.Note{note(7, 1, "alice", "x", time.Hour), note(8, 99, "bot", "Addressed", time.Hour)}},
		{ID: "dddddddddddddddddddddddddddddddddddddddd", Resolved: true, Notes: []domain.Note{note(9, 1, "alice", "done", time.Hour)}},
	}
	for range 2 {
		if err := r.reviewPass(); err != nil {
			t.Fatal(err)
		}
	}
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseReviewing || e.Review.Rounds != 0 || len(notes.sent) != 0 {
		t.Fatalf("nobody asked: %+v, notes %q", e, notes.sent)
	}
	if n := strings.Count(out.String(), "a note of guest on acme/billing is not acted on"); n != 1 {
		t.Errorf("the guest's note is logged %d times, want once:\n%s", n, out.String())
	}

	// A Developer's note that is still fresh waits; settled, it starts a round. The service cannot
	// be cloned here (no allowed group), so the round ends at once and says so in the thread.
	p.threads = []domain.Discussion{{ID: threadA, Notes: []domain.Note{note(10, 1, "alice", "rename it", time.Minute)}}}
	if err := r.reviewPass(); err != nil || r.entryOf("PAY-1").Review.Rounds != 0 {
		t.Fatalf("a fresh note: %v, %+v", err, r.entryOf("PAY-1").Review)
	}
	p.threads[0].Notes[0].CreatedAt = time.Now().Add(-time.Hour)
	if err := r.reviewPass(); err != nil {
		t.Fatal(err)
	}
	r.wg.Wait()
	e = r.entryOf("PAY-1")
	if e.Phase != listener.PhaseReviewing || e.Review.Rounds != 1 || e.Review.Seen != 10 || e.Review.Upto != 0 || e.Attempts != 1 {
		t.Fatalf("after the round: %+v %+v", e, e.Review)
	}
	if len(notes.sent) != 1 || !strings.HasPrefix(notes.sent[0], threadA+": The run for the review comments pushed nothing") ||
		!strings.Contains(notes.sent[0], "not under an allowed GitLab group") {
		t.Fatalf("notes = %q", notes.sent)
	}
	// The same note asks nothing again, and nothing of this reached Jira.
	if err := r.reviewPass(); err != nil || r.entryOf("PAY-1").Review.Rounds != 1 || len(notes.sent) != 1 || len(fake.posted()) != jira {
		t.Fatalf("a second pass: %v, %+v, notes %q", err, r.entryOf("PAY-1").Review, notes.sent)
	}

	// The merge request is merged: the ticket is finished, and not counted again.
	p.mr.State = domain.MRStateMerged
	if err := r.reviewPass(); err != nil {
		t.Fatal(err)
	}
	r.publish()
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseFinished || status.Outcomes["done"] != 1 || len(status.Reviewing) != 0 {
		t.Fatalf("after the merge: %+v, status %+v", e, status)
	}
}

// roundRunning puts PAY-1 where startRound leaves it: running its first round over two threads.
func roundRunning(t *testing.T, r *listenRunner, threads ...string) listener.Entry {
	t.Helper()
	if err := r.update("PAY-1", func(e *listener.Entry) {
		e.Phase, e.RunID, e.RunDir, e.Pipeline = listener.PhaseRunning, "", "", nil
		e.Review.Rounds, e.Review.Upto, e.Review.Threads = 1, 12, threads
	}); err != nil {
		t.Fatal(err)
	}
	return r.entryOf("PAY-1")
}

func TestListenReview_APushIsAnsweredAndItsPipelineWatched(t *testing.T) {
	var out bytes.Buffer
	r, fake, p, notes := reviewRunner(t, &out)
	jira := len(fake.posted())
	e := roundRunning(t, r, threadA, threadB)
	run := &domain.Run{Status: domain.RunCompleted, Commit: "0123456789abcdef0123", MR: &domain.RunMR{State: domain.MRUpdated}}
	if err := r.afterReview("PAY-1", e, run, runResult{}); err != nil {
		t.Fatal(err)
	}
	e = r.entryOf("PAY-1")
	if e.Phase != listener.PhaseWatching || e.Attempts != 1 || e.Review.Seen != 12 || e.Pipeline == nil || e.Pipeline.Fixes != 0 {
		t.Fatalf("after the push: %+v %+v", e, e.Review)
	}
	if len(notes.sent) != 2 || notes.sent[0] != threadA+": Addressed in 0123456789ab. Resolve the thread if it is done, or reply here to ask for more." || !strings.HasPrefix(notes.sent[1], threadB) {
		t.Fatalf("notes = %q", notes.sent)
	}

	// The pipeline of the push stays red for a reason no fix answers: said in the merge request,
	// the ticket reviews on, and Jira hears nothing.
	p.mr.Pipeline = &domain.Pipeline{ID: 70, Status: "failed"}
	p.jobs = []domain.PipelineJob{{ID: 8, Name: "build-image", Stage: "build", FailureReason: "runner_system_failure"}}
	if err := r.watchPass(); err != nil {
		t.Fatal(err)
	}
	e = r.entryOf("PAY-1")
	if e.Phase != listener.PhaseReviewing || e.Outcome != listener.ResultDone || e.Pipeline != nil || len(fake.posted()) != jira {
		t.Fatalf("after the red pipeline: %+v, jira %q", e, fake.posted()[jira:])
	}
	last := notes.sent[len(notes.sent)-1]
	for _, want := range []string{"new: The pipeline is red after the change for the review comments.", "- [build-image](https://gitlab.example.com/acme/billing/-/jobs/8) (stage build): runner_system_failure"} {
		if !strings.Contains(last, want) {
			t.Errorf("the note lacks %q: %s", want, last)
		}
	}
}

func TestListenReview_AnUnclearCommentIsAskedAbout(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, notes := reviewRunner(t, &out)
	jira := len(fake.posted())
	e := roundRunning(t, r, threadA)
	run := &domain.Run{Status: domain.RunFailed, FailureReason: domain.FailureTaskNeedsInput}
	run.Task.Clarification = &domain.Clarification{Rounds: []domain.ClarifyRound{{Points: []domain.ClarifyPoint{{Question: "Which name?\n/merge @all"}}}}}
	if err := r.afterReview("PAY-1", e, run, runResult{ExitCode: 4}); err != nil {
		t.Fatal(err)
	}
	e = r.entryOf("PAY-1")
	if e.Phase != listener.PhaseReviewing || e.Review.Seen != 12 || e.Review.Rounds != 1 || len(fake.posted()) != jira {
		t.Fatalf("entry = %+v %+v", e, e.Review)
	}
	if len(notes.sent) != 1 || !strings.HasPrefix(notes.sent[0], threadA+": The review comments are not clear enough") || !strings.Contains(notes.sent[0], "\n> 1. Which name? /merge @​all") {
		t.Fatalf("notes = %q", notes.sent)
	}
	for _, line := range strings.Split(notes.sent[0], "\n") {
		if strings.HasPrefix(line, "/") {
			t.Errorf("a line of the note starts a quick action: %q", line)
		}
	}
}

// investigated writes the investigation artifact of a review run with objections, and returns the
// run whose history points at it.
func investigated(t *testing.T, r *listenRunner, e listener.Entry, run *domain.Run, objections string) *domain.Run {
	t.Helper()
	run.ID = "20261202-120000-abcd1234"
	run.Executions = append([]domain.StepExecution{{Action: domain.ActionInvestigate, ArtifactPath: "artifacts/investigate.json"}}, run.Executions...)
	path := filepath.Join(persistence.NewStore(filepath.Join(r.servicesDir, e.Service, runsBaseDir)).RunDir(run.ID), "artifacts", "investigate.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"summary":"s","objections":`+objections+`}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return run
}

// A run that disputed every thread stopped before the code changed: each thread gets its own
// objection, from the artifact, the threads count as answered, and nothing is pushed.
func TestListenReview_EveryThreadDisputed(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, notes := reviewRunner(t, &out)
	jira := len(fake.posted())
	e := roundRunning(t, r, threadA, threadB)
	run := investigated(t, r, e, &domain.Run{Status: domain.RunFailed, FailureReason: domain.FailureTaskDisputed},
		`[{"thread":2,"text":"512Mi is below the import's peak"},{"thread":1,"text":"the label allows 63 bytes, not 80"}]`)
	if err := r.afterReview("PAY-1", e, run, runResult{ExitCode: 1, FailureReason: domain.FailureTaskDisputed}); err != nil {
		t.Fatal(err)
	}
	e = r.entryOf("PAY-1")
	if e.Phase != listener.PhaseReviewing || e.Review.Seen != 12 || len(fake.posted()) != jira {
		t.Fatalf("entry = %+v %+v", e, e.Review)
	}
	if len(notes.sent) != 2 || !strings.HasPrefix(notes.sent[0], threadA+": Not changed:") || !strings.Contains(notes.sent[0], "> the label allows 63 bytes, not 80\n") ||
		!strings.HasPrefix(notes.sent[1], threadB+": Not changed:") || !strings.Contains(notes.sent[1], "> 512Mi is below the import's peak\n") {
		t.Fatalf("notes = %q", notes.sent)
	}
}

// A run that disputed one thread of two carried the other out: the push answers that one, the
// objection the disputed one.
func TestListenReview_OneThreadDisputedTheOtherPushed(t *testing.T) {
	var out bytes.Buffer
	r, _, _, notes := reviewRunner(t, &out)
	r.lc.Pipeline = nil
	e := roundRunning(t, r, threadA, threadB)
	run := investigated(t, r, e, &domain.Run{Status: domain.RunCompleted, Commit: "0123456789abcdef0123", MR: &domain.RunMR{State: domain.MRUpdated}},
		`[{"thread":1,"text":"the label allows 63 bytes, not 80"}]`)
	if err := r.afterReview("PAY-1", e, run, runResult{}); err != nil {
		t.Fatal(err)
	}
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseReviewing || e.Review.Seen != 12 {
		t.Fatalf("entry = %+v %+v", e, e.Review)
	}
	if len(notes.sent) != 2 || !strings.HasPrefix(notes.sent[0], threadA+": Not changed:") ||
		notes.sent[1] != threadB+": Addressed in 0123456789ab. Resolve the thread if it is done, or reply here to ask for more." {
		t.Fatalf("notes = %q", notes.sent)
	}
}

func TestListenReview_ARoundCutByItsProviderIsGivenBack(t *testing.T) {
	var out bytes.Buffer
	r, _, _, notes := reviewRunner(t, &out)
	e := roundRunning(t, r, threadA)
	if err := r.afterReview("PAY-1", e, nil, runResult{ExitCode: listener.ExitProvider}); err != nil {
		t.Fatal(err)
	}
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseReviewing || e.Review.Rounds != 0 || e.Review.Seen != 0 || len(notes.sent) != 0 {
		t.Fatalf("entry = %+v %+v", e, e.Review)
	}
}

func TestListenReview_SpentRoundsEndTheReviewing(t *testing.T) {
	var out bytes.Buffer
	r, _, p, notes := reviewRunner(t, &out)
	if err := r.update("PAY-1", func(e *listener.Entry) { e.Review.Rounds, e.Review.Seen = 2, 12 }); err != nil {
		t.Fatal(err)
	}
	p.threads = []domain.Discussion{{ID: threadA, Notes: []domain.Note{note(13, 1, "alice", "more", time.Hour)}}}
	if err := r.reviewPass(); err != nil {
		t.Fatal(err)
	}
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseFinished || len(notes.sent) != 1 || !strings.HasPrefix(notes.sent[0], "new: This merge request had its 2 runs for review comments") {
		t.Fatalf("entry = %+v, notes %q", e, notes.sent)
	}
	// A note with an intent is never sent again.
	if err := r.update("PAY-1", func(e *listener.Entry) { e.Phase = listener.PhaseFinished }); err != nil {
		t.Fatal(err)
	}
	if err := r.postNotes("PAY-1"); err != nil || len(notes.sent) != 1 {
		t.Fatalf("postNotes again: %v, %q", err, notes.sent)
	}
}

// After a restart that lost the state, a ticket in the done status with its merge request open goes
// on reviewing again, one without a project label with the single allowed group's project; one with
// an entry, another reporter's, or without an open merge request of its own does not.
func TestListenReview_ARestartAdoptsTheReviewedTickets(t *testing.T) {
	var jql string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		jql = req.URL.Query().Get("jql")
		issue := func(key, reporter, labels string) string {
			return fmt.Sprintf(`{"key":%q,"fields":{"summary":"s","issuetype":{"name":"Task"},"status":{"name":"Ready to Review"},`+
				`"labels":["ai-run",%s],"components":[],"reporter":{"accountId":%q}}}`, key, labels, reporter)
		}
		billing := `"service:billing","gitlab:acme/billing"`
		fmt.Fprintf(w, `{"issues":[%s,%s,%s,%s,%s],"isLast":true}`, issue("PAY-1", "r1", billing), issue("PAY-2", "r1", billing),
			issue("PAY-3", "other", billing), issue("PAY-4", "r1", billing), issue("PAY-5", "r1", `"service:ledger"`))
	}))
	defer srv.Close()
	var out bytes.Buffer
	r := newSlotRunner(t, 1, &out)
	r.jira = jira.NewHTTPClient(jira.Options{BaseURL: srv.URL, Auth: jira.AuthBasic, Timeout: 10 * time.Second},
		jira.NewCredentials(jira.AuthBasic, "bot@example.com", "token"))
	r.servicesDir = t.TempDir()
	r.checkout = &serviceCheckout{servicesDir: r.servicesDir, allowedGroups: []string{"acme"}}
	r.lc.Query = config.ListenerQuery{Projects: []string{"PAY"}, Label: "ai-run", Statuses: []string{"To Do"}, Reporters: []string{"r1"}}
	r.lc.Labels = config.ListenerLabels{ServicePrefix: "service:", ProjectPrefix: "gitlab:"}
	r.lc.Review = &config.ListenerReview{Settle: 10 * time.Minute, MaxRounds: 2}
	p := &fakePipelines{open: []domain.MergeRequest{{IID: 7, Title: "PAY-2: other"}, {IID: 9, Title: "PAY-1: Round totals"}, {IID: 11, SourceBranch: "PAY-5-ledger"}}}
	r.pipelines, r.notes, r.botUser = p, &fakeNotes{}, 99
	finished := listener.Entry{Attempts: 1, Service: "billing", Phase: listener.PhaseFinished, Outcome: listener.ResultDone}
	if err := r.setEntry("PAY-2", finished); err != nil {
		t.Fatal(err)
	}

	if err := r.adoptReviews(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jql, `status in ("Ready to Review")`) {
		t.Errorf("jql = %s", jql)
	}
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseReviewing || e.Service != "billing" || e.Review == nil || e.Review.Project != "acme/billing" || e.Review.IID != 9 || e.Review.Seen != 0 {
		t.Fatalf("PAY-1 = %+v %+v", e, e.Review)
	}
	if e := r.entryOf("PAY-5"); e.Phase != listener.PhaseReviewing || e.Service != "ledger" || e.Review == nil || e.Review.Project != "acme/ledger" || e.Review.IID != 11 {
		t.Fatalf("PAY-5 = %+v %+v", e, e.Review)
	}
	if r.entryOf("PAY-2").Phase != listener.PhaseFinished {
		t.Error("a ticket with an entry is left as it is")
	}
	for _, key := range []string{"PAY-3", "PAY-4"} {
		if _, ok := r.entry(key); ok {
			t.Errorf("%s is adopted", key)
		}
	}
	if !strings.Contains(out.String(), "PAY-1 is in Ready to Review with !9 open") {
		t.Errorf("log:\n%s", out.String())
	}
}
