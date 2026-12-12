package listener

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

// The texts a Slack thread shows (specs/slack-listener/SPEC.md §5, §6, §7), worded as
// feat/slackbridge's formatResult, formatPlan and formatNeedsInput were. Every text is Go's: each
// value from a person, a ticket or a model goes through SlackEscape, so it can neither mention
// anyone nor make a link; a code value is in backticks with its backticks removed. A model's text
// (an answer) is redacted by the caller (secretscan.Redact) before it gets here.

// MaxSlackAnswer bounds the escaped answer a thread gets; the whole answer stays in the run.
const MaxSlackAnswer = 3000

// SlackAnswerLine is the line under which a reply in the thread is added to the task's text
// (SPEC §7.1).
const SlackAnswerLine = "Answer in the thread:"

// The reactions on the message that started a task (SPEC §5.2, §5.3).
const (
	SlackReactionQueued = "eyes"
	SlackReactionDone   = "white_check_mark"
	SlackReactionNeeds  = "warning"
	SlackReactionFailed = "x"
)

var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// SlackEscape writes s so that Slack reads it as plain text: no mention, no link, no command.
func SlackEscape(s string) string { return slackEscaper.Replace(s) }

// slackCode is a one-line value in backticks: escaped, its own backticks removed.
func slackCode(s string) string {
	return "`" + SlackEscape(oneLine(strings.ReplaceAll(s, "`", ""))) + "`"
}

// slackText is a one-line value as prose: bounded, escaped.
func slackText(s string) string { return text(SlackEscape, s) }

// slackRun is a run id in backticks.
func slackRun(runID string) string { return slackCode(runID) }

// slackUser mentions a user by a valid ID, and quotes anything else.
func slackUser(id string) string {
	if ValidSlackUser(id) {
		return "<@" + id + ">"
	}
	return slackCode(id)
}

// slackIssue is an issue key as plain text, anything else quoted.
func slackIssue(key string) string {
	if domain.ValidTicketKey(key) {
		return key
	}
	return slackCode(key)
}

// slackURL is a link to an http(s) URL with nothing that could close or relabel it, or the value
// quoted when it is not such a URL.
func slackURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		strings.ContainsAny(raw, "<>| \t\n\r") {
		return slackCode(raw)
	}
	return "<" + SlackEscape(raw) + ">"
}

// slackService is a service name in bold.
func slackService(s string) string {
	return "*" + SlackEscape(oneLine(strings.ReplaceAll(s, "*", ""))) + "*"
}

// SlackQueuedText is the reply to a message that became a task: the service it waits for and how many
// tasks of that service are ahead. An empty service is one the ticket's labels will name.
func SlackQueuedText(service string, ahead int) string {
	if service == "" {
		return "Queued."
	}
	if ahead <= 0 {
		return "Queued for " + slackService(service) + "."
	}
	return fmt.Sprintf("Queued for %s, %d ahead.", slackService(service), ahead)
}

// SlackProgressBody is ProgressBody in Slack's form: the run, its service and attempt, the step, the
// fix count and the branch. The same p always gives the same bytes.
func SlackProgressBody(p Progress) string {
	step := fmt.Sprintf("Step %d of %d: %s", p.Step+1, p.Steps, SlackEscape(string(p.Action)))
	if p.Action == domain.ActionImplement && p.Fixes > 0 {
		fix := fmt.Sprintf("fix %d", p.Fixes)
		if p.After != "" {
			fix += " after " + SlackEscape(string(p.After))
		}
		step += " (" + fix + ")"
	}
	step += "."
	if p.Branch != "" {
		step += " Branch: " + slackCode(p.Branch) + "."
	}
	return strings.Join([]string{
		fmt.Sprintf("In progress: run %s in %s, attempt %d of %d.", slackRun(p.RunID), slackService(p.Service), p.Attempt, p.MaxAttempts),
		step,
		"Updated " + p.At.UTC().Format("2006-01-02 15:04") + " UTC.",
	}, "\n")
}

// SlackProgressEnded is the last edit of the progress message: one line naming the run and its
// outcome. The outcome message follows it.
func SlackProgressEnded(runID string, outcome Result) string {
	return fmt.Sprintf("Run %s ended: %s.", slackRun(runID), SlackEscape(string(outcome)))
}

