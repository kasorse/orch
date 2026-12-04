package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/logging"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/story"
)

// hintMissingMR says which done tasks hold back the tasks that depend on them for want of a merge
// request, and how to go on.
func (r *storyRunner) hintMissingMR(missing []string) {
	for _, id := range missing {
		rt := r.rec.Tasks[id]
		var waiting []string
		for _, other := range r.order {
			if r.rec.Tasks[other].Status != story.TaskDone && slices.Contains(r.withoutMR(other), id) {
				waiting = append(waiting, other)
			}
		}
		r.reporter.StoryHint(
			fmt.Sprintf("blocked: %s has no merge request, so %s was not started.", id, strings.Join(waiting, ", ")),
			fmt.Sprintf("Why: its child ended with exit code 6 - the branch %s (commit %s) is committed, but its push did not open a merge request; "+
				"see mr in run %s.", rt.Branch, shortSHA(rt.Commit), rt.RunID),
			fmt.Sprintf("Fix: push %s and open its merge request to its target by hand, then record it in %s: tasks.%s.mr {\"iid\": <n>, \"url\": \"<url>\"}, and run the story again.",
				rt.Branch, filepath.Join(r.loc.storyDir, persistence.StoryRecordFile), id))
	}
}

// readMR copies into the task the merge request its run's push opened; none when the push opened
// none (the task is then held back from the tasks that depend on it, withoutMR).
func readMR(rt *persistence.StoryTask, run *domain.Run) {
	rt.MR = nil
	if m := run.MR; m != nil && m.State == domain.MRCreated {
		rt.MR = &persistence.StoryMR{IID: m.IID, URL: m.URL}
	}
}

// complete records a task as done with its commit: As built in its file, then the record, then
// README.md (§10.3), in that order, so that a story run that dies between them finds the task
// running with a completed run and settles it again without writing As built twice.
func (r *storyRunner) complete(id string, rt persistence.StoryTask, run *domain.Run, commit string) (story.TaskStatus, error) {
	rt.Status, rt.Commit, rt.RunID = story.TaskDone, commit, run.ID
	readBranch(&rt, run)
	readMR(&rt, run)
	// The child's merge request targets its run's base_branch, which the input took from the
	// story's target: what the end table prints.
	if w := run.Worktree; w != nil && w.BaseBranch != r.targetBranch(id) {
		fmt.Fprintf(r.stderr, "Warning: %s: its run targeted %s, but the story's target for it is %s\n", id, w.BaseBranch, r.targetBranch(id))
	}
	if err := r.writeAsBuilt(id, rt, run); err != nil {
		return "", err
	}
	r.rec.Tasks[id] = rt
	if err := r.persist(); err != nil {
		return "", err
	}
	detail := "commit " + shortSHA(commit)
	if rt.MR != nil {
		detail += ", " + logging.StoryMRLabel(rt.MR.IID, rt.MR.URL)
	}
	r.reporter.StoryTaskResult(id, string(story.TaskDone), detail)
	return story.TaskDone, nil
}

// writeAsBuilt appends the As built section to the task's file. The file must still be what was
// dispatched; Go writes only below the frozen part, so its hash is unchanged.
func (r *storyRunner) writeAsBuilt(id string, rt persistence.StoryTask, run *domain.Run) error {
	path := r.spec.files[id]
	current, err := os.ReadFile(path)
	if err != nil {
		return &apperr.ConfigError{Msg: "cannot read " + path, Err: err}
	}
	if story.FrozenHash(current) != rt.FileSHA256 {
		return &apperr.ConfigError{Msg: fmt.Sprintf("%s: its task file %s was changed while the task ran, so its As built record is not written; "+
			"revert the change and run the story again", id, path)}
	}
	if story.AsBuiltText(current) != "" {
		r.spec.data[id] = current
		return nil
	}
	updated := story.AppendAsBuilt(current, r.asBuilt(id, rt, run))
	if story.FrozenHash(updated) != rt.FileSHA256 {
		return fmt.Errorf("%s: appending As built changed the frozen part of %s", id, path)
	}
	if err := persistence.ReplaceFile(path, updated); err != nil {
		return fmt.Errorf("%s: write As built to %s: %w", id, path, err)
	}
	r.spec.data[id] = updated
	return nil
}

