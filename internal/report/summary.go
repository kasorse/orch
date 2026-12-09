package report

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/kasorse/orch/internal/domain"
)

// RunSummary renders summary.md: one run's report for a reader - how it ended, what it
// cost, how long it took, and each step's time, cost, tokens, model, prompt, tool calls
// and code change (MVP.md §43, where every field is explained). It reads only the run's
// own record and decision.json (trace, nil when there is none) and makes no call; the
// same record always renders the same text.
func RunSummary(run domain.Run, trace *domain.DecisionTrace) string {
	out := domain.ComputeOutcome(run, trace)
	if run.Outcome != nil {
		out = *run.Outcome
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Run %s\n\n", run.ID)
	writeTotals(&b, run, trace, out)
	writeClarification(&b, run)
	writeSteps(&b, run)
	writeTools(&b, run)
	writeChanges(&b, run)
	writePathRules(&b, run)
	writeNotes(&b, run)
	b.WriteString("\nWhat each field means: MVP.md §43 (Run summary).\n")
	return b.String()
}

func writeTotals(b *strings.Builder, run domain.Run, trace *domain.DecisionTrace, out domain.Outcome) {
	b.WriteString("| Field | Value |\n| --- | --- |\n")
	row := func(k, v string) { fmt.Fprintf(b, "| %s | %s |\n", k, cell(v)) }

	row("Task", excerpt(run.Task.Description, 120))
	if src := run.Task.Source; src != nil {
		if src.Kind == domain.TaskSourceStory {
			row("Source", fmt.Sprintf("%s %s (%s) on %s", src.Kind, src.StoryRef(), src.StoryDetail(), src.Branch))
		} else if src.Kind == domain.TaskSourceSlack && src.Slack != nil {
			row("Source", src.Slack.String())
		} else {
			row("Source", fmt.Sprintf("%s %s (%s)", src.Kind, src.Key, src.URL))
		}
	}
	row("Started", run.CreatedAt.Format("2006-01-02 15:04:05 -0700"))
	status := string(out.Status)
	if out.FailureReason != "" {
		status += ": " + failureLine(out.FailureReason)
	}
	row("Status", status)
	row("Workflow", runStageSet(run))
	authLine, anyLogin := claudeAuthLine(run)
	if authLine != "" {
		row("Claude auth", authLine)
	}
	codexLine, codexLogin := codexAuthLine(run)
	if codexLine != "" {
		row("Codex auth", codexLine)
	}
	anyLogin = anyLogin || codexLogin
	row("Decision", decisionLine(run, trace))
	row("Steps", fmt.Sprintf("%d (fix iterations %d)", len(run.Executions), out.FixIterations))
	row("Wall time", duration(out.DurationMS))
	row("Active time", duration(out.ActiveMS))
	if out.DecisionOverhead.MS > 0 || out.DecisionOverhead.Calls > 0 {
		row("Decision time", duration(out.DecisionOverhead.MS))
	}

	cost := money(out.Usage.CostUSD, true)
	if n := out.Usage.PartialCalls; n > 0 {
		cost += fmt.Sprintf(" or more: %s ended without a report, their cost is unknown", plural(n, "call"))
	}
	if anyLogin {
		cost += " (estimate; billed to the subscription)"
	}
	row("Cost", cost)
	if out.DecisionOverhead.Calls > 0 {
		row("Decision cost", fmt.Sprintf("%s (%s)", money(out.DecisionOverhead.CostUSD, true), plural(out.DecisionOverhead.Calls, "call")))
	}
	u := out.Usage.Usage
	tokenLine := fmt.Sprintf("prompt %s (input %s, cache read %s, cache write %s), output %s",
		tokens(u.PromptTokens()), tokens(u.InputTokens), tokens(u.CacheReadTokens), tokens(u.CacheCreationTokens), tokens(u.OutputTokens+u.ReasoningTokens))
	if u.ReasoningTokens > 0 {
		tokenLine += fmt.Sprintf(", reasoning %s", tokens(u.ReasoningTokens))
	}
	row("Tokens", tokenLine)
	row("Provider calls", fmt.Sprintf("%d", out.Usage.Calls))

	// verify_calls holds the test tools' calls and replace's; each gets its own row. A refused
	// call ran nothing, so it never passed and changed nothing.
	var verifyCalls, passed, replaceCalls, files, replacements int
	var fetched []string
	for _, e := range run.Executions {
		for _, c := range e.VerifyCalls {
			if c.Tool == domain.VerifyToolReplace {
				replaceCalls++
				if !c.DryRun {
					files, replacements = files+c.Files, replacements+c.Replacements
				}
				continue
			}
			if c.Tool == domain.VerifyToolFetchRepository {
				if c.Refused == "" && c.Success && !slices.Contains(fetched, c.Repository) {
					fetched = append(fetched, c.Repository)
				}
				continue
			}
			verifyCalls++
			if c.Refused == "" && c.Success {
				passed++
			}
		}
	}
	if verifyCalls > 0 {
		row("Verify", fmt.Sprintf("%s, %d passed", plural(verifyCalls, "call"), passed))
	}
	if replaceCalls > 0 {
		row("Replace", fmt.Sprintf("%s, %s in %s", plural(replaceCalls, "call"), plural(replacements, "occurrence"), plural(files, "file")))
	}
	if len(fetched) > 0 {
		row("Fetched", strings.Join(fetched, ", "))
	}

	tests := "not run"
	if p := out.TestsPassedFinal; p != nil {
		tests = map[bool]string{true: "passed", false: "failed"}[*p]
		if !*p {
			// A failed check means the tests did not run (specs/quality/SPEC.md §5.3).
			for i := len(run.Executions) - 1; i >= 0; i-- {
				if t := run.Executions[i].TestResult; t != nil {
					if t.FailedCheck != "" {
						tests = "failed (check " + t.FailedCheck + ")"
					}
					break
				}
			}
		}
	}
	row("Tests (last run)", tests)
	if line := baselineSplit(run); line != "" {
		row("Failing tests", line)
	}
	verdict := noValue
	if out.ReviewVerdict != "" {
		verdict = string(out.ReviewVerdict)
	}
	row("Review verdict", verdict)
	if names := reviewerNames(run); names != "" {
		row("Reviewers", names)
	}
	change := noValue
	if out.Diff != nil {
		change = diffLine(*out.Diff)
	}
	row("Code change", change)
	if out.ApprovalRequired {
		row("Approval", "Commit needs manual approval (policy.paths)")
	}
	if run.Commit != "" {
		row("Commit", run.Commit)
	}
	if w := run.Worktree; w != nil {
		row("Worktree", worktreeLine(run, *w))
	}
	if mr := run.MR; mr != nil {
		row("Merge request", mergeRequestLine(*mr))
	}
}

// mergeRequestLine is how a worktree run's push and merge request came out
// (specs/delivery/SPEC.md §7.5): the merge request's URL, or what was skipped or went wrong.
func mergeRequestLine(mr domain.RunMR) string {
	var parts []string
	switch mr.State {
	case domain.MRCreated:
		parts = append(parts, fmt.Sprintf("!%d %s", mr.IID, mr.URL))
	case domain.MRUpdated:
		parts = append(parts, fmt.Sprintf("!%d %s, updated", mr.IID, mr.URL))
	case domain.MRPushed:
		parts = append(parts, "pushed "+mr.Source+" to "+mr.Remote+", no merge request")
	case domain.MRIntent:
		parts = append(parts, "pushing "+mr.Source+" to "+mr.Remote+" failed")
	}
	if mr.Skipped != "" {
		parts = append(parts, "skipped: "+mr.Skipped)
	}
	if mr.Error != "" {
		parts = append(parts, "error: "+mr.Error)
	}
	return strings.Join(parts, "; ")
}

// writeClarification lists what the clarify step agreed about an unclear task (specs/clarify):
// the P(clear) of every check against the threshold, and the clarification as the stages read it,
// whose open points are what a run that stopped with "task needs input" still lacks.
func writeClarification(b *strings.Builder, run domain.Run) {
	c := run.Task.Clarification
	if c == nil {
		return
	}
	checks := make([]string, len(c.Checks))
	for i, p := range c.Checks {
		checks[i] = fmt.Sprintf("%.2f", p)
	}
	b.WriteString("\n## Clarification\n\n")
	if c.Status == domain.ClarityOverridden {
		fmt.Fprintf(b, "The task stayed unclear and ran anyway, by %s: P(clear) %s against the threshold %.2f.\n",
			c.OverriddenBy, strings.Join(checks, " → "), c.Threshold)
	} else {
		fmt.Fprintf(b, "The task was %s: P(clear) %s against the threshold %.2f.\n", c.Status, strings.Join(checks, " → "), c.Threshold)
	}
	if run.FailureReason == domain.FailureTaskNeedsInput {
		b.WriteString("The run stopped because it needs input; start a new run with the open points settled in the task.\n")
	}
	if text := c.Render(); text != "" {
		b.WriteString("\n")
		for _, line := range strings.Split(text, "\n") {
			b.WriteString("> " + strings.TrimRight(line, " \t") + "\n")
		}
	}
}

// worktreeLine is a worktree run's branch, its base, its commit, the files a merge into the
// base branch would conflict in, and the path while the worktree is kept
// (specs/worktree/SPEC.md §10.2).
func worktreeLine(run domain.Run, w domain.RunWorktree) string {
	base := shortCommit(w.BaseRef)
	if w.BaseBranch != "" {
		base = w.BaseBranch + "@" + base
	}
	parts := []string{w.Branch + " from " + base}
	// orchestrator/<run-id> needs no explanation; any other name says where it came from
	// (specs/delivery/SPEC.md §4.3).
	if bn := run.BranchNaming; bn != nil {
		switch bn.Source {
		case domain.BranchSourceInstructions:
			parts = append(parts, "branch named by the repository's instructions")
		case domain.BranchSourceTemplate:
			parts = append(parts, "branch named by worktree.branch.template")
		}
	}
	if w.Branch == "" { // a review run's worktree is detached at the commit it reviews
		parts = []string{"detached at " + base}
	}
	if run.Commit != "" {
		parts = append(parts, "commit "+shortCommit(run.Commit))
	}
	if len(w.Conflicts) > 0 {
		parts = append(parts, "conflicts: "+strings.Join(w.Conflicts, ", "))
	}
	if !w.Removed {
		parts = append(parts, "kept at "+w.Path)
	}
	return strings.Join(parts, "; ")
}

// shortCommit is the 7-character abbreviation of a commit SHA.
func shortCommit(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// claudeAuthLine is how the run's claude calls were authenticated, "api key ($ANTHROPIC_API_KEY,
// auto)", with ", env: N variables" for providers.claude.api_env in api mode, and the mode of
// each resume when it differs from the part before it; "" for a run written before the field.
// anyLogin reports whether any part ran on the CLI's login, where the cost is the CLI's
// estimate and no money changes hands per token.
func claudeAuthLine(run domain.Run) (line string, anyLogin bool) {
	if run.ClaudeAuth == nil {
		return "", false
	}
	describe := func(a domain.ClaudeAuth) string {
		s := strings.TrimPrefix(a.Line(), "claude auth: ")
		if a.Mode == domain.ClaudeAuthAPI && len(a.APIEnv) > 0 {
			s += fmt.Sprintf(", env: %d variables", len(a.APIEnv))
		}
		return s
	}
	line, anyLogin = describe(*run.ClaudeAuth), run.ClaudeAuth.Mode == domain.ClaudeAuthLogin
	prev := run.ClaudeAuth.Mode
	for i, r := range run.Resumes {
		if r.ClaudeAuth == nil {
			continue
		}
		if r.ClaudeAuth.Mode == domain.ClaudeAuthLogin {
			anyLogin = true
		}
		if r.ClaudeAuth.Mode != prev {
			line += fmt.Sprintf("; resume %d: %s", i+1, describe(*r.ClaudeAuth))
		}
		prev = r.ClaudeAuth.Mode
	}
	return line, anyLogin
}

func codexAuthLine(run domain.Run) (line string, anyLogin bool) {
	if run.CodexAuth == nil {
		return "", false
	}
	describe := func(a domain.CodexAuth) string {
		return strings.TrimPrefix(a.Line(), "codex auth: ")
	}
	line, anyLogin = describe(*run.CodexAuth), run.CodexAuth.Mode == domain.CodexAuthLogin
	prev := run.CodexAuth.Mode
	for i, r := range run.Resumes {
		if r.CodexAuth == nil {
			continue
		}
		if r.CodexAuth.Mode == domain.CodexAuthLogin {
			anyLogin = true
		}
		if r.CodexAuth.Mode != prev {
			line += fmt.Sprintf("; resume %d: %s", i+1, describe(*r.CodexAuth))
		}
		prev = r.CodexAuth.Mode
	}
	return line, anyLogin
}

// reviewerNames lists the models whose answers the last review merged (actions.review.models),
// "sonnet, opus"; "" when it had a single reviewer or the run has no review.
func reviewerNames(run domain.Run) string {
	for i := len(run.Executions) - 1; i >= 0; i-- {
		r := run.Executions[i].ReviewResult
		if r == nil {
			continue
		}
		names := make([]string, len(r.Reviewers))
		for j, a := range r.Reviewers {
			names[j] = a.Model
		}
		return strings.Join(names, ", ")
	}
	return ""
}

// baselineSplit is how many of the last failed test's parsed failures were already failing
// before the run started (run --allow-red-tests) and how many are new; "" when the run did not
// start red or the two have no names in the same format. A hint: the exit code decides.
func baselineSplit(run domain.Run) string {
	if run.PreRunTest == nil || run.PreRunTest.Success {
		return ""
	}
	for i := len(run.Executions) - 1; i >= 0; i-- {
		t := run.Executions[i].TestResult
		if t == nil {
			continue
		}
		old, fresh, ok := domain.SplitFailedTests(run.PreRunTest, t)
		if !ok || t.Success {
			return ""
		}
		return fmt.Sprintf("%d failing before the run, %d new", len(old), len(fresh))
	}
	return ""
}

func decisionLine(run domain.Run, trace *domain.DecisionTrace) string {
	d := run.Decision
	if d == nil {
		return noValue
	}
	if d.Source == domain.DecisionSourceManual {
		return "manual (run --stage)"
	}
	s := string(d.Source)
	if trace != nil && trace.Provider != "" {
		s += ", " + trace.Provider
		if trace.Model != "" {
			s += " " + trace.Model
		}
	}
	if c := d.Complexity.Selected; c != "" {
		s += ", complexity " + string(c)
	}
	if d.Edit != nil {
		s += ", edited by the operator"
	}
	return s
}

func writeSteps(b *strings.Builder, run domain.Run) {
	if len(run.Executions) == 0 {
		return
	}
	b.WriteString("\n## Steps\n\n")
	b.WriteString("| # | Step | Result | Time | API time | Cost | Prompt tokens | Output tokens | Turns | Model | Prompt |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, e := range run.Executions {
		step := string(e.Action)
		if e.Attempt > 0 {
			step += fmt.Sprintf(" (resume %d)", e.Attempt)
		}
		apiTime, model, prompt := noValue, noValue, noValue
		if c := e.Call; c != nil {
			if c.APIMS > 0 {
				apiTime = duration(c.APIMS)
			}
			if len(c.Models) > 0 {
				names := make([]string, len(c.Models))
				for i, m := range c.Models {
					names[i] = m.Model
				}
				model = strings.Join(names, ", ")
			}
			prompt = size(c.PromptBytes)
			if len(c.Truncated) > 0 {
				parts := make([]string, len(c.Truncated))
				for i, p := range c.Truncated {
					parts[i] = string(p)
				}
				prompt += ", cut: " + strings.Join(parts, ", ")
			}
		}
		if model == noValue && e.Provider != nil {
			model = e.Provider.Model + " (configured)"
		}
		cost, inTok, outTok, turns := noValue, noValue, noValue, noValue
		if u := e.Usage; u != nil {
			bound := ""
			if u.Partial {
				bound = "≥ "
				cost = "unknown"
			} else {
				cost = money(u.CostUSD, true)
			}
			inTok = tokens(u.PromptTokens())
			outTok = bound + tokens(u.OutputTokens)
			turns = fmt.Sprintf("%d", u.Turns)
		}
		cells := []string{fmt.Sprintf("%d", e.Index), step, stepResult(e), duration(domain.ExecutionMS(e)),
			apiTime, cost, inTok, outTok, turns, model, prompt}
		for i := range cells {
			cells[i] = cell(cells[i])
		}
		fmt.Fprintf(b, "| %s |\n", strings.Join(cells, " | "))
	}
}

// stepResult is what one step came to: a test's exit code, a review's verdict, otherwise
// the step's status.
func stepResult(e domain.StepExecution) string {
	if e.Status == domain.StepFailed {
		return "failed"
	}
	switch {
	case e.TestResult != nil:
		if e.TestResult.Success {
			return "passed"
		}
		if c := e.TestResult.FailedCheck; c != "" {
			return fmt.Sprintf("failed (check %s, exit %d)", c, e.TestResult.ExitCode)
		}
		return fmt.Sprintf("failed (exit %d)", e.TestResult.ExitCode)
	case e.ReviewResult != nil:
		return fmt.Sprintf("%s (%s)", e.ReviewResult.Decide(), reviewCounts(*e.ReviewResult))
	}
	return string(e.Status)
}

// reviewCounts is the issue count, and the criteria met out of the total when the review
// judged any.
func reviewCounts(r domain.ReviewResult) string {
	s := plural(len(r.Issues), "issue")
	if n := len(r.Criteria); n > 0 {
		s += fmt.Sprintf(", %d/%d criteria met", n-len(r.UnmetCriteria()), n)
	}
	return s
}

func writeTools(b *strings.Builder, run domain.Run) {
	var rows []string
	for _, e := range run.Executions {
		if e.Call == nil || len(e.Call.Tools) == 0 {
			continue
		}
		type count struct {
			name string
			n    int
		}
		var counts []count
		total := 0
		for name, n := range e.Call.Tools {
			counts = append(counts, count{name, n})
			total += n
		}
		slices.SortFunc(counts, func(a, b count) int {
			return cmp.Or(b.n-a.n, strings.Compare(a.name, b.name))
		})
		parts := make([]string, len(counts))
		for i, c := range counts {
			parts[i] = fmt.Sprintf("%s %d", c.name, c.n)
		}
		rows = append(rows, fmt.Sprintf("| %d | %s | %d | %s |", e.Index, e.Action, total, cell(strings.Join(parts, ", "))))
	}
	if len(rows) == 0 {
		return
	}
	b.WriteString("\n## Tool calls\n\n| # | Step | Calls | By tool |\n| --- | --- | --- | --- |\n")
	b.WriteString(strings.Join(rows, "\n") + "\n")
}

func writeChanges(b *strings.Builder, run domain.Run) {
	var rows []string
	for _, e := range run.Executions {
		d := e.Diff
		if d == nil {
			continue
		}
		total := noValue
		if d.Run != nil {
			total = diffLine(*d.Run)
		}
		rows = append(rows, fmt.Sprintf("| %d | %s | %s | %s | %s |", e.Index, diffLine(d.Step), total,
			cell(pathList(d.NotReported)), cell(pathList(d.ReportedUnchanged))))
	}
	if len(rows) == 0 {
		return
	}
	b.WriteString("\n## Code changes\n\n")
	b.WriteString("| # | This step | Run so far | Changed, not in changed_files | In changed_files, unchanged |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	b.WriteString(strings.Join(rows, "\n") + "\n")
}

// writePathRules lists the policy.paths rules the last implement matched
// (specs/governance/SPEC.md §4.3); nothing when it matched none.
func writePathRules(b *strings.Builder, run domain.Run) {
	matches := domain.LastImplementPathRules(run)
	if len(matches) == 0 {
		return
	}
	b.WriteString("\n## Path rules\n\n| Rule | Files | Requires | Missing | Approval |\n| --- | --- | --- | --- | --- |\n")
	for _, m := range matches {
		approval := m.Approval
		if approval == "" {
			approval = noValue
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n", cell(m.Match), cell(pathList(m.Files)),
			cell(stageNames(m.RequireStages)), cell(stageNames(m.Missing)), cell(approval))
	}
}

// stageNames is a comma-separated stage list, or noValue for none.
func stageNames(stages []domain.Stage) string {
	if len(stages) == 0 {
		return noValue
	}
	names := make([]string, len(stages))
	for i, st := range stages {
		names[i] = string(st)
	}
	return strings.Join(names, ", ")
}

func writeNotes(b *strings.Builder, run domain.Run) {
	var notes []string
	for _, e := range run.Executions {
		if e.Usage != nil && e.Usage.Partial {
			notes = append(notes, fmt.Sprintf("#%d %s ended without the CLI's final report: its tokens are summed from the "+
				"messages it streamed, the output tokens are a lower bound, and its cost is unknown.", e.Index, e.Action))
		}
		if e.Call != nil && len(e.Call.MCPFailed) > 0 {
			notes = append(notes, fmt.Sprintf("#%d %s ran without MCP server(s) %s: the CLI could not start them "+
				"(run the configured command by hand to see why).", e.Index, e.Action, strings.Join(e.Call.MCPFailed, ", ")))
		}
		if e.Error != "" {
			notes = append(notes, fmt.Sprintf("#%d %s failed: %s", e.Index, e.Action, failureLine(e.Error)))
		}
	}
	if len(notes) == 0 {
		return
	}
	b.WriteString("\n## Notes\n\n")
	for _, n := range notes {
		b.WriteString("- " + oneLine(n) + "\n")
	}
}

func diffLine(d domain.DiffStat) string {
	s := fmt.Sprintf("%s, +%d −%d", plural(d.Files, "file"), d.Insertions, d.Deletions)
	if d.Binary > 0 {
		s += fmt.Sprintf(" (%d binary)", d.Binary)
	}
	return s
}

func pathList(paths []string) string {
	if len(paths) == 0 {
		return noValue
	}
	return strings.Join(paths, ", ")
}

// failureLine is the line of an error that says what went wrong: a provider error's
// "failure:" line when it has one, otherwise its first line, at most 200 characters.
func failureLine(err string) string {
	line := firstLine(err)
	for _, l := range strings.Split(err, "\n") {
		if strings.HasPrefix(l, "failure: ") {
			line = l
			break
		}
	}
	return excerpt(line, 200)
}

// cell makes s safe inside a Markdown table cell: one line, no column separator.
func cell(s string) string {
	return strings.ReplaceAll(oneLine(s), "|", `\|`)
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// duration renders milliseconds the way a person reads a run: 0.4s, 38.8s, 7m 12s, 1h 39m.
func duration(ms int64) string {
	switch {
	case ms <= 0:
		return noValue
	case ms < 60_000:
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	case ms < 3_600_000:
		return fmt.Sprintf("%dm %ds", ms/60_000, ms%60_000/1000)
	}
	return fmt.Sprintf("%dh %dm", ms/3_600_000, ms%3_600_000/60_000)
}

func tokens(n int64) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprintf("%.2fM", float64(n)/1_000_000)
}

func size(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}