// SlackResult is what the outcome message of a run is made from: Decide's decision and what the
// run left.
type SlackResult struct {
	Decision Decision
	RunID    string
	// MergeRequest is the URL of the merge request the run opened.
	MergeRequest string
	// Verdict is the review's verdict, "" without one.
	Verdict string
	// Stages and Answer are a run without implement: the stages it ran and its answer, redacted.
	Stages []domain.Stage
	Answer string
	// Reason is why the run did not deliver, or the error it ended with; Failed the last test or
	// check that failed.
	Reason string
	Failed string
	// Points and Assumed are the open points and the assumptions of a task that stayed unclear.
	Points  []string
	Assumed []Assumption
	// Rounds are the answers the task took so far.
	Rounds int
	// Cost is the run's cost in USD.
	Cost float64
}

// SlackReaction is the reaction of a run's outcome: done, needs a person (exit 6), or not done.
func SlackReaction(exitCode int, d Decision) string {
	switch {
	case exitCode == ExitNeeds:
		return SlackReactionNeeds
	case d.Transition == ResultDone:
		return SlackReactionDone
	}
	return SlackReactionFailed
}

// slackWord is the outcome's word, first in the outcome message.
func slackWord(r Result) string {
	switch r {
	case ResultDone:
		return "*Done*"
	case ResultBlocked:
		return "*Needs input*"
	case ResultRetry:
		return "*Not finished*"
	case ResultNone:
		return "*Interrupted*"
	case ResultCancelled:
		return "*Cancelled*"
	case ResultExpired:
		return "*Expired*"
	}
	return "*Failed*"
}

// SlackOutcome is the outcome message of a run (SPEC §5.3): the result's word, the merge request's
// link or why there is none, the review verdict, the answer of a run without implement, the
// failure, the cost and the run.
func SlackOutcome(r SlackResult) string {
	word := slackWord(r.Decision.Transition)
	var lines []string
	switch r.Decision.Comment {
	case CommentMergeRequest:
		if strings.TrimSpace(r.MergeRequest) == "" {
			lines = append(lines, word+": the merge request is open; the push did not report its link.")
		} else {
			lines = append(lines, word+": merge request "+slackURL(r.MergeRequest)+".")
		}
	case CommentAnswer:
		return slackAnswer(r)
	case CommentNeedsInput:
		return SlackQuestions(r.Points, r.Assumed, r.RunID, r.Rounds)
	case CommentFailure:
		reason := r.Reason
		if strings.TrimSpace(reason) == "" {
			reason = "the run ended without a merge request"
		}
		lines = append(lines, word+": the run did not deliver: "+slackText(reason))
		if strings.TrimSpace(r.Failed) != "" {
			lines = append(lines, "Last failure: "+slackText(r.Failed))
		}
	case CommentError:
		reason := r.Reason
		if strings.TrimSpace(reason) == "" {
			reason = "the run ended with an error that was not reported"
		}
		lines = append(lines, word+": the run ended with an error: "+slackText(reason))
	default:
		switch {
		case r.Decision.Stop:
			lines = append(lines, word+": a credential was refused; the listener stops, and the run is resumed when it starts again.")
		case r.Decision.Transition == ResultRetry:
			lines = append(lines, word+": the run stopped on a provider failure; it is tried again later.")
		default:
			lines = append(lines, word+": the run was cut off; it is resumed when the listener starts again.")
		}
	}
	if r.Verdict != "" {
		lines = append(lines, "Review: "+slackText(r.Verdict)+".")
	}
	lines = append(lines, slackCostLine(r.Cost, r.RunID))
	return strings.Join(lines, "\n")
}

// SlackNotRun is the outcome message of a task that ended before any run: the result's word and why
// (the service or the project is not named, the checkout is refused, the ticket is too long).
func SlackNotRun(r Result, reason string) string {
	if strings.TrimSpace(reason) == "" {
		reason = "no reason was recorded"
	}
	return slackWord(r) + ": the task did not run: " + slackText(reason)
}

// slackCostLine is the last line of an outcome: its cost and its run.
func slackCostLine(cost float64, runID string) string {
	return fmt.Sprintf("Cost $%.2f, run %s.", cost, slackRun(runID))
}

