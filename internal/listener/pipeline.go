package listener

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

// PipelineState is what Go makes of a merge request's head pipeline (specs/pipeline-loop/SPEC.md §3).
type PipelineState string

const (
	// PipelineWait: nothing to decide yet; ask again at the next poll.
	PipelineWait PipelineState = "wait"
	// PipelineGreen: the ticket is done; Note says why when it is not a plain success.
	PipelineGreen PipelineState = "green"
	// PipelineFailed: the pipeline failed; its jobs decide between a fix run and a report (Fixable).
	PipelineFailed PipelineState = "failed"
	// PipelineReport: the ticket fails without a fix run; Note says why.
	PipelineReport PipelineState = "report"
)

// pipelineGrace is how long after a push GitLab is given to create the pipeline: a merge request
// still without one after it has none.
const pipelineGrace = 2 * time.Minute

// ScriptFailure is the failure_reason of a job whose own script failed: the one a change can fix.
const ScriptFailure = "script_failure"

// PipelineVerdict is the table of SPEC §3. head is the merge request's head pipeline (nil: none),
// judged the pipeline the last fix run answered (0: no fix yet), waited the time since the push
// that should have started it. No model takes part: the status word decides.
func PipelineVerdict(head *domain.Pipeline, judged int, waited, timeout time.Duration) (PipelineState, string) {
	switch {
	case head == nil && waited < pipelineGrace:
		return PipelineWait, ""
	case head == nil:
		return PipelineGreen, "the project has no pipeline"
	case judged != 0 && head.ID == judged:
		if waited < timeout {
			return PipelineWait, ""
		}
		return PipelineReport, "no pipeline started for the fix within " + timeout.String()
	}
	switch head.Status {
	case "created", "waiting_for_resource", "preparing", "waiting_for_callback", "pending", "running", "scheduled", "canceling":
		if waited < timeout {
			return PipelineWait, ""
		}
		return PipelineGreen, "the pipeline is still running after " + timeout.String()
	case "success":
		return PipelineGreen, ""
	case "failed":
		return PipelineFailed, ""
	case "canceled", "skipped", "manual":
		return PipelineGreen, "the pipeline is " + head.Status
	}
	return PipelineReport, "the pipeline has the status " + head.Status
}

// Fixable are the failed jobs a fix run is started for: the script failed and the job counts.
func Fixable(jobs []domain.PipelineJob) []domain.PipelineJob {
	var out []domain.PipelineJob
	for _, j := range jobs {
		if j.FailureReason == ScriptFailure && !j.AllowFailure {
			out = append(out, j)
		}
	}
	return out
}

// FixRequirement is the requirement of a fix run (SPEC §5), written by Go: the failed jobs by name
// and stage, which passed the client's pattern.
func FixRequirement(jobs []domain.PipelineJob) string {
	names := make([]string, len(jobs))
	for i, j := range jobs {
		names[i] = j.Name
		if j.Stage != "" {
			names[i] += " (stage " + j.Stage + ")"
		}
	}
	return "The pipeline of this merge request failed. Make these jobs pass: " + strings.Join(names, ", ") + "."
}

// ProtectedPaths are the paths in the failure reason of a run the guard stopped because a step
// changed security.protected_paths (action.protectedViolation writes it); nil for any other reason.
// At most three are kept: they go into a comment.
func ProtectedPaths(reason string) []string {
	head, rest, ok := strings.Cut(reason, " changed protected paths; ")
	if !ok || strings.Contains(head, "\n") {
		return nil
	}
	_, rest, _ = strings.Cut(rest, "\n")
	var paths []string
	for _, line := range strings.Split(rest, "\n") {
		if !strings.HasPrefix(line, "  ") || len(paths) == 3 {
			break
		}
		paths = append(paths, strings.TrimSpace(line))
	}
	return paths
}

// FixBlocked is the note of a ticket whose fix run the guard stopped (PL06): what an operator
// changes, and that the ticket then goes on from its merge request.
func FixBlocked(paths []string) string {
	return "The fix run changed protected paths (" + strings.Join(paths, ", ") + ") and was stopped. " +
		"If the change is intended, make it yourself or remove the pattern from security.protected_paths, " +
		"then move the ticket back to the queue: the listener goes on with this merge request."
}

// MRLink is a merge request as a wiki link. url is built by Go from the project and the iid.
func MRLink(iid int, url string) string { return "[!" + strconv.Itoa(iid) + "|" + url + "]" }

// PipelineWaiting is the comment of a ticket that starts watching (SPEC §6).
func PipelineWaiting(link string) []string {
	return []string{"Merge request " + link + " opened; waiting for its pipeline."}
}

// PipelineLine is the line a merge request comment gets after a watch: the fixes made, and the note
// of a pipeline that did not simply pass. "" when there is nothing to say.
func PipelineLine(fixes int, note string) string {
	switch {
	case note != "":
		return "Pipeline: " + note + "."
	case fixes == 1:
		return "Pipeline fixed in 1 extra commit."
	case fixes > 1:
		return fmt.Sprintf("Pipeline fixed in %d extra commits.", fixes)
	}
	return ""
}

// JobLine is one failed job in a comment; URL is built by Go.
type JobLine struct {
	Job domain.PipelineJob
	URL string
}

// PipelineRed is the comment of a ticket whose pipeline stays red (SPEC §6): why no fix follows,
// and the failed jobs by name, stage and reason. Never a line of a job's log.
func PipelineRed(esc Escape, link string, fixes int, why string, jobs []JobLine) []string {
	head := "The pipeline of " + link + " is red"
	if fixes > 0 {
		head += fmt.Sprintf(" after %d fix attempt(s)", fixes)
	}
	body := []string{head + "."}
	if why != "" {
		body = append(body, text(esc, why))
	}
	for _, j := range jobs {
		line := "# [" + esc(j.Job.Name) + "|" + j.URL + "]"
		if j.Job.Stage != "" {
			line += " (stage " + esc(j.Job.Stage) + ")"
		}
		if j.Job.FailureReason != "" {
			line += ": " + esc(j.Job.FailureReason)
		}
		if j.Job.AllowFailure {
			line += ", allowed to fail"
		}
		body = append(body, line)
	}
	return body
}
