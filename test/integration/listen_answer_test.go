package integration

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// An answer as the outcome (specs/listener-ticket/SPEC.md §2.3, MVP.md §51.18): a run without
// development ends its ticket done with the answer as its comment.

// A ticket labelled ai-explain runs the investigation alone and ends done with its answer, escaped,
// and with what looks like a secret redacted. No merge request, so nothing is watched or reviewed.
func TestListenAnswer_AnExplainTicketEndsDoneWithTheAnswer(t *testing.T) {
	startGitLabAPI(t)
	env := newListenEnv(t, listenOptions{pPre: 0.85, labelStages: labelStagesTable, pipeline: true, review: true})
	// Assembled at run time: a token-shaped literal would be flagged in this repository.
	secret := "AKIA" + "Q7ZP4RMXN2KD8WTB"
	writeResponse(t, os.Getenv("FAKE_RESPONSES_DIR"), "investigate", fmt.Sprintf(
		`{"summary": "s", "steps": [], "affected_files": [], "risks": [], "answer": "Add subtracts {instead}.\nThe key is %s here."}`, secret))
	env.jira.add("PAY-12", "Why does Add() subtract?", listenTask, "service:billing", "ai-explain")

	stderr := mustListen(t, env)

	runs := env.runs()
	if len(runs) != 1 || runs[0].Status != "completed" || runs[0].MR != nil {
		t.Fatalf("runs = %+v, want one completed run without a merge request\nstderr:\n%s", runs, stderr)
	}
	if calls := invocationsOrNone(env.invocationsLog); slices.Contains(calls, "decide-classify") || slices.Contains(calls, "implement") {
		t.Errorf("calls = %v, want no classification and no implement", calls)
	}
	comments := env.jira.botComments("PAY-12")
	want := "[orchestrator] Answer (run " + runs[0].ID + ", stages: investigation):\nAdd subtracts \\{instead\\}.\nThe key is "
	if len(comments) != 1 || !strings.HasPrefix(comments[0], want) || !strings.Contains(comments[0], "REDACTED") {
		t.Fatalf("comments = %q, want the answer, escaped and redacted\nstderr:\n%s", comments, stderr)
	}
	if strings.Contains(comments[0], secret) {
		t.Errorf("the comment carries the secret: %q", comments[0])
	}
	if got := env.jira.statusOf("PAY-12"); got != "Ready to Review" {
		t.Errorf("PAY-12 is in %q, want Ready to Review", got)
	}
	if e := env.state().Tickets["PAY-12"]; e.Phase != "finished" || e.Outcome != "done" || e.Attempts != 1 {
		t.Errorf("state = %+v, want finished, done, one attempt", e)
	}
}
