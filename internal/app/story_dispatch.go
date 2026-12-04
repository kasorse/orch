package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/story"
)

// slots is how many tasks run at once: --parallel, else story.max_parallel.
func (r *storyRunner) slots() int {
	n := r.opts.parallel
	if n == 0 {
		n = r.cfg.Story.MaxParallel
	}
	return max(n, 1)
}

// childJob is a task whose child is ready to start: the task is recorded as running, and its
// input is written.
type childJob struct {
	id   string
	pos  int
	repo string
	dir  string
	args []string
	// resume is the run the child continues, "" for a new run.
	resume string
	// log is where the child's output goes with more than one slot, and logPath its name.
	log     *os.File
	logPath string
}

// childEnd is what a child goroutine tells the loop: how its process ended.
type childEnd struct {
	id   string
	exit int
	err  error
}

// dispatchLoop is the state of the loop that runs the tasks. Only the goroutine that runs the loop
// reads or writes it, or the story's record, README, task files and the console.
type dispatchLoop struct {
	slots   int
	running map[string]*childJob
	ends    chan childEnd
	// notDone are the tasks that ended without a commit, in the order they ended; looked are the
	// tasks that ended in this loop in any way but done, which nothing looks at again in it.
	notDone []string
	looked  map[string]bool
	// stopping is whether one of them ended in a way that stops anything new from starting. A task
	// that is blocked - its child completed without a commit, exit code 6 - leaves a person to
	// commit or retry it and holds only the tasks that depend on it (specs/delivery/SPEC.md §9):
	// independent tasks go on.
	stopping bool
	// err is the first error that is not a task's status; budgetErr the budget refusal;
	// stoppedBefore the task that was ready when the operator pressed Ctrl-C.
	err           error
	budgetErr     error
	stoppedBefore string
}

// draining is whether nothing new is started: something failed or stopped, the budget is reached,
// the operator cancelled, or the loop failed.
func (lp *dispatchLoop) draining() bool {
	return lp.err != nil || lp.stopping || lp.budgetErr != nil || lp.stoppedBefore != ""
}

// ended records how a task came out of a settle or of looking at it again.
func (lp *dispatchLoop) ended(id string, status story.TaskStatus, err error) {
	switch {
	case err != nil:
		if lp.err == nil {
			lp.err = err
		}
	case status != story.TaskDone:
		lp.notDone = append(lp.notDone, id)
		if lp.looked == nil {
			lp.looked = map[string]bool{}
		}
		lp.looked[id] = true
		if status != story.TaskBlocked {
			lp.stopping = true
		}
	}
}

// dispatchAll takes the tasks to done, up to slots of them at once: the loop fills the free slots
// with the ready tasks in the story's order, waits for one child to end, settles it, and repeats
// until nothing runs and nothing is ready. A task that does not end done, the budget, a Ctrl-C or
// an error stop it from starting anything new; the children that run are waited for and settled
// first (§2).
func (r *storyRunner) dispatchAll() error {
	slots := r.slots()
	lp := &dispatchLoop{slots: slots, running: map[string]*childJob{}, ends: make(chan childEnd, slots)}
	for {
		r.fill(lp)
		if len(lp.running) == 0 {
			break
		}
		r.settleEnd(lp, <-lp.ends)
	}
	return r.conclude(lp)
}

// nextReady is the first task story.Ready names that was not looked at in this loop, does not
// wait for a task without a merge request and whose service has no task running, "" for none.
// Tasks of one service run one at a time: their tests share its ports, databases and files outside
// the worktree, and their changes meet in its merge (TODO.md S10); the next ready task of another
// service takes the slot meanwhile.
func (r *storyRunner) nextReady(looked map[string]bool, running map[string]*childJob) string {
	states := make(map[string]story.TaskStatus, len(r.rec.Tasks))
	for id, rt := range r.rec.Tasks {
		states[id] = rt.Status
	}
	busy := map[string]bool{}
	for _, job := range running {
		busy[job.repo] = true
	}
	for _, id := range story.Ready(r.spec.tasks, states) {
		if !looked[id] && !busy[r.byID[id].Repo] && len(r.withoutMR(id)) == 0 {
			return id
		}
	}
	return ""
}