// asBuilt is the record of a done task, from the run's own record; the one thing a model wrote in
// it is the implement step's summary_short.
func (r *storyRunner) asBuilt(id string, rt persistence.StoryTask, run *domain.Run) story.AsBuilt {
	base := r.rec.Bases[rt.Repo]
	stackedOn := base.Branch
	if label := r.startLabel(id); label != "" {
		stackedOn = label
	}
	ab := story.AsBuilt{
		Date: time.Now().Format("2006-01-02"), RunID: run.ID, Repo: rt.Repo, Status: string(run.Status),
		FixIterations: run.FixIterations, Branch: rt.Branch, Base: stackedOn, BaseSHA: rt.BaseRef, Commit: rt.Commit,
		CostUSD: rt.CostUSD, BaseBranch: base.Branch,
	}
	if o := run.Outcome; o != nil {
		ab.TestsPassed = o.TestsPassedFinal != nil && *o.TestsPassedFinal
		ab.ReviewVerdict = string(o.ReviewVerdict)
	}
	if run.Worktree != nil {
		ab.Conflicts = strings.Join(run.Worktree.Conflicts, ", ")
	}
	store := persistence.NewStore(filepath.Join(r.rec.Services[rt.Repo], runsBaseDir))
	ab.Summary = implementSummary(store, run)
	return ab
}

// implementSummary is the summary_short of the run's last completed implement step, or "".
func implementSummary(store *persistence.Store, run *domain.Run) string {
	for i := len(run.Executions) - 1; i >= 0; i-- {
		ex := run.Executions[i]
		if ex.Action != domain.ActionImplement || ex.Status != domain.StepCompleted {
			continue
		}
		data, err := store.ReadArtifact(run.ID, ex.Index, domain.ActionImplement)
		if err != nil {
			return ""
		}
		var artifact struct {
			SummaryShort string `json:"summary_short"`
		}
		if err := json.Unmarshal(data, &artifact); err != nil {
			return ""
		}
		return artifact.SummaryShort
	}
	return ""
}

// stopAll ends the story at the tasks that did not get to done, given in the story's order: the
// story takes the status of the first, the operator is told what to do next for each of them,
// and the error is the command's.
func (r *storyRunner) stopAll(ids []string) error {
	id := ids[0]
	status := r.rec.Tasks[id].Status
	storyStatus := story.StatusFailed
	switch status {
	case story.TaskBlocked, story.TaskConflict:
		storyStatus = story.StatusBlocked
	case story.TaskStopped:
		storyStatus = story.StatusStopped
	}
	r.halt(storyStatus)

	for _, notDone := range ids {
		r.hints(notDone)
	}
	if held := r.heldByStop(ids); len(held) > 0 {
		r.reporter.StoryNote(fmt.Sprintf("not started because of the stop: %s - ready, the next story run starts them", strings.Join(held, ", ")))
	}
	if status == story.TaskStopped && r.ctx.Err() != nil {
		return fmt.Errorf("story %s stopped at %s: %w", r.loc.slug, id, r.ctx.Err())
	}
	return &apperr.WorkflowError{Msg: fmt.Sprintf("story %s is %s: %s is %s", r.loc.slug, storyStatus, id, status)}
}

// heldByStop are the tasks that were ready to start when the story stopped and were not started for
// it, in the story's order: the tasks that did not end done (ids) are not among them, nor a task
// that waits for a merge request (TODO.md S8).
func (r *storyRunner) heldByStop(ids []string) []string {
	states := make(map[string]story.TaskStatus, len(r.rec.Tasks))
	for id, rt := range r.rec.Tasks {
		states[id] = rt.Status
	}
	var held []string
	for _, id := range story.Ready(r.spec.tasks, states) {
		if !slices.Contains(ids, id) && len(r.withoutMR(id)) == 0 {
			held = append(held, id)
		}
	}
	return held
}

