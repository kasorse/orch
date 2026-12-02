package listener

import (
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

func reviewNote(id, author int, name, body string) domain.Note {
	return domain.Note{ID: id, AuthorID: author, Author: name, Body: body, CreatedAt: time.Date(2026, 11, 20, 10, id, 0, 0, time.UTC)}
}

func TestReviewThreads(t *testing.T) {
	threads := []domain.Discussion{
		{ID: "late", Notes: []domain.Note{reviewNote(20, 1, "alice", "b")}},
		{ID: "answered", Notes: []domain.Note{reviewNote(3, 1, "alice", "a"), reviewNote(9, 99, "bot", "Addressed")}},
		{ID: "seen", Notes: []domain.Note{reviewNote(5, 1, "alice", "a")}},
		{ID: "resolved", Resolved: true, Notes: []domain.Note{reviewNote(11, 1, "alice", "a")}},
		{ID: "denied", Notes: []domain.Note{reviewNote(12, 2, "CI-Bot", "a")}},
		{ID: "again", Notes: []domain.Note{reviewNote(3, 1, "alice", "a"), reviewNote(4, 99, "bot", "Addressed"), reviewNote(13, 1, "alice", "not yet")}},
		{ID: "empty"},
	}
	got := ReviewThreads(threads, 5, 99, []string{"ci-bot"})
	if len(got) != 2 || got[0].ID != "again" || got[1].ID != "late" {
		t.Fatalf("threads = %+v, want again then late", got)
	}
	now := time.Date(2026, 11, 20, 10, 25, 0, 0, time.UTC)
	if ReviewSettled(got, now, 10*time.Minute) || !ReviewSettled(got, now, 5*time.Minute) || !ReviewSettled(nil, now, time.Hour) {
		t.Error("ReviewSettled does not go by the newest note")
	}
}

func TestReviewRequirement(t *testing.T) {
	first := reviewNote(1, 1, "alice", "Rename it")
	first.Path, first.Line = "internal/a.go", 7
	threads := []domain.Discussion{
		{Notes: []domain.Note{first, reviewNote(2, 99, "bot", "Addressed in abc"), reviewNote(3, 1, "alice", "Still the old name")}},
		{Notes: []domain.Note{reviewNote(4, 2, "bob", strings.Repeat("x", 4000))}},
	}
	text, taken := ReviewRequirement(threads)
	if taken != 2 || len(text) > maxReviewRequirement {
		t.Fatalf("taken %d, %d bytes", taken, len(text))
	}
	// The diff a review run's review reads is the whole merge request: "change nothing else" made
	// it undo the merge request's own work.
	if strings.Contains(text, "nothing else") {
		t.Errorf("the requirement forbids other changes: %q", text)
	}
	for _, want := range []string{"Address the review comments", "\n\nThread 1 (internal/a.go:7)\n@alice: Rename it\n@bot: Addressed in abc\n@alice: Still the old name", "\n\nThread 2\n[…] "} {
		if !strings.Contains(text, want) {
			t.Errorf("the requirement lacks %q:\n%s", want, text[:min(len(text), 600)])
		}
	}
	if c := ReviewCriteria(threads); len(c) != 2 || c[0] != "Thread 1 (internal/a.go:7) is addressed: Still the old name" || len([]rune(c[1])) > 200 {
		t.Errorf("criteria = %q", c)
	}
	// Threads that do not fit wait for the next round; the first one is always taken.
	var many []domain.Discussion
	for i := range 20 {
		many = append(many, domain.Discussion{Notes: []domain.Note{reviewNote(i+1, 1, "alice", strings.Repeat("y", 1400))}})
	}
	text, taken = ReviewRequirement(many)
	if taken < 1 || taken >= 20 || len(text) > maxReviewRequirement {
		t.Errorf("taken %d of 20, %d bytes", taken, len(text))
	}
}

func TestReviewNotes(t *testing.T) {
	q := ReviewQuestions([]string{"Which name?\n/close", "@all agree?"})
	for _, line := range strings.Split(q, "\n") {
		if strings.HasPrefix(line, "/") || strings.Contains(line, "@all") {
			t.Errorf("a line of the note is a quick action or a mention: %q", line)
		}
	}
	if !strings.Contains(q, "> 1. Which name? /close\n> 2. @\u200ball agree?") {
		t.Errorf("questions = %q", q)
	}
	if got := ReviewQuestions(nil); !strings.Contains(got, "not clear enough") {
		t.Errorf("no points: %q", got)
	}
	o := ReviewObjections([]string{"Thread 1 (.gitlab-ci.yml:12): the branch is 50 bytes;\n/close @all"})
	if !strings.HasPrefix(o, "Nothing was changed") || !strings.Contains(o, "\n> 1. Thread 1 (.gitlab-ci.yml:12): the branch is 50 bytes; /close @\u200ball\n") {
		t.Errorf("objections = %q", o)
	}
	if got := ReviewAddressed("0123456789abcdef"); got != "Addressed in 0123456789ab. Resolve the thread if it is done, or reply here to ask for more." {
		t.Errorf("addressed = %q", got)
	}
	if got := ReviewNotDelivered(strings.Repeat("z", 3*MaxNoteText)); len(got) > MaxNoteText+16 {
		t.Errorf("a long note is %d bytes", len(got))
	}
}

func TestReviewState(t *testing.T) {
	ok := Entry{Phase: PhaseReviewing, Service: "billing", Outcome: ResultDone, Review: &ReviewWatch{
		Project: "acme/billing", IID: 7, Rounds: 1, Seen: 5,
		Notes: []NoteWrite{{Thread: strings.Repeat("a", 40), Text: "Addressed", State: WriteIntent}, {Text: "A question"}},
	}}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(e *Entry){
		"no review":  func(e *Entry) { e.Review = nil },
		"no service": func(e *Entry) { e.Service = "" },
		"rounds":     func(e *Entry) { e.Review.Rounds = MaxReviewRounds + 1 },
		"thread":     func(e *Entry) { e.Review.Threads = []string{"../x"} },
		"note state": func(e *Entry) { e.Review.Notes[0].State = "sent" },
		"note text":  func(e *Entry) { e.Review.Notes[1].Text = "" },
		"plan":       func(e *Entry) { e.Kind, e.Phase, e.Service = KindPlan, PhaseFinished, "" },
	} {
		e := ok
		w := *ok.Review
		w.Notes = append([]NoteWrite(nil), ok.Review.Notes...)
		e.Review = &w
		change(&e)
		if err := e.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for from, to := range map[Phase]Phase{PhaseRunning: PhaseReviewing, PhaseWatching: PhaseReviewing, PhaseReviewing: PhaseRunning} {
		if !from.CanAdvance(to) {
			t.Errorf("%s cannot go to %s", from, to)
		}
	}
	if PhaseReviewing.CanAdvance(PhaseClaiming) || !PhaseReviewing.CanAdvance(PhaseFinished) {
		t.Error("a reviewing ticket is picked again, or cannot finish")
	}
}

func TestTicketMR(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 11, 20, h, 0, 0, 0, time.UTC) }
	mrs := []domain.MergeRequest{
		{IID: 1, Title: "PAY-12: other", SourceBranch: "PAY-12-other", CreatedAt: at(9)},
		{IID: 2, Title: "Round totals", SourceBranch: "fix/PAY-1-round", CreatedAt: at(8)},
		{IID: 3, Title: "PAY-1: Round totals again", SourceBranch: "x", CreatedAt: at(7)},
		{IID: 4, Title: "XPAY-1 is not it", SourceBranch: "y", CreatedAt: at(10)},
	}
	if mr, ok := TicketMR("PAY-1", mrs); !ok || mr.IID != 2 {
		t.Fatalf("PAY-1: %+v %v", mr, ok)
	}
	if _, ok := TicketMR("PAY-7", mrs); ok {
		t.Fatal("PAY-7 names no merge request")
	}
}