// missingMR are the done tasks, in the story's order, that have no merge request and that a task
// not done yet depends on.
func (r *storyRunner) missingMR() []string {
	var missing []string
	for _, id := range r.order {
		if r.rec.Tasks[id].Status == story.TaskDone {
			continue
		}
		for _, dep := range r.withoutMR(id) {
			if !slices.Contains(missing, dep) {
				missing = append(missing, dep)
			}
		}
	}
	slices.SortFunc(missing, func(a, b string) int { return slices.Index(r.order, a) - slices.Index(r.order, b) })
	return missing
}

// fill starts ready tasks while a slot is free and nothing asks the loop to drain. A blocked task
// is looked at again, a failed or stopped one with a run is resumed, anything else is dispatched.
// A conflict task is dispatched too: its parents are merged again on the spec branch, which the
// operator may have merged by hand, and it goes from the tip if they are all in it.
func (r *storyRunner) fill(lp *dispatchLoop) {
	for !lp.draining() && len(lp.running) < lp.slots {
		id := r.nextReady(lp.looked, lp.running)
		if id == "" {
			return
		}
		if r.ctx.Err() != nil {
			lp.stoppedBefore = id
			return
		}
		pos := slices.Index(r.order, id)
		rt := r.rec.Tasks[id]
		if rt.Status == story.TaskBlocked {
			status, err := r.settleBlocked(id)
			lp.ended(id, status, err)
			continue
		}
		if err := r.checkBudgetAt(r.liveCostUSD(lp)); err != nil {
			lp.budgetErr = err
			return
		}
		job, status, err := r.prepare(pos, id, lp.slots > 1)
		if err != nil || job == nil {
			lp.ended(id, status, err)
			continue
		}
		r.launch(lp, job)
	}
}

// prepare gets a task ready to run: a failed or stopped one with a run is resumed, anything else
// is dispatched. A nil job is a task that cannot start (its parents conflict): its status is
// returned.
func (r *storyRunner) prepare(pos int, id string, logged bool) (*childJob, story.TaskStatus, error) {
	rt := r.rec.Tasks[id]
	if (rt.Status == story.TaskFailed || rt.Status == story.TaskStopped) && rt.RunID != "" {
		return r.prepareResume(pos, id, logged)
	}
	return r.prepareDispatch(pos, id, logged)
}

// launch starts the child of a job in a goroutine that only runs the process. With one slot the
// child has the terminal, under a header; with more it has no stdin and writes to its log, and
// the console gets one line.
func (r *storyRunner) launch(lp *dispatchLoop, job *childJob) {
	stdin, stdout, stderr := r.stdin, r.stdout, r.stderr
	if lp.slots > 1 {
		stdin, stdout, stderr = nil, job.log, job.log
		r.reporter.StoryTaskStarted(job.id, job.repo, job.pos+1, len(r.order), job.logPath)
	} else {
		r.reporter.StoryTaskHeader(job.id, job.repo, job.pos+1, len(r.order))
		if job.resume != "" {
			r.reporter.StoryResume(job.id, job.resume)
		}
	}
	lp.running[job.id] = job
	go func() {
		exit, err := runChild(r.ctx, r.exe, job.dir, job.args, stdin, stdout, stderr)
		lp.ends <- childEnd{id: job.id, exit: exit, err: err}
	}()
}

// settleEnd settles a task whose child ended.
func (r *storyRunner) settleEnd(lp *dispatchLoop, end childEnd) {
	job := lp.running[end.id]
	delete(lp.running, end.id)
	if job.log != nil {
		job.log.Close()
	}
	if end.err != nil {
		fmt.Fprintf(r.stderr, "Error: cannot run %s in %s: %v\n", job.args[len(job.args)-1], job.dir, end.err)
	}
	status, err := r.settle(end.id, end.exit)
	lp.ended(end.id, status, err)
}

