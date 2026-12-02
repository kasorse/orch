package action

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kasorse/orch/internal/domain"
)

func TestParseInvestigation_CapsTheCriteria(t *testing.T) {
	// 12 criteria: blanks, one of 1 KB of 2-byte runes, and more than the cap after it.
	long := strings.Repeat("é", 512)
	in := []string{"first", "", "  ", long, "third", "fourth", "fifth", "sixth", "seventh", "eighth", "ninth", "tenth"}
	raw, err := json.Marshal(map[string]any{"summary": "s", "steps": []string{"a"}, "acceptance_criteria": in})
	if err != nil {
		t.Fatal(err)
	}

	plan := parseInvestigation(string(raw))
	if got, want := len(plan.AcceptanceCriteria), maxAcceptanceCriteria; got != want {
		t.Fatalf("kept %d criteria, want %d: %q", got, want, plan.AcceptanceCriteria)
	}
	if plan.AcceptanceCriteria[0] != "first" || plan.AcceptanceCriteria[2] != "third" || plan.AcceptanceCriteria[7] != "eighth" {
		t.Errorf("criteria are not the first non-blank ones in order: %q", plan.AcceptanceCriteria)
	}
	cut := plan.AcceptanceCriteria[1]
	if len(cut) > maxCriterionBytes || !utf8.ValidString(cut) || !strings.HasPrefix(long, cut) {
		t.Errorf("the long criterion = %d bytes, valid UTF-8 %v; want a prefix of at most %d bytes on a rune boundary",
			len(cut), utf8.ValidString(cut), maxCriterionBytes)
	}
	for i, c := range plan.AcceptanceCriteria {
		if len(c) > maxCriterionBytes || !utf8.ValidString(c) {
			t.Errorf("criterion %d is %d bytes, valid UTF-8 %v", i, len(c), utf8.ValidString(c))
		}
	}
}

func TestParseInvestigation_CriteriaAreOptional(t *testing.T) {
	plan := parseInvestigation(`{"summary":"s","steps":["a"],"affected_files":[],"risks":[]}`)
	if plan.AcceptanceCriteria != nil {
		t.Errorf("criteria = %q, want none", plan.AcceptanceCriteria)
	}
	if blank := parseInvestigation(`{"summary":"s","acceptance_criteria":["", " "]}`); blank.AcceptanceCriteria != nil {
		t.Errorf("blank criteria = %q, want none", blank.AcceptanceCriteria)
	}
	if fallback := parseInvestigation("not json"); fallback.Summary != "not json" || fallback.AcceptanceCriteria != nil {
		t.Errorf("fallback = %+v", fallback)
	}
}

// root_cause is optional: it is read when the model gives it and absent otherwise, and the
// prose fallback never invents one.
func TestParseInvestigation_RootCauseIsOptional(t *testing.T) {
	with := parseInvestigation(`{"summary":"s","root_cause":"Put writes to a nil map in store.go","steps":["a"]}`)
	if with.RootCause != "Put writes to a nil map in store.go" {
		t.Errorf("root_cause = %q", with.RootCause)
	}
	if without := parseInvestigation(`{"summary":"s","steps":["a"]}`); without.RootCause != "" {
		t.Errorf("root_cause = %q, want none", without.RootCause)
	}
	if fallback := parseInvestigation("not json"); fallback.RootCause != "" {
		t.Errorf("fallback root_cause = %q, want none", fallback.RootCause)
	}
}

