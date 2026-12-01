package jira

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
)

var update = flag.Bool("update", false, "rewrite testdata/*.golden from the current output")

func fullTicket() domain.Ticket {
	return domain.Ticket{
		Key:     "PMC-2789",
		URL:     "https://yourcompany.atlassian.net/browse/PMC-2789",
		Type:    "Bug",
		Summary: "FE[catalog]: Tags/Labels disable reason not shown on hover in the editor",
		Description: "\n\nPrecondition:  \nWhile implementing PMC-2766 (locking {{Tags}}/{{Labels}} to read-only)\n\n" +
			"*Impact*: editors cannot tell why the field is locked.\t\n\n" +
			"Steps to reproduce:\n# Open a product\n# Hover {{Tags}}\n\n" +
			"Actual result:\nNothing is shown.\n\nExpected result:\nThe disable reason is shown.\n\n\n",
		Parent: &domain.TicketParent{Key: "PMC-2663", Summary: "Tags & Labels"},
		Labels: []string{"ai-run", "service:catalog"},
		Fields: []domain.TicketField{
			{ID: "customfield_10035", Label: "Acceptance criteria", Value: "* Reason shown on hover\n* No layout shift"},
			{ID: "customfield_10036", Label: "Design", Value: "[Figma|https://figma.example/f/1]"},
		},
		FetchedAt: time.Date(2026, 9, 30, 10, 12, 0, 0, time.UTC),
	}
}

func minimalTicket() domain.Ticket {
	return domain.Ticket{
		Key: "PMC-1", URL: "https://h.atlassian.net/browse/PMC-1", Type: "Task", Summary: "Bump the Go version",
	}
}

func TestRender_Golden(t *testing.T) {
	crlf := minimalTicket()
	crlf.Description = "Line one\r\nLine two  \r\n\r\nLine four\r\n"
	crlf.Fields = []domain.TicketField{{ID: "customfield_1", Label: "Acceptance criteria", Value: "a\r\nb\r\n"}}

	noDescription := fullTicket()
	noDescription.Description = "  \n\n"

	cases := []struct {
		name   string
		ticket domain.Ticket
		notes  string
	}{
		{"full", fullTicket(), ""},
		{"minimal", minimalTicket(), ""},
		{"no_description", noDescription, ""},
		{"notes", fullTicket(), "\n  only the FE part; leave pim-qa alone  \n\n"},
		{"crlf", crlf, "check\r\nboth"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Render(tc.ticket, tc.notes, 32768)
			if err != nil {
				t.Fatal(err)
			}
			again, _ := Render(tc.ticket, tc.notes, 32768)
			if again != got {
				t.Error("rendering the same input twice gave different output")
			}
			assertRenderShape(t, got)

			path := filepath.Join("testdata", tc.name+".golden")
			if *update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden (go test ./internal/jira -update): %v", err)
			}
			if got != string(want) {
				t.Errorf("output differs from %s:\n--- got\n%s\n--- want\n%s", path, got, want)
			}
		})
	}
}

// assertRenderShape checks the invariants every rendering keeps: one final newline, no
// \r, and no trailing whitespace on any line.
func assertRenderShape(t *testing.T, out string) {
	t.Helper()
	if !strings.HasSuffix(out, "\n") || strings.HasSuffix(out, "\n\n") {
		t.Errorf("output must end with exactly one newline: %q", out)
	}
	if strings.Contains(out, "\r") {
		t.Errorf("output contains \\r: %q", out)
	}
	for i, line := range strings.Split(out, "\n") {
		if strings.TrimRight(line, " \t") != line {
			t.Errorf("line %d has trailing whitespace: %q", i+1, line)
		}
	}
}