// conclude ends the story once nothing runs. An error comes first; then the tasks that did not
// end done, the first of them in the story's order giving the story its status; then the budget,
// and a Ctrl-C before a task was started.
func (r *storyRunner) conclude(lp *dispatchLoop) error {
	switch {
	case lp.err != nil:
		return lp.err
	case len(lp.notDone) > 0:
		slices.SortFunc(lp.notDone, func(a, b string) int { return slices.Index(r.order, a) - slices.Index(r.order, b) })
		err := r.stopAll(lp.notDone)
		r.hintMissingMR(r.missingMR())
		return err
	case lp.budgetErr != nil:
		r.halt(story.StatusStopped)
		return lp.budgetErr
	case lp.stoppedBefore != "":
		r.halt(story.StatusStopped)
		return fmt.Errorf("story %s stopped before %s: %w", r.loc.slug, lp.stoppedBefore, r.ctx.Err())
	}
	if missing := r.missingMR(); len(missing) > 0 {
		r.halt(story.StatusBlocked)
		r.hintMissingMR(missing)
		return &apperr.WorkflowError{Msg: fmt.Sprintf("story %s is blocked: %s has no merge request", r.loc.slug, strings.Join(missing, ", "))}
	}
	for _, id := range r.order {
		if r.rec.Tasks[id].Status != story.TaskDone {
			r.halt(story.StatusFailed)
			return &apperr.WorkflowError{Msg: fmt.Sprintf("story %s: %s is %s and nothing else is ready", r.loc.slug, id, orPending(r.rec.Tasks[id].Status))}
		}
	}
	return r.finish()
}

// liveCostUSD is the cost the story has now: the recorded total, with each running task's recorded
// cost replaced by what its run has cost so far, from the executions in its run.json (the run is
// found as settle finds it). A run that is not there yet, or cannot be read, costs what is
// recorded. The unreadable directories are not reported: a run being written is a sibling at work.
// A run another process holds locked is not skipped here, unlike in settle: the running children's
// own runs are locked, and their cost so far is what this adds.
func (r *storyRunner) liveCostUSD(lp *dispatchLoop) float64 {
	total := r.rec.TotalCostUSD()
	if r.cfg.Story.MaxCostUSD == nil {
		return total
	}
	foundBy := map[string][]persistence.FoundRun{}
	for _, id := range r.order {
		if lp.running[id] == nil {
			continue
		}
		rt := r.rec.Tasks[id]
		found, ok := foundBy[rt.Repo]
		if !ok {
			found, _, _ = persistence.LoadRunDirs(filepath.Join(r.rec.Services[rt.Repo], runsBaseDir))
			foundBy[rt.Repo] = found
		}
		if run := pickStoryRun(found, r.loc.slug, id, rt.Attempt, rt.RunID); run != nil {
			total += max(executionsCostUSD(run), rt.CostUSD) - rt.CostUSD
		}
	}
	return total
}

// executionsCostUSD is what the steps of a run have cost so far.
func executionsCostUSD(run *domain.Run) float64 {
	spent := 0.0
	for _, ex := range run.Executions {
		if ex.Usage != nil {
			spent += ex.Usage.CostUSD
		}
	}
	return spent
}

// pickSettledRun is pickStoryRun without the runs another process holds locked: such a run is a
// sibling in progress, and what is read of it is not an end.
func pickSettledRun(found []persistence.FoundRun, slug, id string, attempt int, runID string) *domain.Run {
	found = slices.Clone(found)
	for {
		run := pickStoryRun(found, slug, id, attempt, runID)
		if run == nil {
			return nil
		}
		dir := foundRunDir(found, run)
		if dir == "" || !persistence.DirLocked(dir) {
			return run
		}
		found = slices.DeleteFunc(found, func(f persistence.FoundRun) bool { return f.Dir == dir })
	}
}

