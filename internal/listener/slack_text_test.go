package listener

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

func testSlackResult(d Decision) SlackResult {
	r := SlackResult{Decision: d, RunID: testRunID, Cost: 1.234}
	r.MergeRequest = "https://gitlab.example.com/g/web/-/merge_requests/7"
	r.Verdict = "pass"
	r.Stages = []domain.Stage{domain.StageInvestigation}
	r.Answer = "The login uses OAuth.\nSee auth.go & session.go."
	r.Reason = "tests failed after 3 fixes"
	r.Failed = "go test ./..."
	r.Points = []string{"Which browsers?"}
	r.Assumed = []Assumption{{Question: "Keep the API?", Answer: "yes"}}
	return r
}

func testSlackPlan() SlackPlan {
	p := SlackPlan{RunID: testRunID, Complexity: "medium", Cost: 0.0123}
	p.Workflow = []domain.ActionType{domain.ActionInvestigate, domain.ActionImplement, domain.ActionTest, domain.ActionReview}
	p.Stages = []SlackPlanStage{
		{Stage: "research", Probability: 0.12, Threshold: 0.5, HasThreshold: true},
		{Stage: "development", Probability: 0.91, Threshold: 0.5, HasThreshold: true, Enabled: true},
		{Stage: "testing", Probability: 1, Enabled: true},
	}
	p.ExpiresAt = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	return p
}

// The outcome of every row of Decide's table.
func slackOutcomes(r func(Decision) SlackResult) []string {
	var out []string
	for _, o := range []RunOutcome{
		{ExitCode: ExitOK, MRCreated: true},
		{ExitCode: ExitOK, Answered: true},
		{ExitCode: ExitOK},
		{ExitCode: ExitWorkflow, FailureReason: domain.FailureTaskNeedsInput},
		{ExitCode: ExitWorkflow},
		{ExitCode: ExitNeeds},
		{ExitCode: ExitProvider},
		{ExitCode: ExitCancelled},
		{ExitCode: ExitError},
		{ExitCode: ExitConfig, FailureKind: FailureKindAuth},
	} {
		out = append(out, SlackOutcome(r(Decide(o))), "---")
	}
	return out
}

func TestSlackQueuedAndProgressGolden(t *testing.T) {
	p := testProgress()
	first := p
	first.Step, first.Action, first.Fixes, first.After, first.Branch = 0, domain.ActionInvestigate, 0, "", ""
	golden(t, "slack_progress.golden", []string{
		SlackQueuedText("web", 0), SlackQueuedText("web", 2), SlackQueuedText("", 0), "---",
		SlackProgressBody(p), "---",
		SlackProgressBody(first), "---",
		SlackProgressEnded(testRunID, ResultDone),
	})
}

func TestSlackOutcomeGolden(t *testing.T) {
	golden(t, "slack_outcome.golden", slackOutcomes(testSlackResult))
}

// A failure with nothing to say, and no review.
func TestSlackOutcomeEmptyGolden(t *testing.T) {
	golden(t, "slack_outcome_empty.golden", slackOutcomes(func(d Decision) SlackResult {
		return SlackResult{Decision: d, RunID: testRunID}
	}))
}

func TestSlackReaction(t *testing.T) {
	for _, tt := range []struct {
		o    RunOutcome
		want string
	}{
		{RunOutcome{ExitCode: ExitOK, MRCreated: true}, SlackReactionDone},
		{RunOutcome{ExitCode: ExitOK, Answered: true}, SlackReactionDone},
		{RunOutcome{ExitCode: ExitNeeds}, SlackReactionNeeds},
		{RunOutcome{ExitCode: ExitWorkflow, FailureReason: domain.FailureTaskNeedsInput}, SlackReactionFailed},
		{RunOutcome{ExitCode: ExitError}, SlackReactionFailed},
	} {
		if got := SlackReaction(tt.o.ExitCode, Decide(tt.o)); got != tt.want {
			t.Errorf("SlackReaction(%+v) = %q, want %q", tt.o, got, tt.want)
		}
	}
}

func TestSlackPlanGolden(t *testing.T) {
	golden(t, "slack_plan.golden", []string{SlackPlanText(testSlackPlan())})
}

func TestSlackQuestionsGolden(t *testing.T) {
	r := testSlackResult(Decision{})
	golden(t, "slack_questions.golden", []string{
		SlackQuestions(r.Points, r.Assumed, testRunID, 0), "---",
		SlackQuestions(nil, nil, testRunID, MaxSlackRounds),
	})
}