// slackAnswer is the outcome of a run without implement: a first line naming the run and its stages,
// the answer escaped line by line and cut at MaxSlackAnswer bytes with a line naming the run, then
// the cost.
func slackAnswer(r SlackResult) string {
	stages := stageNames(r.Stages)
	if stages == "" {
		stages = "none"
	}
	head := fmt.Sprintf("%s: the answer (run %s, stages: %s):", slackWord(r.Decision.Transition), slackRun(r.RunID), SlackEscape(stages))
	answer := strings.TrimRight(strings.ReplaceAll(r.Answer, "\r\n", "\n"), " \t\n")
	if strings.TrimSpace(answer) == "" {
		answer = "(the run left no answer)"
	}
	lines := strings.Split(answer, "\n")
	for i, l := range lines {
		lines[i] = SlackEscape(l)
	}
	body := strings.Join(lines, "\n")
	if len(body) > MaxSlackAnswer {
		cut := fmt.Sprintf("(cut here; the whole answer is in run %s)", slackRun(r.RunID))
		body = escapedPrefix(SlackEscape, answer, MaxSlackAnswer-len(cut)-1) + "\n" + cut
	}
	return head + "\n" + body + "\n" + slackCostLine(r.Cost, r.RunID)
}

// SlackPlanStage is one stage of a plan as decision.json has it.
type SlackPlanStage struct {
	Stage       string
	Probability float64
	// Threshold is the stage's threshold; HasThreshold is false for a stage not asked.
	Threshold    float64
	HasThreshold bool
	Enabled      bool
}

// SlackPlan is what the plan message of mode: approve is made from (SPEC §6).
type SlackPlan struct {
	RunID      string
	Workflow   []domain.ActionType
	Complexity string
	Stages     []SlackPlanStage
	// Cost is the decision's cost in USD.
	Cost      float64
	ExpiresAt time.Time
}

// SlackPlanText is the plan message, posted with Run and Cancel: the workflow, the complexity, each
// stage's probability and threshold, the decision's cost, the run and until when it waits.
func SlackPlanText(p SlackPlan) string {
	actions := make([]string, len(p.Workflow))
	for i, a := range p.Workflow {
		actions[i] = SlackEscape(oneLine(string(a)))
	}
	workflow := strings.Join(actions, " → ")
	if workflow == "" {
		workflow = "none"
	}
	complexity := p.Complexity
	if complexity == "" {
		complexity = "not decided"
	}
	lines := []string{
		"*Plan* of run " + slackRun(p.RunID) + ":",
		"Workflow: " + workflow + ".",
		"Complexity: " + slackText(complexity) + ".",
	}
	if len(p.Stages) > 0 {
		lines = append(lines, "Stages:")
	}
	for _, s := range p.Stages {
		line := fmt.Sprintf("• %s: %.2f", slackText(s.Stage), s.Probability)
		if s.HasThreshold {
			line += fmt.Sprintf(" (threshold %.2f)", s.Threshold)
		}
		if s.Enabled {
			line += ", on"
		} else {
			line += ", off"
		}
		lines = append(lines, line)
	}
	lines = append(lines,
		fmt.Sprintf("Decision cost $%.2f.", p.Cost),
		"Press Run to start it or Cancel to drop it, until "+p.ExpiresAt.UTC().Format("2006-01-02 15:04")+" UTC.",
	)
	return strings.Join(lines, "\n")
}

// SlackQuestions is the message of a task that stayed unclear (SPEC §7.1), posted with Run anyway:
// the open points, numbered, the assumptions the run would have made, and how to go on. rounds are
// the answers the task took so far.
func SlackQuestions(points []string, assumed []Assumption, runID string, rounds int) string {
	lines := []string{"The task is not clear enough to start. Open points:"}
	if len(points) == 0 {
		lines = append(lines, "No single point was left open, but the task is still rated unclear.")
	}
	for i, p := range points {
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, slackText(p)))
	}
	if len(assumed) > 0 {
		lines = append(lines, "Assumed, confirm or correct:")
		for i, a := range assumed {
			lines = append(lines, fmt.Sprintf("%d. %s Assumed: %s", i+1, slackText(a.Question), slackText(a.Answer)))
		}
	}
	if rounds < MaxSlackRounds {
		lines = append(lines, fmt.Sprintf("Answer in this thread (answer %d of %d), or press Run anyway to run it with the assumptions.", rounds+1, MaxSlackRounds))
	} else {
		lines = append(lines, "No more answers are taken: press Run anyway to run it with the assumptions, or start a new message.")
	}
	lines = append(lines, "Run "+slackRun(runID)+".")
	return strings.Join(lines, "\n")
}