// openLog opens the log of a task's attempt for append (the file is kept when a run is resumed).
func (r *storyRunner) openLog(id string, attempt int) (*os.File, string, error) {
	dir := filepath.Join(r.loc.storyDir, "logs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, "", &apperr.ConfigError{Msg: fmt.Sprintf("%s: cannot create %s", id, dir), Err: err}
	}
	path := filepath.Join(dir, fmt.Sprintf("task-%s.%d.log", id, attempt))
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, "", &apperr.ConfigError{Msg: fmt.Sprintf("%s: cannot open the log %s", id, path), Err: err}
	}
	return f, path, nil
}

// prepareDispatch writes the task's input and freezes its file (§10.2); the child is started by
// the loop. The log is opened when logged.
func (r *storyRunner) prepareDispatch(pos int, id string, logged bool) (*childJob, story.TaskStatus, error) {
	t := r.byID[id]
	rt := r.rec.Tasks[id]
	attempt := max(rt.Attempt, 1)
	// The fallback: the child names its branch by its repository's rules, and uses this only when
	// they give none (specs/delivery/SPEC.md §9.1).
	fallback := persistence.StoryTaskBranch(r.loc.slug, id, attempt)

	// No parent: the repository's story base. One: that task's commit as it was recorded - not
	// its branch's tip now, which an operator's commit may have moved. Several: the spec branch's
	// tip after their commits are merged on it.
	baseRef, conflict, err := r.startRef(id)
	if err != nil {
		if r.ctx.Err() != nil {
			r.halt(story.StatusStopped)
		} else {
			r.halt(story.StatusFailed)
		}
		return nil, "", err
	}
	if conflict != nil {
		rt.Status, rt.Repo, rt.Conflict = story.TaskConflict, t.Repo, conflict
		r.rec.Tasks[id] = rt
		return nil, story.TaskConflict, r.persist()
	}

	// The merge request of a task with several parents targets the spec branch, which holds their
	// merge: it is on the remote before the child that needs it is dispatched (§9).
	if parents, _ := story.Parents(r.spec.tasks, id); len(parents) > 1 {
		if err := r.pushSpecBranch(t.Repo); err != nil {
			return nil, "", err
		}
	}

	var notes []story.DepNote
	for _, depID := range t.DependsOn {
		notes = append(notes, story.DepNote{ID: depID, Repo: r.byID[depID].Repo, AsBuilt: story.AsBuiltText(r.spec.data[depID])})
	}
	text, err := story.RenderInputText(r.spec.title, pos+1, len(r.order), t, r.spec.approach, r.spec.contracts, notes)
	if err != nil {
		return nil, "", &apperr.ConfigError{Msg: err.Error()}
	}
	acceptance := t.Acceptance
	if acceptance == nil {
		acceptance = []string{}
	}
	jira := jiraKey(t, rt)
	file, err := persistence.WriteStoryTaskInput(r.loc.storyDir, story.TaskInput{
		Story: r.loc.slug, Task: id, Attempt: attempt, Title: story.InputTitle(t.Title), Branch: fallback, BaseRef: baseRef,
		// The merge request's target, and the branch the child's conflict check merges against.
		BaseBranch: r.targetBranch(id), Jira: jira, Acceptance: acceptance, Text: text, NoPush: r.noPush,
	})
	if err != nil {
		return nil, "", &apperr.ConfigError{Msg: fmt.Sprintf("%s: %v", id, err)}
	}
	job := &childJob{
		id: id, pos: pos, repo: t.Repo, dir: r.rec.Services[t.Repo],
		args: r.childArgs("run", "--mode", "auto", "--story-task", file),
	}
	if logged {
		if job.log, job.logPath, err = r.openLog(id, attempt); err != nil {
			return nil, "", err
		}
	}

	// Recorded before the child starts, so a story run that dies meanwhile finds the task running.
	// Its branch is not known yet: the child's run records it (§9.1).
	r.rec.Tasks[id] = persistence.StoryTask{
		Status: story.TaskRunning, FileSHA256: story.FrozenHash(r.spec.data[id]), Attempt: attempt, Repo: t.Repo,
		BaseRef: baseRef, Jira: jira, JiraIntent: rt.JiraIntent, AbandonedCostUSD: rt.AbandonedCostUSD,
	}
	r.rec.Status = story.StatusRunning
	if err := r.persist(); err != nil {
		job.closeLog()
		return nil, "", err
	}
	return job, "", nil
}

