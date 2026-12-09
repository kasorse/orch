package action

import (
	"fmt"
	"slices"
	"strings"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/verify"
)

// Every Build*Prompt function starts with a literal "ACTION: <name>" first line, which
// doubles as the routing marker fake executables grep on in integration tests. The task is
// always embedded through taskBlock, repository data through fence.

// readOnlyRule is shared by every read-only stage prompt: research and investigation
// inspect, they never change the repository.
const readOnlyRule = "This is a read-only step: do not create, modify or delete any files in the repository."

// finalAnswerRule is appended when the step is the workflow's last read-only step and
// no development follows (TASKS.md В4): its answer is what the user gets back.
// summaryShortRule asks every stage for a one-line "summary_short" next to "summary", for
// an operator skimming the run.
const summaryShortRule = `"summary_short" is "summary" in one line of at most 72 characters, without a trailing period.`

// acceptanceCriteriaRule tells investigate what a criterion is (specs/quality/SPEC.md §4.2).
// parseInvestigation enforces the same cap.
const acceptanceCriteriaRule = `"acceptance_criteria" lists what must be true of the result for the task to be done. ` +
	`Each criterion is one observable, checkable statement about the result, for example ` +
	`"function X returns ErrEmpty for an empty input" or "` + "`go test ./internal/store`" + ` passes". ` +
	`Give at most 8; write none rather than vague ones.`

// rootCauseRule tells investigate what "root_cause" is (specs/clarify): the analysis that the
// analysis stage used to give, now one field of the investigation's artifact.
const rootCauseRule = `"root_cause" is the cause of the behaviour the task describes, found in the code: ` +
	`what goes wrong, where (file and function) and why. Give it when the task is about a defect or an ` +
	`unexpected behaviour; leave the key out when the task asks for something new and there is no cause to find.`

// implementSummaryShortRule is implement's variant: its "summary_short" becomes the
// commit message offered at the end of the run (MVP.md §42.2).
const implementSummaryShortRule = `"summary_short" is one line of at most 72 characters, without a trailing period, ` +
	`saying what the change does in the imperative mood (for example "Exclude HTTP 404 from retries"): ` +
	`it becomes the commit message.`

// implementCommitTypeRule asks for the Conventional Commit type of the commit header
// (specs/delivery/SPEC.md §4.1); domain.CommitTypes is the same list.
const implementCommitTypeRule = `"commit_type" is one of feat, fix, refactor, perf, test, docs, build, ci, chore: ` +
	`the kind of the whole change.`

// conventionsFiles are where a repository writes down how a change is finished. The task
// rarely says it; implement is told to follow them and review to check them, so a missed
// update goes back to implement instead of needing a stage of its own.
const conventionsFiles = `the repository's own instructions (CLAUDE.md, AGENTS.md, CONTRIBUTING.md, ` +
	`and the README of the specification or task list the task comes from)`

// implementConventionsRule asks implement to finish the change the way the repository says.
const implementConventionsRule = `Finish the change the way ` + conventionsFiles + ` say a change is finished: ` +
	`update the documentation the change makes out of date, and the task tracking they require ` +
	`(for example marking the task done), as part of this change.`

// implementParallelRule asks for independent tool calls in one turn: every turn resends the
// whole session, so a step of hundreds of one-call turns grows slow and costly as it goes.
const implementParallelRule = `Make independent tool calls together, in one message: read all the files you need at once, ` +
	`run several searches at once, and edit different files in one message when no edit depends on the result of another. ` +
	`One call per message is only for a call that needs the previous result.`

// reviewConventionsRule asks review to check the same, and says what a miss weighs.
const reviewConventionsRule = `Also check the change against ` + conventionsFiles + `. ` +
	`A documentation or task-tracking update they require for this change and the diff lacks is a missed requirement of the task (high). ` +
	`Other documentation the change leaves out of date is medium.

`

// implementOperatorRule tells implement what it cannot do: its authority (edit) has no
// shell, and the test command is the only thing the run executes (MVP.md §17, §38). A step
// that needs anything else is the operator's, reported rather than claimed done.
// implementPlanFilesRule points the first attempt at the plan's files: the plan already explored
// the repository, and an implement session that surveys it again spends most of its turns there.
const implementPlanFilesRule = `Start from the files listed under "Affected files (from plan)": read them first and make the change there. ` +
	`The plan was made from this repository, so do not survey it again; open another file only for what those files ` +
	`do not answer (a caller, a type, a test helper), and where the plan turns out to be wrong, follow the code.`

const implementOperatorRule = `You can read and edit files; you cannot run commands, use installed tools or reach the network. ` +
	`After you, the orchestrator runs the configured test command from the repository root, and nothing else. ` +
	`A step the task or the repository's instructions require that needs running something else (a check against an ` +
	`installed tool, a build, lint or format gate the test command does not run) is left to the operator: never claim ` +
	`it was done, name it in "summary" as left to the operator, and leave the task tracking that waits on it open.`

