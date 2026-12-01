package listener

import (
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

func TestPipelineVerdict(t *testing.T) {
	const timeout = 2 * time.Hour
	p := func(id int, status string) *domain.Pipeline { return &domain.Pipeline{ID: id, Status: status} }
	for _, tc := range []struct {
		name   string
		head   *domain.Pipeline
		judged int
		waited time.Duration
		want   PipelineState
		note   string
	}{
		{"none yet", nil, 0, time.Minute, PipelineWait, ""},
		{"none at all", nil, 0, 3 * time.Minute, PipelineGreen, "no pipeline"},
		{"the judged one", p(61, "failed"), 61, time.Hour, PipelineWait, ""},
		{"the judged one, timed out", p(61, "failed"), 61, timeout, PipelineReport, "no pipeline started for the fix"},
		{"a new one after a fix", p(62, "success"), 61, time.Minute, PipelineGreen, ""},
		{"running", p(61, "running"), 0, time.Hour, PipelineWait, ""},
		{"pending", p(61, "pending"), 0, time.Hour, PipelineWait, ""},
		{"waiting_for_callback", p(61, "waiting_for_callback"), 0, time.Hour, PipelineWait, ""},
		{"running past the timeout", p(61, "running"), 0, timeout, PipelineGreen, "still running"},
		{"success", p(61, "success"), 0, time.Minute, PipelineGreen, ""},
		{"failed", p(61, "failed"), 0, time.Minute, PipelineFailed, ""},
		{"canceled", p(61, "canceled"), 0, time.Minute, PipelineGreen, "is canceled"},
		{"skipped", p(61, "skipped"), 0, time.Minute, PipelineGreen, "is skipped"},
		{"manual", p(61, "manual"), 0, time.Minute, PipelineGreen, "is manual"},
		{"unknown", p(61, "exploded"), 0, time.Minute, PipelineReport, "exploded"},
	} {
		got, note := PipelineVerdict(tc.head, tc.judged, tc.waited, timeout)
		if got != tc.want || !strings.Contains(note, tc.note) || (tc.note == "" && note != "") {
			t.Errorf("%s: %s %q, want %s with %q", tc.name, got, note, tc.want, tc.note)
		}
	}
}

func TestFixable(t *testing.T) {
	jobs := []domain.PipelineJob{
		{ID: 1, Name: "lint", FailureReason: ScriptFailure},
		{ID: 2, Name: "flaky", FailureReason: ScriptFailure, AllowFailure: true},
		{ID: 3, Name: "build", FailureReason: "runner_system_failure"},
		{ID: 4, Name: "old"},
	}
	if got := Fixable(jobs); len(got) != 1 || got[0].ID != 1 {
		t.Fatalf("Fixable = %+v", got)
	}
}

func TestPipelineComments(t *testing.T) {
	esc := func(s string) string { return strings.ReplaceAll(s, "[", `\[`) }
	link := MRLink(7, "https://gitlab.example.com/acme/billing/-/merge_requests/7")
	if got := PipelineWaiting(link)[0]; got != "Merge request [!7|https://gitlab.example.com/acme/billing/-/merge_requests/7] opened; waiting for its pipeline." {
		t.Errorf("waiting: %s", got)
	}
	for _, tc := range []struct {
		fixes      int
		note, want string
	}{{0, "", ""}, {1, "", "Pipeline fixed in 1 extra commit."}, {2, "", "Pipeline fixed in 2 extra commits."}, {1, "the pipeline is manual", "Pipeline: the pipeline is manual."}} {
		if got := PipelineLine(tc.fixes, tc.note); got != tc.want {
			t.Errorf("PipelineLine(%d, %q) = %q", tc.fixes, tc.note, got)
		}
	}
	body := strings.Join(PipelineRed(esc, link, 2, "", []JobLine{
		{Job: domain.PipelineJob{ID: 8, Name: "lint [go]", Stage: "test", FailureReason: ScriptFailure}, URL: "https://gitlab.example.com/acme/billing/-/jobs/8"},
	}), "\n")
	for _, want := range []string{"is red after 2 fix attempt(s).", `# [lint \[go]|https://gitlab.example.com/acme/billing/-/jobs/8] (stage test): script_failure`} {
		if !strings.Contains(body, want) {
			t.Errorf("the red comment lacks %q:\n%s", want, body)
		}
	}
}

func TestState_Watching(t *testing.T) {
	const run = "0198a5f0-0000-7000-8000-000000000001"
	ok := Entry{Phase: PhaseWatching, Service: "billing", RunID: run, RunDir: RunDir("billing", run),
		Pipeline: &Watch{Project: "acme/billing", IID: 7, Since: time.Unix(1, 0).UTC()}}
	s := NewState()
	s.Tickets["PAY-1"] = ok
	data, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseState(data)
	if err != nil || back.Tickets["PAY-1"].Pipeline == nil || back.Tickets["PAY-1"].Pipeline.IID != 7 {
		t.Fatalf("round trip: %v %+v", err, back.Tickets["PAY-1"])
	}
	for name, change := range map[string]func(e *Entry){
		"no pipeline": func(e *Entry) { e.Pipeline = nil },
		"no service":  func(e *Entry) { e.Service, e.RunID, e.RunDir = "", "", "" },
		"no iid":      func(e *Entry) { e.Pipeline = &Watch{Project: "acme/billing", Since: time.Unix(1, 0)} },
		"fixes":       func(e *Entry) { e.Pipeline = &Watch{Project: "acme/billing", IID: 7, Since: time.Unix(1, 0), Fixes: 6} },
		"project":     func(e *Entry) { e.Pipeline = &Watch{Project: "acme billing", IID: 7, Since: time.Unix(1, 0)} },
	} {
		e := ok
		change(&e)
		if err := e.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if !PhaseRunning.CanAdvance(PhaseWatching) || !PhaseWatching.CanAdvance(PhaseRunning) || !PhaseWatching.CanAdvance(PhaseFinished) || !PhaseClaimed.CanAdvance(PhaseWatching) {
		t.Error("the phase table")
	}
}

func TestFixRequirement(t *testing.T) {
	got := FixRequirement([]domain.PipelineJob{{Name: "lint", Stage: "test"}, {Name: "job 9"}})
	if want := "The pipeline of this merge request failed. Make these jobs pass: lint (stage test), job 9."; got != want {
		t.Errorf("got %q", got)
	}
}

func TestProtectedPaths(t *testing.T) {
	reason := "implement changed protected paths; the run stops before anything executes them:\n  .gitlab-ci.yml\n  a/b.yml\n\nThe changes are left"
	if got := ProtectedPaths(reason); len(got) != 2 || got[0] != ".gitlab-ci.yml" || got[1] != "a/b.yml" {
		t.Errorf("ProtectedPaths = %q", got)
	}
	for _, other := range []string{"", "tests failed", "x\nimplement changed protected paths; y:\n  f"} {
		if got := ProtectedPaths(other); got != nil {
			t.Errorf("ProtectedPaths(%q) = %q, want none", other, got)
		}
	}
}