// closeLog closes the job's log, if it has one.
func (j *childJob) closeLog() {
	if j.log != nil {
		j.log.Close()
	}
}

// prepareResume continues the run of a failed or stopped task (`resume <id> --mode auto` in its
// repository); no new run is started.
func (r *storyRunner) prepareResume(pos int, id string, logged bool) (*childJob, story.TaskStatus, error) {
	rt := r.rec.Tasks[id]
	run, err := r.loadRun(rt)
	if err != nil {
		return nil, "", &apperr.ConfigError{Msg: fmt.Sprintf("%s: cannot resume run %s of its repository", id, rt.RunID), Err: err}
	}
	if src := run.Task.Source; src == nil || src.Kind != domain.TaskSourceStory || src.Story != r.loc.slug || src.Task != id || src.Attempt != rt.Attempt {
		return nil, "", &apperr.ConfigError{Msg: fmt.Sprintf("%s: run %s is not a run of this task's attempt %d", id, rt.RunID, rt.Attempt)}
	}
	job := &childJob{
		id: id, pos: pos, repo: rt.Repo, dir: r.rec.Services[rt.Repo], resume: rt.RunID,
		args: r.childArgs("resume", rt.RunID, "--mode", "auto"),
	}
	if logged {
		if job.log, job.logPath, err = r.openLog(id, rt.Attempt); err != nil {
			return nil, "", err
		}
	}
	rt.Status = story.TaskRunning
	r.rec.Tasks[id] = rt
	r.rec.Status = story.StatusRunning
	if err := r.persist(); err != nil {
		job.closeLog()
		return nil, "", err
	}
	return job, "", nil
}

// settleBlocked counts a blocked task done once its branch has a commit beyond its base: the
// operator committed in the kept worktree.
func (r *storyRunner) settleBlocked(id string) (story.TaskStatus, error) {
	rt := r.rec.Tasks[id]
	if rt.Branch == "" {
		return story.TaskBlocked, nil
	}
	repo, err := repository.Open(r.bg, r.rec.Services[rt.Repo], r.osExec)
	if err != nil {
		return "", err
	}
	tip, exists, err := repo.BranchTip(r.bg, rt.Branch)
	if err != nil {
		return "", err
	}
	if !exists {
		return story.TaskBlocked, nil
	}
	n, err := repo.CommitsBeyond(r.bg, rt.BaseRef, rt.Branch)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return story.TaskBlocked, nil
	}
	run, err := r.loadRun(rt)
	if err != nil {
		return "", &apperr.ConfigError{Msg: fmt.Sprintf("%s: cannot read run %s of its repository", id, rt.RunID), Err: err}
	}
	return r.complete(id, rt, run, tip)
}

// mapRunStatus is the task status a run's end gives (§10.2): completed with a commit is done,
// completed without one is blocked, failed is failed, and anything else - stopped, or a run
// whose process died - is stopped, which a resume continues.
func mapRunStatus(run *domain.Run) story.TaskStatus {
	switch run.Status {
	case domain.RunCompleted:
		if run.Commit != "" {
			return story.TaskDone
		}
		return story.TaskBlocked
	case domain.RunFailed:
		return story.TaskFailed
	}
	return story.TaskStopped
}

