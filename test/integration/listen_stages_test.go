package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// listener.labels.stages (specs/listener-ticket/SPEC.md §2): a label picks the stages, as run --stage
// does; two labels that disagree run nothing.

var labelStagesTable = []string{"ai-quick: [implement, test]", "ai-explain: [investigation]"}

// A labelled ticket runs the label's stages: a manual decision, no classification request, the
// stages in the task file, and a merge request as for any run with development.
func TestListenStages_ALabelPicksTheStagesWithoutAClassification(t *testing.T) {
	env := newListenEnv(t, listenOptions{pPre: 0.85, labelStages: labelStagesTable})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing", "ai-quick")

	stderr := mustListen(t, env)

	runs := env.runs()
	if len(runs) != 1 || runs[0].Status != "completed" || runs[0].MR == nil || runs[0].MR.State != "created" {
		t.Fatalf("runs = %+v, want one completed run with its merge request\nstderr:\n%s", runs, stderr)
	}
	calls := invocationsOrNone(env.invocationsLog)
	if slices.Contains(calls, "decide-classify") || slices.Contains(calls, "investigate") || slices.Contains(calls, "review") {
		t.Errorf("calls = %v, want no classification and only the label's stages", calls)
	}
	if !slices.Contains(calls, "implement") {
		t.Errorf("calls = %v, want implement", calls)
	}

	data, err := os.ReadFile(filepath.Join(env.svc, ".orchestrator", "runs", runs[0].ID, "decision.json"))
	if err != nil {
		t.Fatal(err)
	}
	var decision struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal(data, &decision); err != nil || decision.Source != "manual" {
		t.Errorf("decision source = %q (%v), want manual", decision.Source, err)
	}

	task, err := os.ReadFile(filepath.Join(env.wd, ".orchestrator", "listener", "tasks", "PAY-12.1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(task), `"stages":["development","testing"]`) {
		t.Errorf("task file = %s, want the label's stages", task)
	}
	if got := env.jira.statusOf("PAY-12"); got != "Ready to Review" {
		t.Errorf("PAY-12 is in %q, want Ready to Review", got)
	}
}

// A ticket without such a label is decided as before, and its task file has no stages.
func TestListenStages_WithoutALabelTheTicketIsDecided(t *testing.T) {
	env := newListenEnv(t, listenOptions{pPre: 0.85, labelStages: labelStagesTable})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing")

	stderr := mustListen(t, env)

	if runs := env.runs(); len(runs) != 1 || runs[0].Status != "completed" {
		t.Fatalf("runs = %+v, want one completed run\nstderr:\n%s", runs, stderr)
	}
	if calls := invocationsOrNone(env.invocationsLog); !slices.Contains(calls, "decide-classify") {
		t.Errorf("calls = %v, want the classification", calls)
	}
	task, err := os.ReadFile(filepath.Join(env.wd, ".orchestrator", "listener", "tasks", "PAY-12.1.json"))
	if err != nil || strings.Contains(string(task), "stages") {
		t.Errorf("task file = %s (%v), want no stages", task, err)
	}
}

// Two labels with different sets: no run, no model call, blocked with a comment naming both.
func TestListenStages_TwoLabelsThatDisagreeBlockTheTicket(t *testing.T) {
	env := newListenEnv(t, listenOptions{pPre: 0.85, labelStages: labelStagesTable})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing", "ai-quick", "ai-explain")

	stderr := mustListen(t, env)

	if runs := env.runs(); len(runs) != 0 {
		t.Fatalf("runs = %+v, want none\nstderr:\n%s", runs, stderr)
	}
	if calls := invocationsOrNone(env.invocationsLog); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
	if got := env.jira.statusOf("PAY-12"); got != "Blocked" {
		t.Errorf("PAY-12 is in %q, want Blocked", got)
	}
	comments := env.jira.botComments("PAY-12")
	// The reason is plain text in the wiki: its "-" is escaped.
	if len(comments) != 1 || !strings.Contains(comments[0], `ai\-explain (investigation)`) || !strings.Contains(comments[0], `ai\-quick (development, testing)`) {
		t.Errorf("comments = %q, want one naming both labels and their stages", comments)
	}
	if e := env.state().Tickets["PAY-12"]; e.Outcome != "blocked" || e.Attempts != 0 {
		t.Errorf("state = %+v, want blocked without an attempt", e)
	}
}
