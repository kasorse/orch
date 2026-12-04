package listener

import (
	"fmt"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

// The progress comment of a ticket's run (specs/listener-ticket/SPEC.md §1): one comment, posted
// when the run starts and edited as it goes. Nothing a model wrote is in it: every value is Go's.

// Progress is what the progress comment says of a run at the start of one of its steps.
type Progress struct {
	// RunID, Step, Steps, Action, Fixes, After and Branch are what the run reports (SPEC §1.3).
	RunID string
	// Step is the index of Action in the workflow, from 0, and Steps the workflow's length.
	Step, Steps int
	Action      domain.ActionType
	// Fixes is the run's fix_iterations, and After the step whose failure sent the run back to
	// implement (test or review). Only an implement is a fix.
	Fixes int
	After domain.ActionType
	// Branch is the run's branch, "" until its worktree exists.
	Branch string

	// Service, Attempt, MaxAttempts and At are the listener's own: the ticket's service, which of
	// its attempts this is, and when the step was reported.
	Service     string
	Attempt     int
	MaxAttempts int
	At          time.Time
}

// ProgressBody is the progress comment while the run goes, as Jira wiki markup. With signed false
// (listener.signature: false) the first line has no Marker. The same p always gives the same bytes,
// so an edit that would not change the text can be told and left out.
func ProgressBody(esc Escape, p Progress, signed bool) string {
	step := fmt.Sprintf("Step %d of %d: %s", p.Step+1, p.Steps, esc(string(p.Action)))
	if p.Action == domain.ActionImplement && p.Fixes > 0 {
		fix := fmt.Sprintf("fix %d", p.Fixes)
		if p.After != "" {
			fix += " after " + esc(string(p.After))
		}
		step += " (" + fix + ")"
	}
	step += "."
	if p.Branch != "" {
		step += " Branch: " + text(esc, p.Branch) + "."
	}
	return strings.Join([]string{
		signLine(fmt.Sprintf("In progress: run %s in %s, attempt %d of %d.",
			runLine(esc, p.RunID), text(esc, p.Service), p.Attempt, p.MaxAttempts), signed),
		step,
		"Updated " + p.At.UTC().Format("2006-01-02 15:04") + " UTC.",
	}, "\n")
}

// ProgressEnded is the last edit of the progress comment: one line naming the run and the word of
// its outcome. The outcome comment follows it.
func ProgressEnded(esc Escape, runID string, outcome Result, signed bool) string {
	return signLine(fmt.Sprintf("Run %s ended: %s; see the comment below.", runLine(esc, runID), esc(string(outcome))), signed)
}

// signLine starts line with Marker when the listener's comments are signed.
func signLine(line string, signed bool) string {
	if !signed {
		return line
	}
	return Marker + " " + line
}