// hints tells the operator what to do next for a task that did not get to done.
func (r *storyRunner) hints(id string) {
	rt := r.rec.Tasks[id]
	status := rt.Status
	dir := logging.ShellWord(r.dirArg)
	next := persistence.StoryTaskBranch(r.loc.slug, id, rt.Attempt+1)
	switch {
	case status == story.TaskConflict:
		r.reporter.StoryConflict(id, rt.Conflict.Parents, rt.Conflict.Files, persistence.StorySpecBranch(r.loc.slug), r.conflictHints(rt)...)
	case status == story.TaskBlocked:
		r.reporter.StoryHint(r.blockedHints(id, rt, dir, next)...)
	case rt.RunID != "":
		r.reporter.StoryHint(append(r.runFailureHints(id, rt),
			fmt.Sprintf("Fix the cause, then: orchestrator story run %s - resumes run %s from the step that did not finish (a timeout, a cancel, a fixed config or environment)", dir, rt.RunID),
			fmt.Sprintf("Or, when the task itself was wrong or too big: edit %s, then: orchestrator story run %s --retry %s - abandons the run and starts the task again on %s", r.spec.files[id], dir, id, next))...)
	default:
		where := "the output above"
		if p := filepath.Join(r.loc.storyDir, "logs", fmt.Sprintf("task-%s.%d.log", id, rt.Attempt)); fileExists(p) {
			where = p
		}
		r.reporter.StoryHint(
			"Why: the task's child run stopped before it created a run: its checks before any model call refused it (the config, a missing or unverified CLI, a dirty or red repository, the task's input).",
			"Where: the error is in "+where+".",
			fmt.Sprintf("Fix that, then: orchestrator story run %s - dispatches %s again", dir, id))
	}
}

// runFailureHints say how a task's run ended: its status, the step that failed, the reason the
// run recorded (which names its own fixes), and where the summary and the step's logs are.
func (r *storyRunner) runFailureHints(id string, rt persistence.StoryTask) []string {
	run, err := r.loadRun(rt)
	if err != nil {
		return []string{fmt.Sprintf("Why: run %s of %s cannot be read: %v", rt.RunID, id, err)}
	}
	store := persistence.NewStore(filepath.Join(r.rec.Services[rt.Repo], runsBaseDir))
	why := fmt.Sprintf("Why: run %s is %s", run.ID, run.Status)
	var failed *domain.StepExecution
	for i := len(run.Executions) - 1; i >= 0; i-- {
		if run.Executions[i].Status == domain.StepFailed {
			failed = &run.Executions[i]
			break
		}
	}
	if failed != nil {
		why += fmt.Sprintf(" at step %d (%s)", failed.Index, failed.Action)
	}
	reason := run.FailureReason
	if reason == "" && failed != nil {
		reason = failed.Error
	}
	if reason == "" {
		reason = "no reason was recorded: the child was stopped or its process died"
	}
	hints := []string{why + ":"}
	for _, l := range strings.Split(strings.TrimSpace(reason), "\n") {
		hints = append(hints, "  "+l)
	}
	hints = append(hints, fixCauseHint(run, store)...)
	where := "Details: " + filepath.Join(store.RunDir(run.ID), "summary.md")
	if failed != nil {
		where += ", the step's output: " + store.LogPath(run.ID, failed.Index, failed.Action, "stderr") + " (and .stdout.log)"
	}
	return append(hints, where)
}

// fixCauseHint is the run's last red test or failed review, with where its output is: what sent the
// run back to implement, so a stop in the fix loop - no progress, max_fix_iterations, an implement
// that failed - names the failure it was fixing (TODO.md S8). Empty when the run had neither.
func fixCauseHint(run *domain.Run, store *persistence.Store) []string {
	for i := len(run.Executions) - 1; i >= 0; i-- {
		e := run.Executions[i]
		if t := e.TestResult; t != nil && !t.Success {
			what, logAction := fmt.Sprintf("exit code %d", t.ExitCode), e.Action
			switch {
			case t.FailedCheck != "":
				what = fmt.Sprintf("the check %s failed (exit code %d)", t.FailedCheck, t.ExitCode)
				logAction = e.Action + domain.ActionType("."+t.FailedCheck)
			case len(t.FailedTests) > 0:
				what = fmt.Sprintf("%d failing test(s): %s", len(t.FailedTests), listSome(t.FailedTests, 5))
			}
			return []string{fmt.Sprintf("Led to it: step %d (%s) was red, %s; its output: %s", e.Index, e.Action, what,
				store.LogPath(run.ID, e.Index, logAction, "stdout"))}
		}
		if rv := e.ReviewResult; rv != nil && rv.Decide() == domain.ReviewFail {
			blocking := 0
			for _, issue := range rv.Issues {
				if issue.Severity == domain.SeverityCritical || issue.Severity == domain.SeverityHigh {
					blocking++
				}
			}
			return []string{fmt.Sprintf("Led to it: step %d (%s) failed, %d critical or high issue(s), %d unmet criteria; the review: %s",
				e.Index, e.Action, blocking, len(rv.UnmetCriteria()), filepath.Join(store.RunDir(run.ID), e.ArtifactPath))}
		}
	}
	return nil
}

