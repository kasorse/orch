package listener

import (
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

func testProgress() Progress {
	return Progress{
		RunID: testRunID, Step: 2, Steps: 5, Action: domain.ActionImplement,
		Fixes: 1, After: domain.ActionTest, Branch: "fix/PAY-31",
		Service: "payments", Attempt: 1, MaxAttempts: 3,
		At: time.Date(2026, 12, 4, 13, 31, 59, 0, time.FixedZone("MSK", 3*60*60)),
	}
}

func TestProgressBodyGolden(t *testing.T) {
	golden(t, "progress.golden", []string{ProgressBody(testEscape, testProgress(), true)})
}

// The first step of a run: no fix, no branch yet, and listener.signature: false.
func TestProgressBodyUnsignedFirstStepGolden(t *testing.T) {
	p := testProgress()
	p.Step, p.Action, p.Fixes, p.After, p.Branch = 0, domain.ActionInvestigate, 0, "", ""
	golden(t, "progress_first_unsigned.golden", []string{ProgressBody(testEscape, p, false)})
}

func TestProgressBodyNamesAFixOnAnImplementOnly(t *testing.T) {
	p := testProgress()
	p.Step, p.Action = 3, domain.ActionTest
	if got := ProgressBody(testEscape, p, true); strings.Contains(got, "fix 1") || !strings.Contains(got, "Step 4 of 5: test. Branch: fix/PAY-31.") {
		t.Errorf("a test after a fix = %q", got)
	}
	p.Action, p.After = domain.ActionImplement, domain.ActionReview
	if got := ProgressBody(testEscape, p, true); !strings.Contains(got, "implement (fix 1 after review).") {
		t.Errorf("a fix after a review = %q", got)
	}
}

func TestProgressTextsEscapeWhatTheyAreGiven(t *testing.T) {
	p := testProgress()
	p.RunID, p.Service, p.Branch = "{run}", "[svc]", "a{b}\n[orchestrator]"
	got := ProgressBody(testEscape, p, true)
	for _, want := range []string{`run \{run\} in \[svc\]`, `Branch: a\{b\} \[orchestrator\].`} {
		if !strings.Contains(got, want) {
			t.Errorf("comment lacks %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "\n"); n != 2 {
		t.Errorf("comment has %d line breaks, want 2:\n%s", n, got)
	}
	if got := ProgressEnded(testEscape, "{run}", ResultFailed, true); !strings.Contains(got, `Run \{run\} ended`) {
		t.Errorf("ended = %q", got)
	}
}

func TestProgressEndedGolden(t *testing.T) {
	golden(t, "progress_ended.golden", []string{
		ProgressEnded(testEscape, testRunID, ResultDone, true),
		ProgressEnded(testEscape, testRunID, ResultBlocked, false),
	})
}