// reviewOperatorRule keeps review from failing on what another implement attempt cannot do:
// sent back as high, such a step loops until max_fix_iterations. It also keeps the reviewer
// from reading more into the test result than the command covers. Tracking that waits on the
// test command is the operator's too: implement runs before the tests and cannot tick it honestly.
const reviewOperatorRule = `Implement can only read and edit files: it cannot run commands, use installed tools or reach the network. ` +
	`The run executes nothing but the test command shown under "Latest test result", from the repository root; ` +
	`do not assume it covers what it does not run (another module, a linter, a formatter, a live check). ` +
	`A requirement that can only be met by running something else cannot be fixed by another implementation attempt: ` +
	`report it as medium with "operator: " at the start of its description, never as critical or high. ` +
	`The same holds for task tracking left open because it waits on such a step, or on the test command itself: ` +
	`implement edits before the tests run and cannot know their result, so tracking that waits on a gate is the operator's ` +
	`to close, even when the latest test result passed. ` +
	`A claim in the diff or the implementation summary that such a step was done is not evidence that it was.

`

// AcceptanceWriteRule is Go's rule for the run that writes a ticket's acceptance tests in the
// tests' repository (specs/acceptance/SPEC.md §2.1), written after the ticket in every stage
// that takes the task.
const AcceptanceWriteRule = "Write or change the end-to-end tests that prove this ticket. Do not change the service; " +
	"you cannot see it. Report every test method you wrote or changed in `acceptance_tests`."

// implementAcceptanceTestsRule is what "acceptance_tests" holds (specs/acceptance/SPEC.md §3); the
// listener checks the same against the run's diff.
const implementAcceptanceTestsRule = `"acceptance_tests" lists every test method this run wrote or changed, in this attempt and the earlier ones, ` +
	`each as "<path>#<method>": the file's path from the repository root with / between its parts, "#", and the method's name ` +
	`(letters, digits and _). Exactly these tests are run against the deployed change; the list is refused when a path is not ` +
	`a file the run changed or the method is not in it, and when it is empty. "tests_added" stays a list of file paths.`

// reviewAcceptanceRule asks a write run's review to check the list against the diff
// (specs/acceptance/SPEC.md §3, O7).
const reviewAcceptanceRule = `This run writes the ticket's acceptance tests, and exactly the methods listed above are run against the deployed change. ` +
	`Check the list against the diff: a test method the diff adds or changes that the list lacks is a missed requirement of the task (high), ` +
	`and so is an empty list. An existing test the diff weakens (an assertion removed, a matcher widened, a wait or retry added) is high.`

// writeAcceptanceWrite writes the two parts a write run's task has after the ticket: the
// operator's acceptance.instructions, as they are (configuration, not ticket text), and Go's
// rule. Nothing for any other run.
func writeAcceptanceWrite(b *strings.Builder, w *domain.AcceptanceWrite) {
	if w == nil {
		return
	}
	if text := strings.TrimSpace(w.Instructions); text != "" {
		b.WriteString("The operator's instructions for the acceptance tests:\n" + text + "\n\n")
	}
	b.WriteString(AcceptanceWriteRule + "\n\n")
}