func TestSlackRepliesGolden(t *testing.T) {
	golden(t, "slack_replies.golden", []string{
		SlackRefusal(ErrSlackNoService, []string{"payments", "web"}),
		SlackRefusal(ErrSlackNoService, nil),
		SlackRefusal(ErrSlackEmpty, nil),
		SlackRefusal(ErrSlackForeignTicket, nil),
		SlackRefusal(ErrSlackTooLong, nil),
		SlackRefusal(errors.New("anything else"), nil),
		SlackNotAllowed(),
		SlackTicketBusy("PAY-12"),
		SlackRoundsSpent(),
		"---",
		SlackApproved("U0123456789"),
		SlackCancelled("U0123456789"),
		SlackForced("U0123456789"),
		SlackAnswered("U0123456789", 2),
		SlackExpired(),
		SlackClickRefused(SlackEntry{Phase: SlackFinished, Outcome: ResultExpired}),
		SlackClickRefused(SlackEntry{Phase: SlackFinished, Outcome: ResultCancelled}),
		SlackClickRefused(SlackEntry{Phase: SlackFinished, Outcome: ResultDone}),
		SlackClickRefused(SlackEntry{Phase: SlackQueued, ApprovedBy: "U0123456789"}),
		SlackClickRefused(SlackEntry{Phase: SlackRunning}),
	})
}

// The answer is cut at MaxSlackAnswer bytes, never inside an escape, with a line naming the run.
func TestSlackAnswerIsCut(t *testing.T) {
	r := testSlackResult(Decision{Comment: CommentAnswer, Transition: ResultDone})
	r.Answer = strings.Repeat("a<b ", 2000)
	got := SlackOutcome(r)
	lines := strings.Split(got, "\n")
	body := strings.Join(lines[1:len(lines)-2], "\n")
	if len(body) > MaxSlackAnswer || !strings.HasPrefix(lines[len(lines)-2], "(cut here; the whole answer is in run `"+testRunID+"`)") {
		t.Errorf("answer of %d bytes, lines %q", len(body), lines[len(lines)-2:])
	}
	if strings.Contains(body, "<") || strings.HasSuffix(body, "&") || strings.HasSuffix(body, "&l") || strings.HasSuffix(body, "&lt") {
		t.Errorf("the cut split an escape: …%q", body[len(body)-10:])
	}
}

func TestSlackWithAnswer(t *testing.T) {
	got, err := SlackWithAnswer("fix the page\n", " Chrome only \n")
	if err != nil || got != "fix the page\n\n"+SlackAnswerLine+"\nChrome only" {
		t.Errorf("SlackWithAnswer = %q, %v", got, err)
	}
	if _, err := SlackWithAnswer(strings.Repeat("a", MaxSlackText), "more"); !errors.Is(err, ErrSlackTooLong) {
		t.Errorf("an answer past the bound = %v", err)
	}
}

// No text carries a value from a person, a ticket or a model unescaped: each of them is fed a
// broadcast mention and a labelled link, and none comes out as Slack would read it.
func TestSlackTextsEscapeEveryValue(t *testing.T) {
	for _, bad := range []string{"<!channel>", "<http://x|y>"} {
		var texts []string

		p := testProgress()
		p.RunID, p.Service, p.Branch, p.Action, p.After = bad, bad, bad, domain.ActionType(bad), domain.ActionType(bad)
		texts = append(texts, SlackQueuedText(bad, 1), SlackProgressBody(p), SlackProgressEnded(bad, Result(bad)))
		p.Action = domain.ActionImplement
		texts = append(texts, SlackProgressBody(p))

		texts = append(texts, slackOutcomes(func(d Decision) SlackResult {
			r := SlackResult{Decision: d, RunID: bad, MergeRequest: bad, Verdict: bad, Reason: bad, Failed: bad}
			r.Stages, r.Answer, r.Points = []domain.Stage{domain.Stage(bad)}, bad+"\n"+bad, []string{bad}
			r.Assumed = []Assumption{{Question: bad, Answer: bad}}
			return r
		})...)
		long := SlackResult{Decision: Decision{Comment: CommentAnswer, Transition: ResultDone}, RunID: bad, Answer: strings.Repeat(bad, 1000)}
		texts = append(texts, SlackOutcome(long))

		plan := testSlackPlan()
		plan.RunID, plan.Complexity, plan.Workflow = bad, bad, []domain.ActionType{domain.ActionType(bad)}
		plan.Stages = []SlackPlanStage{{Stage: bad}}
		texts = append(texts, SlackPlanText(plan), SlackQuestions([]string{bad}, []Assumption{{Question: bad, Answer: bad}}, bad, 1))

		texts = append(texts,
			SlackRefusal(ErrSlackNoService, []string{bad}), SlackTicketBusy(bad),
			SlackApproved(bad), SlackCancelled(bad), SlackForced(bad), SlackAnswered(bad, 1),
			SlackClickRefused(SlackEntry{Phase: SlackPhase(bad)}),
			SlackClickRefused(SlackEntry{Phase: SlackFinished, Outcome: Result(bad)}),
			SlackClickRefused(SlackEntry{Phase: SlackQueued, Override: bad}),
		)
		for i, got := range texts {
			if strings.Contains(got, "<!") || strings.Contains(got, "<http") || strings.Contains(got, "|y>") {
				t.Errorf("text %d carries %q unescaped:\n%s", i, bad, got)
			}
		}
	}
}