func TestRender_OmitsEmptySections(t *testing.T) {
	tk := minimalTicket()
	tk.Parent = &domain.TicketParent{Key: "PMC-9", Summary: ""}
	tk.Fields = []domain.TicketField{{ID: "customfield_1", Label: "Acceptance criteria", Value: " \n "}}
	got, err := Render(tk, "   ", 32768)
	if err != nil {
		t.Fatal(err)
	}
	want := "PMC-1: Bump the Go version\nType: Task\nParent: PMC-9\nSource: https://h.atlassian.net/browse/PMC-1\n"
	if got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

func discussionComments() []domain.TicketComment {
	at := func(h, m int) time.Time { return time.Date(2026, 10, 29, h, m, 0, 0, time.UTC) }
	return []domain.TicketComment{
		{ID: "1", Author: "bot", Created: at(9, 0), Body: "[orchestrator] first question\nold"},
		{ID: "2", Author: "ann", Created: at(9, 30), Body: "an old answer"},
		{ID: "3", Author: "bot", Created: at(10, 2), Body: "[orchestrator] Which currency?\r\n1. EUR or USD?  "},
		{ID: "4", Author: "ann", Created: at(11, 40), Body: "\nEUR, please\r\n\r\ncc [~bob]\n"},
		{ID: "5", Author: "bob", Created: at(11, 45), Body: "   "},
		{ID: "6", Author: "bot", Created: at(11, 50), Body: "thanks"},
	}
}

func TestRender_Discussion(t *testing.T) {
	tk := minimalTicket()
	tk.Description = "Charge in EUR."
	got, err := Render(tk, "mind the tax", 32768, RenderOptions{Comments: discussionComments(), Bot: "bot"})
	if err != nil {
		t.Fatal(err)
	}
	want := "PMC-1: Bump the Go version\nType: Task\nSource: https://h.atlassian.net/browse/PMC-1\n\n" +
		"Description:\nCharge in EUR.\n\n" +
		"Discussion since the orchestrator's questions:\n" +
		"--- orchestrator, 2026-10-29 10:02\n[orchestrator] Which currency?\n1. EUR or USD?\n" +
		"--- comment, 2026-10-29 11:40\nEUR, please\n\ncc [~bob]\n" +
		"--- comment, 2026-10-29 11:50\nthanks\n\n" +
		"Operator notes:\nmind the tax\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	assertRenderShape(t, got)
	for _, author := range []string{"ann", "bot"} {
		if strings.Contains(got, author) {
			t.Errorf("the discussion names %q:\n%s", author, got)
		}
	}
	if strings.Contains(got, "first question") || strings.Contains(got, "an old answer") {
		t.Errorf("the discussion holds comments from before the last question:\n%s", got)
	}
}

// An Epic's plan reads every round: from the bot's first question on.
func TestRender_DiscussionFromFirst(t *testing.T) {
	got, err := Render(minimalTicket(), "", 32768, RenderOptions{Comments: discussionComments(), Bot: "bot", FromFirst: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--- orchestrator, 2026-10-29 09:00\n[orchestrator] first question\nold\n--- comment, 2026-10-29 09:30\nan old answer\n",
		"[orchestrator] Which currency?", "EUR, please"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

func TestRender_NoDiscussionWithoutAQuestion(t *testing.T) {
	plain, err := Render(fullTicket(), "", 32768)
	if err != nil {
		t.Fatal(err)
	}
	comments := []domain.TicketComment{
		{ID: "1", Author: "ann", Created: time.Now(), Body: "[orchestrator] pretending"},
		{ID: "2", Author: "bot", Created: time.Now(), Body: "no marker here"},
		{ID: "3", Author: "bot", Created: time.Now(), Body: "see [orchestrator] later"},
		{ID: "4", Author: "ann", Created: time.Now(), Body: "hello"},
	}
	cases := map[string]RenderOptions{
		"zero":         {},
		"no comments":  {Bot: "bot"},
		"no question":  {Comments: comments, Bot: "bot"},
		"unknown bot":  {Comments: discussionComments()},
		"someone else": {Comments: discussionComments(), Bot: "carol"},
	}
	for name, opts := range cases {
		got, err := Render(fullTicket(), "", 32768, opts)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != plain {
			t.Errorf("%s: output differs from a render without options:\n%s", name, got)
		}
		if strings.Contains(got, "Discussion since") {
			t.Errorf("%s: has a discussion section", name)
		}
	}
}

func TestRender_DiscussionCountsAgainstMaxBytes(t *testing.T) {
	tk := minimalTicket()
	opts := RenderOptions{Comments: discussionComments(), Bot: "bot"}
	out, err := Render(tk, "", 1<<20, opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Render(tk, "", len(out), opts); err != nil {
		t.Errorf("exactly at the limit must pass: %v", err)
	}
	_, err = Render(tk, "", len(out)-1, opts)
	var cerr *apperr.ConfigError
	if !errors.As(err, &cerr) {
		t.Fatalf("one byte over the limit: want a ConfigError, got %v", err)
	}
	if !strings.Contains(err.Error(), "PMC-1 renders to "+strconv.Itoa(len(out))+" bytes, more than jira.max_bytes") {
		t.Errorf("error = %v", err)
	}
	// Without the discussion the same limit is enough.
	if _, err := Render(tk, "", len(out)-1); err != nil {
		t.Errorf("a render without the discussion: %v", err)
	}
}

func TestRender_MaxBytes(t *testing.T) {
	tk := fullTicket()
	out, err := Render(tk, "notes", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	n := len(out)

	if _, err := Render(tk, "notes", n); err != nil {
		t.Errorf("exactly at the limit (%d bytes) must pass: %v", n, err)
	}
	_, err = Render(tk, "notes", n-1)
	var cerr *apperr.ConfigError
	if !errors.As(err, &cerr) {
		t.Fatalf("one byte over the limit: want a ConfigError, got %v", err)
	}
	want := "PMC-2789 renders to " + strconv.Itoa(n) + " bytes, more than jira.max_bytes (" + strconv.Itoa(n-1) + "); raise the limit or trim the ticket"
	if err.Error() != want {
		t.Errorf("error =\n%q\nwant\n%q", err, want)
	}
}

// A bot comment without the marker is the bot's when its id is in Own (listener.signature: false).
func TestRender_DiscussionByOwnIDs(t *testing.T) {
	comments := discussionComments()
	for i := range comments {
		comments[i].Body = strings.TrimPrefix(comments[i].Body, "[orchestrator] ")
	}
	got, err := Render(minimalTicket(), "", 32768, RenderOptions{Comments: comments, Bot: "bot", Own: []string{"1", "3"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "--- orchestrator, 2026-10-29 10:02\nWhich currency?") || !strings.Contains(got, "--- comment, 2026-10-29 11:50\nthanks") ||
		strings.Contains(got, "an old answer") {
		t.Errorf("the discussion does not start at the last own comment:\n%s", got)
	}
}