// listSome joins the first n of items, and says how many more there are.
func listSome(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:n], ", "), len(items)-n)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// blockedHints says why a blocked task's run made no commit and what each way on is, read from
// the run: an empty change and a change held back want different steps.
func (r *storyRunner) blockedHints(id string, rt persistence.StoryTask, dir, next string) []string {
	again := "then: orchestrator story run " + dir + " (a task whose branch has a commit beyond its base counts as done)"
	retry := fmt.Sprintf("orchestrator story run %s --retry %s (a new run on %s)", dir, id, next)
	run, err := r.loadRun(rt)
	if err != nil {
		return []string{
			fmt.Sprintf("Why: its run %s made no commit on %s (the run cannot be read: %v).", rt.RunID, rt.Branch, err),
			"Fix: commit the work on " + rt.Branch + ", " + again,
			"Or run the task again: " + retry,
		}
	}
	repoDir := logging.ShellWord(r.rec.Services[rt.Repo])
	wt := ""
	if w := run.Worktree; w != nil && !w.Removed && w.Path != "" && fileExists(w.Path) {
		wt = logging.ShellWord(w.Path)
	}

	if o := run.Outcome; o == nil || o.Diff == nil || o.Diff.Files == 0 {
		why := "Why: the run completed, but implement changed no file, so there was nothing to commit."
		store := persistence.NewStore(filepath.Join(r.rec.Services[rt.Repo], runsBaseDir))
		if s := implementSummary(store, run); s != "" {
			why += fmt.Sprintf(" Its summary: %q.", s)
		}
		mark := fmt.Sprintf("git -C %s branch -f %s \"$(git -C %s commit-tree -p %s -m '%s: nothing to change' %s^{tree})\"",
			repoDir, rt.Branch, repoDir, rt.Branch, id, rt.Branch)
		if wt != "" {
			mark = fmt.Sprintf("git -C %s commit --allow-empty -m '%s: nothing to change'", wt, id)
		}
		return []string{
			why,
			"If the work is already in the code base, mark the task done with an empty commit: " + mark + ", " + again,
			"If the task still needs work, make its file " + r.spec.files[id] + " say what is missing, and: " + retry,
		}
	}

	var reasons []string
	if run.Outcome.ReviewVerdict == domain.ReviewFail {
		reasons = append(reasons, "the review failed")
	}
	if run.Outcome.ApprovalRequired {
		reasons = append(reasons, "a policy.paths rule with approval: manual matched the change")
	}
	if n := len(run.SecretFindings); n > 0 {
		reasons = append(reasons, fmt.Sprintf("the secret scan reported %d new finding(s)", n))
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "the implementation gave no commit message (summary_short)")
	}
	hints := []string{fmt.Sprintf("Why: the run changed %d file(s) but did not commit them: %s.", run.Outcome.Diff.Files, strings.Join(reasons, "; "))}
	if wt != "" {
		hints = append(hints, fmt.Sprintf("Fix: check the change (git -C %s diff HEAD), commit it: git -C %s add -A && git -C %s commit, %s", wt, wt, wt, again))
	} else {
		hints = append(hints, "Its worktree is gone, and the uncommitted change with it.")
	}
	return append(hints, "Or drop the change and run the task again: "+retry)
}

// finish ends a story whose tasks are all done (§10.4): the story is completed, and the table of
// branches and merge request targets is printed.
func (r *storyRunner) finish() error {
	r.rec.Status = story.StatusCompleted
	if err := r.persist(); err != nil {
		return err
	}
	rows := make([]logging.StoryEndRow, 0, len(r.order))
	for _, id := range r.order {
		rt := r.rec.Tasks[id]
		row := logging.StoryEndRow{ID: id, Repo: rt.Repo, Branch: rt.Branch, Target: r.targetBranch(id), Commit: rt.Commit, Jira: rt.Jira}
		if rt.MR != nil {
			row.MR = logging.StoryMRLabel(rt.MR.IID, rt.MR.URL)
		}
		if run, err := r.loadRun(rt); err == nil && run.Worktree != nil {
			row.Conflicts = strings.Join(run.Worktree.Conflicts, ", ")
		}
		rows = append(rows, row)
	}
	r.reporter.StoryEnd(rows)
	return r.landAll()
}
