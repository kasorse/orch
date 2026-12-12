package app

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/persistence"
)

// The run's side of a Slack task (specs/slack-listener/SPEC.md §3.4, §6 step 1, §7.2): the task
// file's slack and clarify_override, the source the run records, and a plan approved in advance.

func slackTaskJSON(t *testing.T, mutate func(m map[string]any)) []byte {
	t.Helper()
	return listenerTaskJSON(t, func(m map[string]any) {
		delete(m, "key")
		delete(m, "url")
		delete(m, "fetched_at")
		m["description"] = "add a CSV export to the reports page"
		m["slack"] = map[string]any{"channel": "C0123456789", "ts": "1765270000.000100", "user": "U0123456789"}
		if mutate != nil {
			mutate(m)
		}
	})
}

func TestParseListenerTask_Slack(t *testing.T) {
	in, err := parseListenerTask(slackTaskJSON(t, nil))
	if err != nil {
		t.Fatalf("a Slack task without a ticket is refused: %v", err)
	}
	want := domain.SlackRef{Channel: "C0123456789", TS: "1765270000.000100", User: "U0123456789"}
	if in.Key != "" || in.Slack == nil || *in.Slack != want || in.ClarifyOverride != "" || in.clarifyOverride() != "" {
		t.Errorf("parsed = %+v", in)
	}

	// A ticket a Slack message named: the ticket's fields and the message.
	in, err = parseListenerTask(listenerTaskJSON(t, func(m map[string]any) {
		m["slack"] = map[string]any{"channel": "D0123456789", "ts": "1765270000.000100", "user": "W0123456789"}
		m["clarify_override"] = "U0AAAAAAAAA"
	}))
	if err != nil || in.Key != "PAY-12" || in.Slack == nil || in.clarifyOverride() != "slack:U0AAAAAAAAA" {
		t.Fatalf("a ticket named in Slack = %+v, %v", in, err)
	}

	tests := []struct {
		name   string
		mutate func(m map[string]any)
		want   string
	}{
		{"neither key nor slack", func(m map[string]any) { delete(m, "slack") }, "needs key or slack"},
		{"url without key", func(m map[string]any) { m["url"] = "https://jira.example.com/browse/PAY-12" }, "url and fetched_at are a ticket's"},
		{"fetched_at without key", func(m map[string]any) { m["fetched_at"] = "2026-10-29T10:02:00Z" }, "url and fetched_at are a ticket's"},
		{"bad channel", func(m map[string]any) { m["slack"].(map[string]any)["channel"] = "#general" }, "slack.channel"},
		{"bad ts", func(m map[string]any) { m["slack"].(map[string]any)["ts"] = "yesterday" }, "slack.ts"},
		{"bad user", func(m map[string]any) { m["slack"].(map[string]any)["user"] = "bob" }, "slack.user"},
		{"unknown slack field", func(m map[string]any) { m["slack"].(map[string]any)["token"] = "x" }, `"token" is not a field`},
		{"override not a user", func(m map[string]any) { m["clarify_override"] = "slack:U1" }, "clarify_override"},
		{"acceptance without key", func(m map[string]any) { m["acceptance"] = map[string]any{"instructions": "x"} }, "are a ticket's"},
		{"acceptance tests without key", func(m map[string]any) {
			m["acceptance_tests"] = map[string]any{"project": "g/tests", "branch": "b", "diff": "d"}
		}, "are a ticket's"},
		{"override without slack", func(m map[string]any) {
			delete(m, "slack")
			m["key"], m["url"], m["fetched_at"] = "PAY-12", "https://jira.example.com/browse/PAY-12", "2026-10-29T10:02:00Z"
			m["clarify_override"] = "U0123456789"
		}, "clarify_override comes from Slack"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseListenerTask(slackTaskJSON(t, tc.mutate))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("parseListenerTask() = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

// A Jira task file without the new fields writes and reads as before.
func TestListenerTask_TicketFileUnchanged(t *testing.T) {
	in := listenerTask{
		V: listenerTaskVersion, Key: "PAY-12", URL: "https://jira.example.com/browse/PAY-12",
		FetchedAt: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), Description: "the ticket", ScrubEnv: []string{"A"},
	}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"v":1,"key":"PAY-12","url":"https://jira.example.com/browse/PAY-12","fetched_at":"2026-12-04T10:00:00Z","description":"the ticket","scrub_env":["A"]}`; string(data) != want {
		t.Errorf("file = %s, want %s", data, want)
	}
}

func TestListenerTaskSource_Slack(t *testing.T) {
	ref := domain.SlackRef{Channel: "C0123456789", TS: "1765270000.000100", User: "U0123456789"}
	src := listenerTaskSource(listenerTask{Slack: &ref, ClarifyOverride: "U0123456789"})
	if want := (domain.TaskSource{Kind: domain.TaskSourceSlack, Slack: &ref}); !reflect.DeepEqual(*src, want) || src.Slack == &ref {
		t.Errorf("source = %+v, want %+v with its own copy of the message", *src, want)
	}

	fetched := time.Date(2026, 10, 29, 10, 2, 0, 0, time.UTC)
	src = listenerTaskSource(listenerTask{Key: "PAY-12", URL: "https://jira.example.com/browse/PAY-12", FetchedAt: fetched, Slack: &ref})
	if src.Kind != domain.TaskSourceJira || !src.Listener || src.Key != "PAY-12" || src.Slack == nil || *src.Slack != ref {
		t.Errorf("a ticket named in Slack = %+v, want kind jira, listener, the key and the message", *src)
	}
}

// Both sources pass run.json's strict validation, and a wrong one is refused.
func TestListenerTaskSource_Slack_RunJSONRoundTrip(t *testing.T) {
	ref := domain.SlackRef{Channel: "C0123456789", TS: "1765270000.000100", User: "U0123456789"}
	fetched := time.Date(2026, 10, 29, 10, 2, 0, 0, time.UTC)
	for _, in := range []listenerTask{
		{Slack: &ref},
		{Key: "PAY-12", URL: "https://jira.example.com/browse/PAY-12", FetchedAt: fetched, Slack: &ref},
	} {
		store := persistence.NewStore(t.TempDir())
		run, err := store.NewRun(domain.Task{Description: "x", Source: listenerTaskSource(in), CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.LoadRun(run.ID)
		if err != nil {
			t.Fatalf("%s source does not load: %v", run.Task.Source.Kind, err)
		}
		if !reflect.DeepEqual(got.Task.Source.Slack, &ref) {
			t.Errorf("slack read back = %+v", got.Task.Source.Slack)
		}
	}

	for name, src := range map[string]domain.TaskSource{
		"slack kind without slack":   {Kind: domain.TaskSourceSlack},
		"slack kind with a key":      {Kind: domain.TaskSourceSlack, Key: "PAY-12", Slack: &ref},
		"slack kind marked listener": {Kind: domain.TaskSourceSlack, Listener: true, Slack: &ref},
		"bad channel":                {Kind: domain.TaskSourceSlack, Slack: &domain.SlackRef{Channel: "x", TS: ref.TS, User: ref.User}},
		"slack on run --jira":        {Kind: domain.TaskSourceJira, Key: "PAY-12", URL: "https://j.example/browse/PAY-12", FetchedAt: fetched, Slack: &ref},
	} {
		store := persistence.NewStore(t.TempDir())
		run, err := store.NewRun(domain.Task{Description: "x", Source: &src, CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.LoadRun(run.ID); err == nil {
			t.Errorf("%s: loaded, want it refused", name)
		}
	}
}

// askingPrompter counts the questions it is asked and answers each "c" (cancel).
type askingPrompter struct{ asked int }

func (p *askingPrompter) Ask(string) (string, error) {
	p.asked++
	return "c", nil
}

// A plan approved by its caller asks nothing and stops after the decision, pending and resumable
// (specs/slack-listener/SPEC.md §6 step 1); without the approval the same plan asks, as today.
func TestExecuteWorkflow_PlanApprovedInAdvance(t *testing.T) {
	s, dir, out := worktreeSession(t, true, implementTest)
	prompter := &askingPrompter{}
	s.prompter = prompter
	err := executeWorkflow(t.Context(), s, tailOptions{mode: domain.ModePlan, approved: true})
	if err != nil {
		t.Fatalf("executeWorkflow = %v", err)
	}
	if prompter.asked != 0 {
		t.Errorf("asked %d questions, want none", prompter.asked)
	}
	saved, err := s.store.LoadRun(s.run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Mode != domain.ModePlan || saved.Status != domain.RunPending || len(saved.Executions) != 0 || saved.Worktree != nil {
		t.Errorf("saved run: mode %q, status %q, %d executions, worktree %+v; want a pending plan, nothing run", saved.Mode, saved.Status, len(saved.Executions), saved.Worktree)
	}
	if !strings.Contains(out.String(), "Plan approved") {
		t.Errorf("output lacks the plan line:\n%s", out.String())
	}
	if status := gitIn(t, dir, "status", "--porcelain"); status != "" {
		t.Errorf("the tree changed:\n%s", status)
	}

	s, _, _ = worktreeSession(t, true, implementTest)
	prompter = &askingPrompter{}
	s.prompter = prompter
	err = executeWorkflow(t.Context(), s, tailOptions{mode: domain.ModePlan})
	if prompter.asked != 1 || !errors.Is(err, context.Canceled) {
		t.Errorf("without the approval: asked %d, err %v; want the question and a cancel", prompter.asked, err)
	}
}

// review honours the approval only with a mode: an approved run with none still asks.
func TestReview_ApprovedNeedsAMode(t *testing.T) {
	mode, ok, err := review(&session{}, domain.ModePlan, tailOptions{approved: true})
	if mode != domain.ModePlan || !ok || err != nil {
		t.Errorf("review = %q, %v, %v; want plan, approved", mode, ok, err)
	}
	prompter := &askingPrompter{}
	s, _, _ := worktreeSession(t, true, implementTest)
	s.prompter = prompter
	if _, ok, _ := review(s, "", tailOptions{approved: true}); ok || prompter.asked != 1 {
		t.Errorf("approved without a mode: approved %v after %d questions, want the question asked", ok, prompter.asked)
	}
}