func TestCutRunes(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abc", 3, "abc"},
		{"abc", 2, "ab"},
		{"aé", 2, "a"}, // é is two bytes: cutting inside it steps back
		{"aé", 3, "aé"},
		{"日本", 4, "日"},
		{"日本", 0, ""},
	}
	for _, tc := range cases {
		if got := cutRunes(tc.in, tc.n); got != tc.want {
			t.Errorf("cutRunes(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

// Objections are capped like criteria, and only a review run's prompt asks for them.
func TestInvestigation_Objections(t *testing.T) {
	in := []map[string]any{{"thread": 1, "text": " "}}
	for i := range 12 {
		in = append(in, map[string]any{"thread": i + 1, "text": "  " + strings.Repeat("x", 2*maxObjectionBytes)})
	}
	raw, err := json.Marshal(map[string]any{"summary": "s", "steps": []string{"a"}, "objections": in})
	if err != nil {
		t.Fatal(err)
	}
	plan := parseInvestigation(string(raw))
	if len(plan.Objections) != maxObjections || len(plan.Objections[0].Text) != maxObjectionBytes || plan.Steps[0] != "a" {
		t.Fatalf("kept %d objections, the first %d bytes; steps %q", len(plan.Objections), len(plan.Objections[0].Text), plan.Steps)
	}
	// The shape before threads were numbered still parses: the plan is not lost.
	if old := parseInvestigation(`{"summary":"s","steps":["a"],"objections":["why"]}`); len(old.Objections) != 1 || old.Objections[0] != (domain.Objection{Text: "why"}) || old.Steps[0] != "a" {
		t.Fatalf("a bare string: %+v", old)
	}
	if p := BuildInvestigatePrompt(InvestigatePromptInput{Task: "t"}); strings.Contains(p, "objections") {
		t.Error("a run that is not a review run is asked for objections")
	}
	if p := BuildInvestigatePrompt(InvestigatePromptInput{Task: "t", Disputable: true}); !strings.Contains(p, `"objections": [{"thread": 1, "text": "..."}]`) || !strings.Contains(p, objectionsRule) {
		t.Error("a review run is not asked for objections")
	}
}

// Only a thread of the round can be disputed, once; the run stops only when all of them are.
func TestInvestigation_ThreadObjections(t *testing.T) {
	in := []domain.Objection{{Thread: 2, Text: "b"}, {Thread: 0, Text: "none"}, {Thread: 3, Text: "out"}, {Thread: 2, Text: "again"}}
	got := threadObjections(in, 2)
	if len(got) != 1 || got[0] != (domain.Objection{Thread: 2, Text: "b"}) || allDisputed(got, 2) {
		t.Fatalf("of 2 threads: %+v, all %v", got, allDisputed(got, 2))
	}
	if one := threadObjections([]domain.Objection{{Text: "a"}}, 1); len(one) != 1 || one[0].Thread != 1 || !allDisputed(one, 1) {
		t.Fatalf("a single thread's objection without its number: %+v", one)
	}
	if allDisputed(nil, 0) || !allDisputed([]domain.Objection{{Thread: 1, Text: "a"}}, 0) {
		t.Fatal("with the threads unknown any objection stops the run, none does not")
	}
}

// A disputed thread is out of the review's criteria, and implement and review are told about it.
func TestPrompts_DisputedThreads(t *testing.T) {
	plan := &domain.InvestigationArtifact{Summary: "s", AcceptanceCriteria: []string{"plan"},
		Objections: []domain.Objection{{Thread: 1, Text: "the label allows 63 bytes"}}}
	acceptance := []string{"Thread 1 (.gitlab-ci.yml:6) is addressed: x", "Thread 2 (k8s/a.yaml:1) is addressed: y", "Thread 10 is addressed: z"}
	if got := reviewCriteria(acceptance, plan); len(got) != 3 || got[0] != acceptance[1] || got[1] != acceptance[2] || got[2] != "plan" {
		t.Fatalf("criteria = %q", got)
	}
	want := "Disputed review threads:\n- Thread 1: the label allows 63 bytes\n"
	if p := BuildImplementPrompt(ImplementPromptInput{Task: "t", Plan: plan}); !strings.Contains(p, want+"Do not carry these threads out") {
		t.Errorf("implement prompt lacks the disputed threads")
	}
	if p := BuildReviewPrompt(ReviewPromptInput{Task: "t", Acceptance: acceptance, Plan: plan}); !strings.Contains(p, want+"They are left out") || strings.Contains(p, "Thread 1 (.gitlab-ci.yml:6) is addressed") {
		t.Errorf("review prompt: the disputed thread is judged or not named")
	}
}