// writeAcceptanceTests writes the list a write run's implementation reported, and the rule its
// review checks it by.
func writeAcceptanceTests(b *strings.Builder, tests []string) {
	if len(tests) == 0 {
		b.WriteString("Acceptance tests the implementation reports: none\n\n")
	} else {
		b.WriteString("Acceptance tests the implementation reports:\n")
		for _, t := range tests {
			b.WriteString("- " + oneLine(t) + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString(reviewAcceptanceRule + "\n\n")
}

// writeAcceptanceDiff writes the part the service's run of a ticket with acceptance tests has after
// the ticket (specs/acceptance/SPEC.md §2.2): where the tests are, and their diff as fenced data,
// which the listener cut to limits.prompt. Nothing for any other run.
func writeAcceptanceDiff(b *strings.Builder, t *domain.AcceptanceTests) {
	if t == nil {
		return
	}
	fmt.Fprintf(b, "Acceptance tests (in %s, branch %s; read-only for you; the change must make them pass):\n", oneLine(t.Project), oneLine(t.Branch))
	b.WriteString(fence("acceptance-tests", "the acceptance tests' diff against their base, from the tests' repository", t.Diff))
	b.WriteString("\n")
}

const finalAnswerRule = `This is the final step of the workflow and no code will be changed. In "answer", ` +
	`write the complete reply to the user's request, in the language the request is written in.`

// clarificationBlock is the rendered clarification (domain.Clarification.Render) as a fenced
// block, written after the task; "" when there is none, so such a prompt does not change.
func clarificationBlock(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	return fence("clarification", "the clarification agreed before the run", text)
}

// writeClarificationAfterTask writes the block after a task block that ends the prompt so far.
func writeClarificationAfterTask(b *strings.Builder, text string) {
	if block := clarificationBlock(text); block != "" {
		b.WriteString("\n" + block)
	}
}

type ResearchPromptInput struct {
	Task string
	// Clarification is the task's rendered clarification, "" when it has none.
	Clarification string
	FinalAnswer   bool
}

func BuildResearchPrompt(in ResearchPromptInput) string {
	var b strings.Builder
	b.WriteString("ACTION: research\n\n")
	b.WriteString("Research the external knowledge the following software engineering task needs: approaches, libraries, tools, alternatives and their trade-offs. " + readOnlyRule + " Respond with a single JSON object, no markdown fences, no prose before or after it, matching exactly this shape:\n\n")
	b.WriteString("{\n  \"summary\": \"...\",\n  \"summary_short\": \"...\",\n  \"findings\": [\"...\"],\n  \"options\": [\"...\"],\n  \"recommendation\": \"...\",\n  \"references\": [\"...\"]" + answerField(in.FinalAnswer) + "\n}\n\n")
	b.WriteString(summaryShortRule + "\n\n")
	writeFinalAnswerRule(&b, in.FinalAnswer)
	b.WriteString("Task:\n" + taskBlock(in.Task))
	writeClarificationAfterTask(&b, in.Clarification)
	return b.String()
}

type InvestigatePromptInput struct {
	Task          string
	Clarification string
	Research      *domain.ResearchArtifact
	FinalAnswer   bool
	// Fetch is the gitlab section when the session has fetch_repository; nil otherwise.
	Fetch *config.GitLabConfig
	// Disputable offers "objections": a listener review run's (specs/review-loop/SPEC.md §6.1).
	Disputable bool
	// AcceptanceWrite is set for the listener's acceptance write run (specs/acceptance/SPEC.md §2.1).
	AcceptanceWrite *domain.AcceptanceWrite
	// AcceptanceDiff is set for the service's run of a ticket whose acceptance tests were written
	// first (specs/acceptance/SPEC.md §2.2).
	AcceptanceDiff *domain.AcceptanceTests
}

// objectionsRule is what a review run's investigation may object to, and what an objection costs.
const objectionsRule = `"objections" is how you disagree with a reviewer, who can be wrong. Before you plan a thread, check what it relies on against the code: ` +
	`every number, limit or fact it states, the cause it gives, and whether its change would achieve its purpose for this merge request. ` +
	`An instruction, convention or documentation change a thread asks for governs work done after it, not what this merge request already has (its branch, its commits, its pipeline). ` +
	`When a thread asks to remove or undo what this merge request added, first find what that code is for (its comments, the check or failure it handles) and test the thread's alternative on this merge request's own case: ` +
	`a limit the thread gives against the limit the code enforces, a rule the thread relies on against the values this merge request has. ` +
	`A rule the merge request already keeps and still has the problem with does not prevent the problem. ` +
	`Object to a thread when a fact it states is wrong, when its change would not achieve its purpose for this merge request, or when it would break the merge request (build, tests, pipeline, deploy). ` +
	`One entry per such thread: "thread" is its number in the task (Thread 1 is 1), and "text" gives the evidence from the code (the file, the line, the actual value) and says what would work instead. ` +
	`Do not object to a matter of taste, and do not object again to a thread whose reviewer has already answered an objection and still asks for it: then plan it as asked. ` +
	`Leave "objections" empty when you have none. A thread you object to is not changed: your objection is posted in it as the answer. ` +
	`Plan only the threads you do not object to (their steps, files and acceptance criteria); they are carried out as usual. When you object to every thread, nothing is changed and the plan is not used.`

// writeFetchRule tells an investigate session with fetch_repository to read a linked
// repository instead of guessing its API, and where the clone lands for the later steps.
func writeFetchRule(b *strings.Builder, g *config.GitLabConfig) {
	if g == nil {
		return
	}
	fmt.Fprintf(b, "When the task links a repository under %s of %s (for example the service whose API it integrates, or a library it names), "+
		"fetch it with the mcp__orch__fetch_repository tool, passing the URL as the task gives it: it is cloned read-only into %s/<name> inside this repository. "+
		"Read it there with Read, Grep and Glob, take the contract from its code (routes and handlers, request and response types, validation), "+
		"and name the files you relied on, with that path, in the plan: implement reads the same files. "+
		"Do not guess an API the task points you to, and do not list the clone's files as affected.\n\n",
		strings.Join(g.AllowedGroups, ", "), g.BaseURL, verify.FetchDir)
}

func BuildInvestigatePrompt(in InvestigatePromptInput) string {
	var b strings.Builder
	b.WriteString("ACTION: investigate\n\n")
	b.WriteString("Investigate the following software engineering task: read the code it concerns and create an implementation plan for it. " + readOnlyRule + " Respond with a single JSON object, no markdown fences, no prose before or after it, matching exactly this shape:\n\n")
	objections := ""
	if in.Disputable {
		objections = ",\n  \"objections\": [{\"thread\": 1, \"text\": \"...\"}]"
	}
	b.WriteString("{\n  \"summary\": \"...\",\n  \"summary_short\": \"...\",\n  \"root_cause\": \"...\",\n  \"steps\": [\"...\"],\n  \"affected_files\": [\"...\"],\n  \"risks\": [\"...\"],\n  \"acceptance_criteria\": [\"...\"]" + objections + answerField(in.FinalAnswer) + "\n}\n\n")
	b.WriteString(summaryShortRule + "\n\n")
	b.WriteString(rootCauseRule + "\n\n")
	b.WriteString(acceptanceCriteriaRule + "\n\n")
	if in.Disputable {
		b.WriteString(objectionsRule + "\n\n")
	}
	writeFinalAnswerRule(&b, in.FinalAnswer)
	writeFetchRule(&b, in.Fetch)
	b.WriteString("Task:\n" + taskBlock(in.Task))
	writeClarificationAfterTask(&b, in.Clarification)
	if in.AcceptanceWrite != nil {
		b.WriteString("\n")
		writeAcceptanceWrite(&b, in.AcceptanceWrite)
	}
	if in.AcceptanceDiff != nil {
		b.WriteString("\n")
		writeAcceptanceDiff(&b, in.AcceptanceDiff)
	}
	writeResearch(&b, in.Research)
	return b.String()
}

// writeList writes heading and one "- item" line per non-blank item. Without one it writes
// nothing, so an empty list leaves no heading behind.
func writeList(b *strings.Builder, heading string, items []string) {
	writeItems(b, heading, items, func(int) string { return "- " })
}

// writeNumberedList is writeList with "1. item" lines, for a list the reader refers to by
// number.
func writeNumberedList(b *strings.Builder, heading string, items []string) {
	writeItems(b, heading, items, func(n int) string { return fmt.Sprintf("%d. ", n) })
}

func writeItems(b *strings.Builder, heading string, items []string, marker func(n int) string) {
	n := 0
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			continue
		}
		if n == 0 {
			b.WriteString(heading + ":\n")
		}
		n++
		b.WriteString(marker(n) + item + "\n")
	}
}

func answerField(final bool) string {
	if !final {
		return ""
	}
	return ",\n  \"answer\": \"...\""
}

func writeFinalAnswerRule(b *strings.Builder, final bool) {
	if final {
		b.WriteString(finalAnswerRule + "\n\n")
	}
}

func writeResearch(b *strings.Builder, r *domain.ResearchArtifact) {
	if r == nil {
		return
	}
	fmt.Fprintf(b, "\nResearch:\n%s\n", r.Summary)
	if len(r.Findings) > 0 {
		fmt.Fprintf(b, "Findings:\n- %s\n", strings.Join(r.Findings, "\n- "))
	}
	if r.Recommendation != "" {
		fmt.Fprintf(b, "Recommendation: %s\n", r.Recommendation)
	}
}

// ImplementPromptInput carries whichever prior context is available. On the first
// attempt, Plan (when the workflow produced one) is set and
// PreviousImplementation/LastTestResult/ReviewIssues are nil/empty. On a retry after test
// failure, LastTestResult carries the failing command/stdout/stderr. On a retry after
// review failure, ReviewIssues carries the structured issues and UnmetCriteria the
// acceptance criteria the review found unmet, with their evidence.
type ImplementPromptInput struct {
	Task string
	// Clarification is the task's rendered clarification, "" when it has none.
	Clarification          string
	Plan                   *domain.InvestigationArtifact
	PreviousImplementation *domain.ImplementationArtifact
	LastTestResult         *domain.TestResult
	ReviewIssues           []domain.ReviewIssue
	UnmetCriteria          []domain.CriterionVerdict
	// MediumIssues are the medium issues of a review that passed, for the one retry
	// review.fix_medium asks for (specs/quality/SPEC.md §7.3).
	MediumIssues []domain.ReviewIssue
	// PreRunFailure is the test command's red result before any change, when the operator
	// started the run with --allow-red-tests (specs/hardening/SPEC.md §8.4).
	PreRunFailure *domain.TestResult
	// PreRunTest is the same red pre-run result, kept for a retry after a failed test, where
	// PreRunFailure is nil: its failing test names are split from the current ones (QL09;
	// specs/quality/SPEC.md §8.3). It never changes what the step reports.
	PreRunTest *domain.TestResult
	// MaxTestOutput bounds LastTestResult's stdout and stderr together, in bytes
	// (limits.prompt.max_test_output_bytes; BoundTestOutput). 0 embeds them whole.
	MaxTestOutput int
	// RunDiffStat is the git diff --stat of what the run has changed so far, for a retry
	// (renderDiffStat, bounded by limits.prompt.max_diff_bytes). The dispatcher computes it,
	// so this builder stays pure; "" leaves the section out.
	RunDiffStat string
	// Verify is true when the session has the orchestrator's verify tools
	// (actions.implement.verify; specs/quality/SPEC.md §6.1), and VerifyChecks when it also
	// has run_check, that is when the config lists checks.
	Verify, VerifyChecks bool
	// Replace is true when the session has the orchestrator's replace tool.
	Replace bool
	// AcceptanceWrite is set for the listener's acceptance write run (specs/acceptance/SPEC.md
	// §2.1): the task's two more parts, and "acceptance_tests" in the shape.
	AcceptanceWrite *domain.AcceptanceWrite
	// AcceptanceDiff is set for the service's run of a ticket whose acceptance tests were written
	// first (specs/acceptance/SPEC.md §2.2).
	AcceptanceDiff *domain.AcceptanceTests
}

// implementReplaceRule points a session with the replace tool at it for edits that repeat
// across files.
const implementReplaceRule = "For a change that repeats across many files - a rename, a moved import path - " +
	"use the tool `mcp__orch__replace`: one call rewrites every occurrence in the repository (`word: true` for whole identifiers, " +
	"`paths` to narrow it, `dry_run: true` to count first), instead of one Edit per occurrence."

// implementVerifyRule tells a session with the verify tools to use them. The tests it runs
// are the operator's test command, so the closing sentence keeps the final run authoritative.
func implementVerifyRule(withChecks bool) string {
	tools := "the tool `mcp__orch__run_tests`"
	if withChecks {
		tools += " (and its checks with `mcp__orch__run_check`)"
	}
	return "You can run the project's tests with " + tools + ". Use them to check your change before you answer. " +
		"The orchestrator runs the tests again after you finish, and only that run counts."
}

func BuildImplementPrompt(in ImplementPromptInput) string {
	var b strings.Builder
	b.WriteString("ACTION: implement\n\n")
	b.WriteString("Implement the following software engineering task by modifying the code in the current repository directly. Respond with a single JSON object, no markdown fences, no prose before or after it, matching exactly this shape:\n\n")
	acceptanceShape := ""
	if in.AcceptanceWrite != nil {
		acceptanceShape = ",\n  \"acceptance_tests\": [\"<path>#<method>\"]"
	}
	b.WriteString("{\n  \"summary\": \"...\",\n  \"summary_short\": \"...\",\n  \"commit_type\": \"...\",\n  \"changed_files\": [\"...\"],\n  \"tests_added\": [\"...\"]" + acceptanceShape + "\n}\n\n")
	b.WriteString(implementSummaryShortRule + "\n\n")
	b.WriteString(implementCommitTypeRule + "\n\n")
	if in.AcceptanceWrite != nil {
		b.WriteString(implementAcceptanceTestsRule + "\n\n")
	}
	b.WriteString(implementConventionsRule + "\n\n")
	b.WriteString(implementOperatorRule + "\n\n")
	b.WriteString(implementParallelRule + "\n\n")
	if in.Verify {
		b.WriteString(implementVerifyRule(in.VerifyChecks) + "\n\n")
	}
	if in.Replace {
		b.WriteString(implementReplaceRule + "\n\n")
	}

	b.WriteString("Task:\n" + taskBlock(in.Task) + "\n")
	if block := clarificationBlock(in.Clarification); block != "" {
		b.WriteString(block + "\n")
	}
	writeAcceptanceWrite(&b, in.AcceptanceWrite)
	writeAcceptanceDiff(&b, in.AcceptanceDiff)

	if in.Plan != nil {
		fmt.Fprintf(&b, "Plan:\n%s\n", in.Plan.Summary)
		writeList(&b, "Steps", in.Plan.Steps)
		writeList(&b, "Affected files (from plan)", in.Plan.AffectedFiles)
		writeList(&b, "Risks (from plan)", in.Plan.Risks)
		writeList(&b, "Acceptance criteria", in.Plan.AcceptanceCriteria)
		b.WriteString("\n")
		writeDisputed(&b, in.Plan, "Do not carry these threads out: leave what they ask for as it is; the investigation's objection is their answer.")
		if len(in.Plan.AffectedFiles) > 0 && in.PreviousImplementation == nil {
			b.WriteString(implementPlanFilesRule + "\n\n")
		}
	}
	if in.PreviousImplementation != nil {
		fmt.Fprintf(&b, "Previous implementation attempt:\n%s\n\n", in.PreviousImplementation.Summary)
		if in.RunDiffStat != "" {
			b.WriteString("What the run has changed so far (git diff --stat against the run's start):\n")
			b.WriteString(fence("diffstat", "the git diff --stat of the run so far", in.RunDiffStat))
			b.WriteString("\n")
		}
	}

	if r := in.PreRunFailure; r != nil && in.LastTestResult == nil {
		if r.FailedCheck != "" {
			fmt.Fprintf(&b, "The check %q (one of the operator's checks, run before the tests) already FAILS before any change, "+
				"and the operator expects that: the task is to make it pass. The tests did not run. "+
				"Its output from before the change:\n\n", r.FailedCheck)
			fmt.Fprintf(&b, "Check command: %s\nExit code: %d\n\n", r.Command, r.ExitCode)
			writeTestOutput(&b, *r, in.MaxTestOutput, checkOutputOwner(r.FailedCheck))
		} else {
			b.WriteString("The test command already FAILS before any change, and the operator expects that: the task is " +
				"to make it pass. Its output from before the change:\n\n")
			fmt.Fprintf(&b, "Test command: %s\nExit code: %d\n\n", r.Command, r.ExitCode)
			writeTestOutput(&b, *r, in.MaxTestOutput, testOutputOwner)
		}
	}

	if r := in.LastTestResult; r != nil {
		if r.FailedCheck != "" {
			// SPEC §5.4: the check is named, and the prompt says the tests did not run - it
			// never lets the model assume they pass.
			fmt.Fprintf(&b, "The previous implementation FAILED the check %q (one of the operator's checks, run before the tests). "+
				"Fix the implementation so the check passes.\nThe tests did not run: do not assume they pass.\n\n", r.FailedCheck)
			fmt.Fprintf(&b, "Failing command: %s\nExit code: %d\n\n", r.Command, r.ExitCode)
			writeTestOutput(&b, *r, in.MaxTestOutput, checkOutputOwner(r.FailedCheck))
		} else {
			b.WriteString("The previous implementation FAILED the test command. Fix the implementation so the tests pass.\n\n")
			fmt.Fprintf(&b, "Failing test command: %s\nExit code: %d\n\n", r.Command, r.ExitCode)
			shown := *r
			if writeFailureSplit(&b, in.PreRunTest, r) {
				shown.FailedTests = nil // the split replaces the plain line
			}
			writeTestOutput(&b, shown, in.MaxTestOutput, testOutputOwner)
		}
	}

	if len(in.UnmetCriteria) > 0 || len(in.ReviewIssues) > 0 {
		switch {
		case len(in.UnmetCriteria) == 0:
			b.WriteString("A code review FAILED on the previous implementation. Address every issue below.\n\n")
		case len(in.ReviewIssues) == 0:
			b.WriteString("A code review FAILED on the previous implementation. Address every unmet criterion below.\n\n")
		default:
			b.WriteString("A code review FAILED on the previous implementation. Address every unmet criterion and every issue below.\n\n")
		}
		if len(in.UnmetCriteria) > 0 {
			// The criterion comes from the plan and the evidence from the review: both are
			// model output, kept to one line each so they stay list items.
			b.WriteString("Unmet acceptance criteria:\n")
			for _, c := range in.UnmetCriteria {
				fmt.Fprintf(&b, "- %d. %s\n  evidence: %s\n", c.Index, oneLine(c.Criterion), oneLine(c.Evidence))
			}
			b.WriteString("\n")
			if len(in.ReviewIssues) > 0 {
				b.WriteString("Review issues:\n")
			}
		}
		for _, issue := range in.ReviewIssues {
			fmt.Fprintf(&b, "- [%s] %s: %s\n", issue.Severity, issue.File, issue.Description)
		}
		b.WriteString("\n")
	}

	if len(in.MediumIssues) > 0 {
		b.WriteString("A code review passed but noted issues worth fixing. Fix them without changing behavior the task did not ask for:\n\n")
		for _, issue := range in.MediumIssues {
			fmt.Fprintf(&b, "- [%s] %s: %s\n", issue.Severity, issue.File, issue.Description)
		}
		b.WriteString("\n")
	}

	return b.String()
}

// TestOutputCut reports whether BuildImplementPrompt(in) shortens the test output it
// embeds, so the step can record it.
func TestOutputCut(in ImplementPromptInput) bool {
	r := in.LastTestResult
	if r == nil {
		r = in.PreRunFailure
	}
	if r == nil || in.MaxTestOutput <= 0 {
		return false
	}
	_, _, omitted := BoundTestOutput(r.Stdout, r.Stderr, in.MaxTestOutput)
	return omitted.Any()
}

// testOutputOwner and checkOutputOwner say whose output a fence holds, in the fence's
// description: the test command's, or the failed check's.
const testOutputOwner = "the test command's"

func checkOutputOwner(check string) string { return fmt.Sprintf("the check %q's", check) }

// maxPromptTests is the most failing test names a retry prompt lists.
const maxPromptTests = 30

// writeFailingTests names the tests parsed from the output (internal/testreport) on one line
// above the fenced output, so they survive when the output is cut. The names are a hint: the
// exit code decided that the run failed. Without names it writes nothing.
func writeFailingTests(b *strings.Builder, names []string) {
	if list := nameList(names); list != "" {
		b.WriteString("Failing tests (parsed from the output): " + list + "\n\n")
	}
}

// nameList is the test names on one line, each through oneLine, at most maxPromptTests of
// them and then "… and N more"; "" when there is no name.
func nameList(names []string) string {
	var shown []string
	for _, n := range names {
		if n = oneLine(n); n != "" {
			shown = append(shown, n)
		}
	}
	if len(shown) == 0 {
		return ""
	}
	more := 0
	if len(shown) > maxPromptTests {
		more = len(shown) - maxPromptTests
		shown = shown[:maxPromptTests]
	}
	s := strings.Join(shown, ", ")
	if more > 0 {
		s += fmt.Sprintf(", … and %d more", more)
	}
	return s
}

// writeFailureSplit tells which of the current failing tests were failing before the run
// started and which are new (specs/quality/SPEC.md §8.3), and reports whether it wrote
// anything. It is a hint: the exit code decided that the run failed. When pre and cur have no
// names in the same format it writes nothing, and the caller writes the plain line.
func writeFailureSplit(b *strings.Builder, pre, cur *domain.TestResult) bool {
	old, fresh, ok := domain.SplitFailedTests(pre, cur)
	if !ok {
		return false
	}
	oldList, freshList := nameList(old), nameList(fresh)
	if oldList == "" && freshList == "" {
		return false
	}
	if oldList != "" {
		b.WriteString("Failing before this run started (the task may be to fix them): " + oldList + "\n")
	}
	if freshList != "" {
		b.WriteString("New failures since the run started: " + freshList + "\n")
	}
	b.WriteString("\n")
	return true
}

// writeTestOutput embeds a test result's stdout and stderr as fenced repository data,
// bounded by maxBytes (BoundTestOutput; 0 embeds them whole), and says so when it cut.
// owner is whose output it is (testOutputOwner or checkOutputOwner).
func writeTestOutput(b *strings.Builder, r domain.TestResult, maxBytes int, owner string) {
	writeFailingTests(b, r.FailedTests)
	stdout, stderr := r.Stdout, r.Stderr
	var omitted Omitted
	if maxBytes > 0 {
		stdout, stderr, omitted = BoundTestOutput(stdout, stderr, maxBytes)
	}
	b.WriteString(fence("stdout", owner+" stdout", stdout))
	b.WriteString("\n")
	b.WriteString(fence("stderr", owner+" stderr", stderr))
	b.WriteString("\n")
	if omitted.Any() {
		fmt.Fprintf(b, "The test output above was shortened to fit this prompt: %d lines (%d bytes) were left out "+
			"where the \"omitted\" markers are. What is kept is the beginning, the lines that look like failures, "+
			"and the end.\n\n", omitted.Lines, omitted.Bytes)
	}
}

type ReviewPromptInput struct {
	Task string
	// Clarification is the task's rendered clarification, "" when it has none.
	Clarification string
	// Acceptance are the task's own acceptance criteria (domain.Task.Acceptance, a story
	// task's): they come first in the numbered list, ahead of the plan's.
	Acceptance     []string
	Plan           *domain.InvestigationArtifact
	Implementation *domain.ImplementationArtifact
	TestResult     *domain.TestResult
	GitDiff        string
	// DiffPartial is true when some changed file's content is not in GitDiff (summarized,
	// withheld, binary, over the budget, or not listed).
	DiffPartial bool
	// AcceptanceWrite is set for the listener's acceptance write run, and AcceptanceTests is then
	// the list its implementation reported (specs/acceptance/SPEC.md §3): the review checks it
	// against the diff.
	AcceptanceWrite *domain.AcceptanceWrite
	AcceptanceTests []string
	// AcceptanceDiff is set for the service's run of a ticket whose acceptance tests were written
	// first (specs/acceptance/SPEC.md §2.2).
	AcceptanceDiff *domain.AcceptanceTests
}

// reviewSeverityRubric tells the reviewer what each severity means and what it causes,
// so the level it picks matches domain.ReviewResult.Decide: critical/high fail the review
// and go back to implement, medium/low pass with a warning (MVP.md §19).
const reviewSeverityRubric = `Severity rubric - choose by impact, not by how certain you are:
- critical: the change breaks the build, loses or corrupts data, or opens a security hole.
- high: incorrect behavior, a missed requirement of the task, or a regression in existing behavior.
- medium: a real but non-blocking problem - a missing edge-case test, fragile or unclear code.
- low: style, naming, comments, minor cleanups.
Any critical or high issue fails the review and the change is sent back for another implementation attempt with every issue you list; medium and low issues are reported as warnings and do not block. Set "status" to "fail" exactly when you report a critical or high issue or an acceptance criterion is not met. Base every issue on the change, one per distinct problem.

`

// reviewSurroundingsRule asks review to read beyond the diff (specs/quality/SPEC.md §7.2).
const reviewSurroundingsRule = `You have Read, Grep and Glob. Read the code around each changed function ` +
	`(callers, the interface it implements, the tests that cover it), not only the diff. ` +
	`An issue about code outside the diff is valid if the change causes it.`

// reviewCriteriaRule asks for one verdict per numbered acceptance criterion of the plan
// (specs/quality/SPEC.md §7.1). parseReviewStrict enforces the same.
const reviewCriteriaRule = `"criteria" has exactly one entry for each numbered acceptance criterion below: ` +
	`"index" is the criterion's number and every number appears exactly once. ` +
	`"met" is true only when the change satisfies the criterion. "evidence" is not empty and at most 500 bytes: ` +
	`the file:line that shows the criterion is met, or why it is not. ` +
	`A criterion that is not met fails the review like a high issue.`

// oneLine collapses s to a single line, so model text printed in a list stays one item.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// planCriteria are the plan's acceptance criteria as the prompts number them: the blank
// ones are skipped, as writeNumberedList does, so a verdict's index counts the same list.
func planCriteria(p *domain.InvestigationArtifact) []string {
	var out []string
	if p == nil {
		return out
	}
	for _, c := range p.AcceptanceCriteria {
		if strings.TrimSpace(c) != "" {
			out = append(out, c)
		}
	}
	return out
}

// writeDisputed writes the threads a review run's investigation disputed, then rule; nothing when
// there are none.
func writeDisputed(b *strings.Builder, p *domain.InvestigationArtifact, rule string) {
	if p == nil || len(p.Objections) == 0 {
		return
	}
	b.WriteString("Disputed review threads:\n")
	for _, o := range p.Objections {
		fmt.Fprintf(b, "- %s: %s\n", domain.ReviewThreadLabel(o.Thread), oneLine(o.Text))
	}
	b.WriteString(rule + "\n\n")
}

// undisputed are the task's acceptance items without those of the threads the plan disputes: a
// review run's criteria are one per thread, each starting with its domain.ReviewThreadLabel.
func undisputed(acceptance []string, p *domain.InvestigationArtifact) []string {
	if p == nil || len(p.Objections) == 0 {
		return acceptance
	}
	var out []string
	for _, c := range acceptance {
		if !slices.ContainsFunc(p.Objections, func(o domain.Objection) bool {
			return strings.HasPrefix(c, domain.ReviewThreadLabel(o.Thread)+" ")
		}) {
			out = append(out, c)
		}
	}
	return out
}

// reviewCriteria are the criteria a review answers, in the order the prompt numbers them: the
// task's acceptance items first, then the plan's, the blank ones skipped. The prompt, the
// parser (parseReviewStrict) and the stored verdicts all count this one list.
func reviewCriteria(acceptance []string, p *domain.InvestigationArtifact) []string {
	var out []string
	for _, c := range undisputed(acceptance, p) {
		if strings.TrimSpace(c) != "" {
			out = append(out, c)
		}
	}
	return append(out, planCriteria(p)...)
}

func BuildReviewPrompt(in ReviewPromptInput) string {
	criteria := reviewCriteria(in.Acceptance, in.Plan)
	hasCriteria := len(criteria) > 0
	var b strings.Builder
	b.WriteString("ACTION: review\n\n")
	b.WriteString("Review the current repository changes against the original task. Inspect the Git diff below - it is the actual repository state, not a summary. Respond with a single JSON object, no markdown fences, no prose before or after it, matching exactly this shape:\n\n")
	criteriaShape := ""
	if hasCriteria {
		criteriaShape = ",\n  \"criteria\": [\n    {\"index\": 1, \"met\": true, \"evidence\": \"file:line or why not\"}\n  ]"
	}
	b.WriteString("{\n  \"status\": \"pass\",\n  \"summary\": \"...\",\n  \"summary_short\": \"...\",\n  \"issues\": [\n    {\"severity\": \"high\", \"file\": \"...\", \"description\": \"...\"}\n  ]" + criteriaShape + "\n}\n\n")
	b.WriteString(summaryShortRule + "\n\n")
	if hasCriteria {
		b.WriteString(reviewCriteriaRule + "\n\n")
	}
	b.WriteString("\"severity\" must be exactly one of: critical, high, medium, low.\n\n")
	b.WriteString(reviewSeverityRubric)
	b.WriteString(reviewSurroundingsRule + "\n\n")
	b.WriteString(reviewConventionsRule)
	b.WriteString(reviewOperatorRule)

	b.WriteString("Original task (expected outcome):\n" + taskBlock(in.Task) + "\n")
	if block := clarificationBlock(in.Clarification); block != "" {
		b.WriteString(block + "\n")
	}
	writeAcceptanceWrite(&b, in.AcceptanceWrite)
	writeAcceptanceDiff(&b, in.AcceptanceDiff)

	if in.Plan != nil {
		fmt.Fprintf(&b, "Plan:\n%s\n", in.Plan.Summary)
		writeList(&b, "Steps", in.Plan.Steps)
		writeList(&b, "Risks (from plan)", in.Plan.Risks)
		if len(criteria) == len(planCriteria(in.Plan)) {
			writeNumberedList(&b, "Acceptance criteria", in.Plan.AcceptanceCriteria)
		}
		b.WriteString("\n")
		writeDisputed(&b, in.Plan, "They are left out of this change on purpose: do not ask for them, and do not judge the change by them.")
	}
	// With the task's own criteria the one list is written once, task first, so the numbers
	// are the ones the verdicts use whether or not a plan stage ran.
	if len(criteria) > len(planCriteria(in.Plan)) {
		writeNumberedList(&b, "Acceptance criteria (the task's own, then the plan's)", criteria)
		b.WriteString("\n")
	}
	if in.Implementation != nil {
		fmt.Fprintf(&b, "Implementation summary:\n%s\n\n", in.Implementation.Summary)
	}
	if in.AcceptanceWrite != nil {
		writeAcceptanceTests(&b, in.AcceptanceTests)
	}
	if in.TestResult != nil {
		fmt.Fprintf(&b, "Latest test result:\ncommand: %s\nexit code: %d\nsuccess: %t\n\n",
			in.TestResult.Command, in.TestResult.ExitCode, in.TestResult.Success)
	}

	b.WriteString("Git diff:\n")
	if in.DiffPartial {
		b.WriteString("The diff starts with every changed file and how it is shown. Not every file's content is " +
			"in it: read a file that is summarized, binary or not shown for the diff budget in the repository " +
			"when its content matters to the review. A withheld file matches the secret deny list; you cannot " +
			"read it, so judge the change by the rest.\n")
	}
	b.WriteString(fence("diff", "the git diff of the working tree, new files included", in.GitDiff))

	return b.String()
}
