package listener

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kasorse/orch/internal/domain"
)

func TestAnswerGolden(t *testing.T) {
	stages := []domain.Stage{domain.StageResearch, domain.StageInvestigation}
	golden(t, "answer.golden", []string{
		Answer(testEscape, testRunID, stages, "Add subtracts.\r\n\r\n{code} [~admin]\n", true),
		Answer(testEscape, testRunID, stages[1:], "Use Redis.", false, "", "The ticket was moved."),
	})
}

func TestAnswerIsCutAtItsBoundWithALineNamingTheRun(t *testing.T) {
	stages := []domain.Stage{domain.StageInvestigation}
	cut := "\n(cut here; the whole answer is in run " + testRunID + ")"
	for name, answer := range map[string]string{
		"two-byte characters": strings.Repeat("é", MaxAnswerBytes),
		"escapes":             strings.Repeat("{", MaxAnswerBytes),
		"lines":               strings.Repeat("[x]\n", MaxAnswerBytes),
	} {
		t.Run(name, func(t *testing.T) {
			got := Answer(testEscape, testRunID, stages, answer, true, "", "after")
			if len(got) > MaxAnswerBytes || len(got) < MaxAnswerBytes-8 {
				t.Errorf("comment is %d bytes, want at most %d and close to it", len(got), MaxAnswerBytes)
			}
			if !utf8.ValidString(got) || !strings.HasPrefix(got, Marker+" Answer (run "+testRunID+", stages: investigation):\n") {
				t.Errorf("comment starts %q", got[:100])
			}
			if !strings.HasSuffix(got, cut+"\n\nafter") {
				t.Errorf("comment ends %q", got[len(got)-150:])
			}
			body, _, _ := strings.Cut(got, cut)
			if strings.HasSuffix(body, `\`) {
				t.Errorf("an escape was split: %q", body[len(body)-20:])
			}
		})
	}
}

func TestAnswerThatFitsIsWhole(t *testing.T) {
	head := Marker + " Answer (run " + testRunID + ", stages: investigation):\n"
	answer := strings.Repeat("a", MaxAnswerBytes-len(head))
	got := Answer(testEscape, testRunID, []domain.Stage{domain.StageInvestigation}, answer, true)
	if got != head+answer {
		t.Errorf("an answer of exactly the bound was changed: %d bytes, ends %q", len(got), got[len(got)-80:])
	}
}