// SlackWithAnswer is the task's text with a reply from its thread added under SlackAnswerLine, or an
// error when the text would be longer than MaxSlackText.
func SlackWithAnswer(text, answer string) (string, error) {
	out := strings.TrimRight(text, "\n ") + "\n\n" + SlackAnswerLine + "\n" + strings.TrimSpace(answer)
	if len(out) > MaxSlackText {
		return "", fmt.Errorf("%w: %d bytes with the answer, at most %d", ErrSlackTooLong, len(out), MaxSlackText)
	}
	return out, nil
}

// The updates of the message with the buttons (SPEC §6, §7.2).

// SlackApproved replaces a plan's buttons once Run was pressed.
func SlackApproved(user string) string {
	return "Approved by " + slackUser(user) + "; the run goes on."
}

// SlackCancelled replaces a plan's buttons once Cancel was pressed.
func SlackCancelled(user string) string { return "Cancelled by " + slackUser(user) + "." }

// SlackForced replaces the questions' button once Run anyway was pressed.
func SlackForced(user string) string {
	return "Run anyway by " + slackUser(user) + ": the next run goes on with the open points as they are."
}

// SlackAnswered replaces the questions' button once a reply in the thread was taken as answer round
// of MaxSlackRounds.
func SlackAnswered(user string, round int) string {
	return fmt.Sprintf("Answered by %s (answer %d of %d): the task runs again with the answer.", slackUser(user), round, MaxSlackRounds)
}

// SlackExpired replaces the buttons of a plan or a question nobody answered in time.
func SlackExpired() string {
	return "Expired: nobody answered in time. Start a new message to run it again."
}

// SlackClickRefused replaces the buttons of a task that was decided already: a second click, or a
// click on an expired or finished task.
func SlackClickRefused(e SlackEntry) string {
	switch {
	case e.Phase == SlackFinished && e.Outcome == ResultExpired:
		return "This task expired: start a new message to run it again."
	case e.Phase == SlackFinished && e.Outcome == ResultCancelled:
		return "This task was cancelled."
	case e.Phase == SlackFinished:
		return "This task is finished: " + SlackEscape(string(e.Outcome)) + "."
	case e.ApprovedBy != "" || e.Override != "":
		who := e.ApprovedBy
		if who == "" {
			who = e.Override
		}
		return "This task was already taken on by " + slackUser(who) + "."
	}
	return "This task is " + SlackEscape(string(e.Phase)) + ": nothing to decide now."
}

// The refusals: each is one reply in the message's thread.

// SlackRefusal is the reply to a message ParseSlack refused. known are the services a message may
// name. An error that is not ParseSlack's gets a reply that quotes nothing of it.
func SlackRefusal(err error, known []string) string {
	switch {
	case errors.Is(err, ErrSlackNoService):
		const how = "Name the service first, as `&lt;service&gt;: &lt;task&gt;`"
		if len(known) == 0 {
			return how + "; no service is known yet."
		}
		names := make([]string, len(known))
		for i, k := range known {
			names[i] = slackCode(k)
		}
		return how + ". Known services: " + strings.Join(names, ", ") + "."
	case errors.Is(err, ErrSlackEmpty):
		return "The message has no task: write what to do, or name a ticket."
	case errors.Is(err, ErrSlackForeignTicket):
		return "The ticket link is not to this listener's Jira: write the issue key instead."
	case errors.Is(err, ErrSlackTooLong):
		return fmt.Sprintf("The task is longer than %d KiB: put it in a ticket and name the ticket.", MaxSlackText>>10)
	}
	return "The message was not taken as a task."
}

// SlackNotAllowed is the one reply to a person not in listener.slack.users.
func SlackNotAllowed() string {
	return "Only the users in listener.slack.users start a run here: ask the operator to add your user ID."
}

// SlackTicketBusy is the reply to a message naming a ticket the Jira flow has in progress (SPEC §3.3).
func SlackTicketBusy(key string) string {
	return "The listener is running " + slackIssue(key) + " from Jira: its outcome is written on the ticket."
}

// SlackRoundsSpent is the reply to an answer after MaxSlackRounds of them.
func SlackRoundsSpent() string {
	return fmt.Sprintf("This task took its %d answers: press Run anyway, or start a new message.", MaxSlackRounds)
}