// noteUnreadable records the unreadable run directories under runs: one of this story's tasks (by
// its task.source) is warned about at once, the rest only counted for reportUnreadable - old runs
// of other work would otherwise fill the console (TODO.md S8). A run another process holds locked
// is a sibling in progress, not a damaged run.
func (r *storyRunner) noteUnreadable(runs string, bad []persistence.UnreadableDir) {
	for _, b := range bad {
		if persistence.DirLocked(b.Dir) {
			continue
		}
		if persistence.RunStory(b.Dir) == r.loc.slug {
			if !r.warned[b.Dir] {
				if r.warned == nil {
					r.warned = map[string]bool{}
				}
				r.warned[b.Dir] = true
				fmt.Fprintf(r.stderr, "Warning: %s is a run of this story that cannot be read and is ignored: %v\n", b.Dir, b.Err)
			}
			continue
		}
		if r.unreadable == nil {
			r.unreadable = map[string]map[string]bool{}
		}
		if r.unreadable[runs] == nil {
			r.unreadable[runs] = map[string]bool{}
		}
		r.unreadable[runs][b.Dir] = true
	}
}

// runCostUSD is what the run reported it cost; false when it has no outcome and so no cost is
// known.
func runCostUSD(run *domain.Run) (float64, bool) {
	if run.Outcome == nil {
		return 0, false
	}
	return run.Outcome.Usage.CostUSD, true
}

// settle finds the run of the task's current attempt and records what became of the task. exit
// is the exit code of the child that ran it, -1 when there was none (a reconciliation).
func (r *storyRunner) settle(id string, exit int) (story.TaskStatus, error) {
	rt := r.rec.Tasks[id]
	found, bad, err := persistence.LoadRunDirs(filepath.Join(r.rec.Services[rt.Repo], runsBaseDir))
	if err != nil {
		fmt.Fprintf(r.stderr, "Warning: cannot list the runs of %s: %v\n", rt.Repo, err)
	}
	r.noteUnreadable(filepath.Join(r.rec.Services[rt.Repo], runsBaseDir), bad)
	run := pickSettledRun(found, r.loc.slug, id, rt.Attempt, rt.RunID)

	// No run: the child failed before it made one (its own fail-fast chain, a refused input).
	// The task is failed - or stopped, if the operator cancelled - and dispatched again.
	if run == nil {
		rt.Status, rt.RunID = story.TaskFailed, ""
		detail := "no run was found"
		if exit >= 0 {
			detail = fmt.Sprintf("no run was found; the child exited with code %d", exit)
		}
		if r.ctx.Err() != nil {
			rt.Status, detail = story.TaskStopped, "cancelled before a run was recorded"
		}
		r.rec.Tasks[id] = rt
		r.reporter.StoryTaskResult(id, string(rt.Status), detail)
		return rt.Status, r.persist()
	}

	rt.RunID = run.ID
	readBranch(&rt, run)
	cost, known := runCostUSD(run)
	if known {
		// A resumed run's outcome holds the cost of its earlier attempts: replaced, not added.
		rt.CostUSD = cost
	}
	status := mapRunStatus(run)
	if status == story.TaskDone {
		return r.complete(id, rt, run, run.Commit)
	}
	// A call the operator's Ctrl-C ended fails its step, so its run is failed rather than stopped;
	// the task is stopped all the same, and the next story run resumes the run.
	if status == story.TaskFailed && r.ctx.Err() != nil {
		status = story.TaskStopped
	}

	rt.Status = status
	r.rec.Tasks[id] = rt
	r.reporter.StoryTaskResult(id, string(status), runDetail(run))
	if err := r.persist(); err != nil {
		return "", err
	}
	if !known && r.cfg.Story.MaxCostUSD != nil {
		r.halt(story.StatusStopped)
		return "", &apperr.LimitExceededError{Reason: fmt.Sprintf("Story status: stopped\nReason: the cost of run %s is unknown, so story.max_cost_usd cannot be checked", run.ID)}
	}
	return status, nil
}

// runDetail is the one-line reason shown for a run that did not end in a commit.
func runDetail(run *domain.Run) string {
	if run.Status == domain.RunCompleted {
		return "the run completed without a commit"
	}
	reason := strings.Join(strings.Fields(run.FailureReason), " ")
	if len(reason) > 160 {
		reason = reason[:160] + "…"
	}
	if reason == "" {
		return "run " + run.ID
	}
	return reason
}
