package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/logging"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/story"
)

const (
	storyRunUsage    = "usage: orchestrator story run <spec-dir> [--retry <ID>] [--parallel <N>] [--mode auto] [--claude-auth auto|api|login] [--codex-auth auto|api|login]"
	storyStatusUsage = "usage: orchestrator story status <spec-dir>"
	storyUsage       = `usage: orchestrator story plan [--jira <KEY|URL>] [--repo <name>]... "<task>"   or   ` +
		`orchestrator story run <spec-dir> [--retry <ID>] [--parallel <N>]   or   orchestrator story status <spec-dir>`
)

// childWaitDelay is how long a child that was told to stop (SIGINT) has to finish its work -
// record its run as stopped - before it is killed.
const childWaitDelay = 30 * time.Second

// storyRunOptions are the command line of story run.
type storyRunOptions struct {
	// configPath is --config; without explicitConfig it is the default name, looked for in the
	// story home rather than in the working directory.
	configPath     string
	explicitConfig bool
	mode           domain.RunMode
	claudeAuth     string
	codexAuth      string
	// retry is the task --retry names, or "".
	retry string
	// parallel is --parallel: how many ready tasks run at once, in place of story.max_parallel; 0
	// when not given.
	parallel int
	verbose  bool
}

// selfExecutable is the path of this binary, symlinks resolved: the children of a story run are
// the orchestrator itself (specs/story/SPEC.md §15).
func selfExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", &apperr.ConfigError{Msg: "cannot find the orchestrator's own executable", Err: err}
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return exe, nil
}

// runChild runs exe with args (argv only) in dir with the given stdio, and returns its exit
// code: -1 when it was killed by a signal or never started (err is then set for the latter).
// Cancelling ctx sends the child SIGINT, as Ctrl-C does, so it can record its run as stopped; it
// is killed only after childWaitDelay.
func runChild(ctx context.Context, exe, dir string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return runChildEnv(ctx, exe, dir, nil, args, stdin, stdout, stderr)
}

// runChildEnv is runChild with the child's whole environment; nil inherits this process's.
func runChildEnv(ctx context.Context, exe, dir string, env, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = childWaitDelay
	err := cmd.Run()
	if cmd.ProcessState != nil {
		return cmd.ProcessState.ExitCode(), nil
	}
	return -1, err
}

// storyRun is `orchestrator story run <dir>` (specs/story/SPEC.md §10): it checks everything that
// can be checked before anything runs, asks once at the first start, and then runs the tasks in
// order, each as a child `run --story-task`, stopping at the first that does not end in a
// commit. dirArg is the spec directory; the story's state lives in its home's
// .orchestrator/stories/<slug>/.
func storyRun(ctx context.Context, dirArg string, opts storyRunOptions, stdin io.Reader, stdout, stderr io.Writer) error {
	reporter := newReporter(stdout, opts.verbose)
	defer reporter.Finish()

	osExec := execution.NewOSProcessExecutor()
	registry := newRegistry(osExec)

	loc, err := locateStory(ctx, osExec, dirArg)
	if err != nil {
		return err
	}

	// The home's whole fail-fast chain (§10.1 point 1). Without --config the config is the
	// home's, whatever the working directory is.
	configPath := opts.configPath
	if !opts.explicitConfig && !filepath.IsAbs(configPath) {
		configPath = filepath.Join(loc.home, configPath)
	}
	// With jira.create the credentials are checked here, before any request or child (§10.1 point 1).
	needJira := func(c config.Config) config.DependencyOptions {
		return config.DependencyOptions{Jira: c.Jira != nil && c.Jira.Create != nil}
	}
	cfg, _, _, _, _, err := loadAndValidateConfig(configPath, opts.claudeAuth, opts.codexAuth, registry, osExec, reporter, needJira)
	if err != nil {
		return err
	}
	if cfg.Story == nil {
		return &apperr.ConfigError{Msg: fmt.Sprintf("story run needs a story section in %s (specs/story/SPEC.md §5)", configPath)}
	}
	exe, err := selfExecutable()
	if err != nil {
		return err
	}

	// The story directory is held by the one story run that owns it, until it returns.
	unlock, err := persistence.LockStory(loc.storyDir)
	if err != nil {
		return err
	}
	defer unlock()

	r := &storyRunner{
		ctx: ctx, bg: context.WithoutCancel(ctx), dirArg: dirArg, opts: opts, cfg: cfg, osExec: osExec,
		reporter: reporter, stdin: stdin, stdout: stdout, stderr: stderr, exe: exe, loc: loc,
		noPush: !cfg.Story.PushEnabled(),
	}
	return r.run()
}

// storyRunner is one story run: the story's spec and record, and what it needs to start
// children and to find what they did.
type storyRunner struct {
	ctx context.Context
	// bg is ctx without its cancellation: what is done after a child ended - reading its run,
	// recording its result - must also happen when the operator pressed Ctrl-C.
	bg       context.Context
	dirArg   string
	opts     storyRunOptions
	cfg      config.Config
	osExec   execution.ProcessExecutor
	reporter *logging.ConsoleReporter
	stdin    io.Reader
	stdout   io.Writer
	stderr   io.Writer
	exe      string

	loc   storyLocation
	spec  storySpec
	rec   persistence.StoryRecord
	byID  map[string]story.Task
	order []string
	roots []string
	cands []serviceCandidate

	// fingerprints are the git fingerprints the pre-run checks took, by service; merged is the
	// services whose fingerprint was compared again before their first merge in this run.
	fingerprints map[string]string
	merged       map[string]bool
	// remotes are the git remotes the services deliver to (their delivery.remote), by service.
	remotes map[string]string
	// noPush is the story home's story.push: false (specs/delivery-push §4): no task, spec branch
	// or service pushes or needs a remote, and the result lands on the base branches.
	noPush bool
	// unreadable are the run directories settle found that this version cannot read, by runs
	// directory, reported once at the end (reportUnreadable); warned are those of this story's
	// tasks, each warned about at once.
	unreadable map[string]map[string]bool
	warned     map[string]bool
}

func (r *storyRunner) run() error {
	if err := r.load(); err != nil {
		return err
	}
	if err := r.checkLiveRuns(); err != nil {
		return err
	}
	if err := r.checkServices(); err != nil {
		return err
	}
	if err := r.checkBudget(); err != nil {
		return err
	}
	if err := r.checkJiraChildren(); err != nil {
		return err
	}
	continued := r.rec.ApprovedAt != nil
	if err := r.approve(); err != nil {
		return err
	}
	// The spec branch exists before the Jira children and any dispatch (§1).
	if err := r.createSpecBranches(continued); err != nil {
		return err
	}
	// and is on the remote before any merge request targets it (§9).
	if err := r.pushSpecBranches(); err != nil {
		return err
	}
	// Nothing is written to Jira before the operator's answer (§6), and nothing is dispatched
	// before the issues exist (§12.2).
	if err := r.createJiraChildren(); err != nil {
		return err
	}
	if err := r.reconcile(); err != nil {
		return err
	}
	if err := r.applyRetry(); err != nil {
		return err
	}
	defer r.reportUnreadable()
	return r.dispatchAll()
}

// load reads the record and the spec, and checks them as a whole (§10.1 point 2): the tasks parse
// and validate, and no task that was dispatched has changed since.
func (r *storyRunner) load() error {
	spec, err := readStorySpec(r.loc.specDir, r.loc.slug)
	if err != nil {
		return err
	}
	r.spec = spec

	recFile := filepath.Join(r.loc.storyDir, persistence.StoryRecordFile)
	rec, err := persistence.LoadStoryRecord(recFile)
	switch {
	case err == nil:
		if rec.Slug != r.loc.slug || rec.SpecDir != r.loc.specRel {
			return &apperr.ConfigError{Msg: fmt.Sprintf("%s belongs to the spec in %s, not to %s", recFile, rec.SpecDir, r.loc.specRel)}
		}
	case errors.Is(err, fs.ErrNotExist):
		// A hand-written spec: its record is built here, and its services at the first start.
		rec = persistence.StoryRecord{
			Slug: r.loc.slug, SpecDir: r.loc.specRel, CreatedAt: time.Now().UTC(),
			Services: map[string]string{}, Status: story.StatusPlanned,
		}
	default:
		return &apperr.ConfigError{Msg: "cannot use the story record", Err: err}
	}
	r.rec = rec
	if r.rec.Tasks == nil {
		r.rec.Tasks = map[string]persistence.StoryTask{}
	}
	if r.rec.Services == nil {
		r.rec.Services = map[string]string{}
	}

	r.roots, err = r.cfg.Story.ResolveRoots(r.loc.home)
	if err != nil {
		return &apperr.ConfigError{Msg: err.Error()}
	}
	if r.cands, err = candidates(r.roots, r.loc.home); err != nil {
		return &apperr.ConfigError{Msg: err.Error()}
	}
	var names []string
	for _, c := range r.cands {
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	if err := story.Validate(spec.tasks, names, r.cfg.Story.MaxTasks); err != nil {
		return &apperr.ConfigError{Msg: fmt.Sprintf("the spec in %s is not valid: %v", r.loc.specRel, err)}
	}
	r.byID = make(map[string]story.Task, len(spec.tasks))
	for _, t := range spec.tasks {
		r.byID[t.ID] = t
	}
	r.order = story.Order(spec.tasks)
	for _, id := range r.order {
		if err := story.CheckAcceptance(id+": acceptance", r.byID[id].Acceptance, r.cfg.Story.MaxAcceptanceChars); err != nil {
			return &apperr.ConfigError{Msg: err.Error()}
		}
	}

	// A dispatched task is frozen: what ran is what the record says (SPEC A6).
	for _, id := range slices.Sorted(maps.Keys(r.rec.Tasks)) {
		rt := r.rec.Tasks[id]
		if _, ok := r.byID[id]; !ok {
			if rt.Status == story.TaskPending && rt.Attempt == 0 {
				continue
			}
			return &apperr.ConfigError{Msg: fmt.Sprintf("%s: story.json has the state of this task, but it has no task file in %s", id, r.loc.specRel)}
		}
		// A conflict task was never dispatched: its file is read again when it is.
		if rt.Status == story.TaskPending || rt.Status == story.TaskConflict || id == r.opts.retry {
			continue
		}
		if story.FrozenHash(r.spec.data[id]) != rt.FileSHA256 {
			msg := fmt.Sprintf("%s: its task file %s was changed after the task was dispatched (the part above \"## As built\" is frozen); "+
				"revert the change", id, r.spec.files[id])
			if rt.Status != story.TaskDone {
				msg += fmt.Sprintf(", or dispatch the task again with its new text: orchestrator story run %s --retry %s", logging.ShellWord(r.dirArg), id)
			}
			return &apperr.ConfigError{Msg: msg}
		}
	}

	if id := r.opts.retry; id != "" {
		rt, ok := r.rec.Tasks[id]
		switch {
		case r.byID[id].ID == "":
			return &apperr.ConfigError{Msg: fmt.Sprintf("--retry %s: the story has no such task", id)}
		case !ok || !retryable(rt.Status, true):
			return &apperr.ConfigError{Msg: fmt.Sprintf("--retry %s: the task is %s; only a failed, stopped or blocked task is dispatched again", id, orPending(rt.Status))}
		}
	}
	return nil
}

func orPending(s story.TaskStatus) story.TaskStatus {
	if s == "" {
		return story.TaskPending
	}
	return s
}

// retryable reports whether --retry may abandon a task in status s. A running task counts when
// running is allowed: it is settled before the retry is applied.
func retryable(s story.TaskStatus, running bool) bool {
	switch s {
	case story.TaskFailed, story.TaskStopped, story.TaskBlocked:
		return true
	case story.TaskRunning:
		return running
	}
	return false
}

// checkServices is §10.1 point 3 for every repository the tasks that are not done name, in
// name order: it is found as in §7.1, is the recorded path, is a git checkout with a commit and
// no submodules, has its story base branch, holds no story branch the record does not know, and
// passes `orchestrator validate`.
func (r *storyRunner) checkServices() error {
	need := map[string]bool{}
	for _, id := range r.order {
		if r.rec.Tasks[id].Status != story.TaskDone {
			need[r.byID[id].Repo] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(need)) {
		found, err := findServices(r.ctx, r.osExec, "", nil, []string{name}, r.cands, r.roots, r.cfg.Story.MaxServices)
		if err != nil {
			return &apperr.ConfigError{Msg: err.Error()}
		}
		path := found[0].Path
		if recorded, ok := r.rec.Services[name]; ok {
			if !samePath(recorded, path) {
				return &apperr.ConfigError{Msg: fmt.Sprintf("service %s is %s now, but the story was started with %s (story.json)", name, path, recorded)}
			}
		} else {
			r.rec.Services[name] = path
		}
		if err := r.checkRepository(name, path); err != nil {
			return err
		}
	}
	return nil
}

func (r *storyRunner) checkRepository(name, path string) error {
	repo, err := repository.Open(r.ctx, path, r.osExec)
	if err != nil {
		return err
	}
	if has, err := repo.HasCommit(r.ctx); err != nil {
		return err
	} else if !has {
		return &apperr.ConfigError{Msg: fmt.Sprintf("service %s (%s) has no commit: a story needs a commit to start from", name, path)}
	}
	if _, err := os.Lstat(filepath.Join(path, ".gitmodules")); err == nil {
		return &apperr.ConfigError{Msg: fmt.Sprintf("service %s (%s) has submodules (.gitmodules): a worktree run does not cover them", name, path)}
	}

	if b, ok := r.rec.Bases[name]; ok {
		if _, exists, err := repo.BranchTip(r.ctx, b.Branch); err != nil {
			return err
		} else if !exists {
			return &apperr.ConfigError{Msg: fmt.Sprintf("service %s: the story base branch %s (story.json) does not exist any more in %s", name, b.Branch, path)}
		}
		if b.SpecBranch != "" {
			if _, exists, err := repo.BranchTip(r.ctx, b.SpecBranch); err != nil {
				return err
			} else if !exists {
				return &apperr.ConfigError{Msg: fmt.Sprintf("service %s: the spec branch %s (story.json) does not exist any more in %s; "+
					"create it again at the commit it had, or restore it from the reflog", name, b.SpecBranch, path)}
			}
		}
	} else {
		branch, err := repo.Branch(r.ctx)
		if err != nil {
			return err
		}
		if branch == "" || !story.ValidBaseBranch(branch) {
			return &apperr.ConfigError{Msg: fmt.Sprintf("service %s (%s) is not on a branch: check out the story base branch in it first", name, path)}
		}
		head, err := repo.HeadRef(r.ctx)
		if err != nil {
			return err
		}
		if r.rec.Bases == nil {
			r.rec.Bases = map[string]persistence.StoryBase{}
		}
		r.rec.Bases[name] = persistence.StoryBase{Branch: branch, SHA: head}
	}

	branches, err := repo.Branches(r.ctx, "story/"+r.loc.slug)
	if err != nil {
		return err
	}
	known := r.knownBranches()
	// The spec branch is known where the record names it.
	if r.rec.Bases[name].SpecBranch != "" {
		known[r.rec.Bases[name].SpecBranch] = true
	}
	for _, b := range branches {
		if !known[b] {
			return &apperr.ConfigError{Msg: fmt.Sprintf("service %s: the branch %s exists in %s, but story.json does not know it; a story never reuses a branch. "+
				"Delete it (git branch -D %s) or rename it", name, b, path, b)}
		}
	}

	r.reporter.StoryChecking(name, path)
	validate := []string{"validate"}
	if r.noPush {
		validate = []string{"--story-no-push", "validate"}
	}
	if code := r.child(path, validate...); code != 0 {
		return &apperr.ConfigError{Msg: fmt.Sprintf("orchestrator validate failed in service %s (%s, exit code %d): no task was started", name, path, code)}
	}
	if err := r.checkDeliverable(name, path, repo); err != nil {
		return err
	}

	// What makes git run code in this repository (config, hooks), kept until the first merge-tree:
	// a configured merge driver would run there.
	fingerprint, err := repo.GitFingerprint(r.ctx)
	if err != nil {
		return err
	}
	if r.fingerprints == nil {
		r.fingerprints = map[string]string{}
	}
	r.fingerprints[name] = fingerprint
	return nil
}

// checkDeliverable is the part of §8 (specs/delivery/SPEC.md) that `orchestrator validate` leaves
// to the isolation the service's config names, for a story task always runs in a worktree and
// delivers: the service has the remote it pushes to, and its secret scan is on. A service without
// them stops the story before anything is dispatched.
func (r *storyRunner) checkDeliverable(name, path string, repo *repository.Repository) error {
	svc, err := config.Load(filepath.Join(path, defaultConfigPath))
	if err != nil {
		return &apperr.ConfigError{Msg: fmt.Sprintf("service %s (%s): cannot read its config: %v", name, path, err)}
	}
	remote := svc.Delivery.RemoteName()
	if _, err := repo.RemoteURL(r.ctx, remote); err != nil && !r.noPush {
		return &apperr.ConfigError{Msg: fmt.Sprintf("service %s (%s) has no git remote %q (delivery.remote), and every task of a story is pushed and "+
			"opened as a merge request there: add the remote; no task was started", name, path, remote), Err: err}
	}
	if !svc.Security.SecretScan.Enabled() {
		return &apperr.ConfigError{Msg: fmt.Sprintf("service %s (%s): security.secret_scan.mode is off, and every task of a story pushes its branch, "+
			"so nothing would look for a secret first: turn the scan on; no task was started", name, path)}
	}
	if r.remotes == nil {
		r.remotes = map[string]string{}
	}
	r.remotes[name] = remote
	return nil
}

// knownBranches are the branches the record accounts for: the name each task's child recorded
// (a repository's rules may have named it), and the story's own fallback of every attempt of every
// task it has a state for - the ones --retry left behind included, and the one a child that has not
// been read yet may have created.
func (r *storyRunner) knownBranches() map[string]bool {
	known := map[string]bool{}
	for id, rt := range r.rec.Tasks {
		if rt.Branch != "" {
			known[rt.Branch] = true
		}
		for attempt := 1; attempt <= rt.Attempt; attempt++ {
			known[persistence.StoryTaskBranch(r.loc.slug, id, attempt)] = true
		}
	}
	return known
}

// checkBudget refuses when the cost recorded so far has reached story.max_cost_usd (§10.1 point
// 4, and before every dispatch). Nothing is dispatched on a total that cannot be told.
func (r *storyRunner) checkBudget() error {
	return r.checkBudgetAt(r.rec.TotalCostUSD())
}

// checkBudgetAt is checkBudget for a total that is not only the recorded one: the running
// children's cost so far is in it.
func (r *storyRunner) checkBudgetAt(total float64) error {
	limit := r.cfg.Story.MaxCostUSD
	if limit == nil {
		return nil
	}
	if total >= *limit {
		return &apperr.LimitExceededError{Reason: fmt.Sprintf("Story status: stopped\nReason: the story has cost $%.2f, story.max_cost_usd is $%.2f\n\n"+
			"Raise story.max_cost_usd to continue it.", total, *limit)}
	}
	return nil
}

// jiraKey is the key a task's input carries: the one in its front matter, else the one the record
// has; "" for none.
func jiraKey(t story.Task, rt persistence.StoryTask) string {
	if story.ValidJiraKey(t.Jira) {
		return t.Jira
	}
	return rt.Jira
}

// approve is the first start: the plan is printed and, at a terminal, confirmed once; the answer
// and the command are the approval (§10.1). Later starts only save what the checks recorded.
func (r *storyRunner) approve() error {
	if r.rec.ApprovedAt == nil {
		plan := make([]logging.StoryPlanTask, 0, len(r.order))
		repos := map[string]bool{}
		for _, id := range r.order {
			t := r.byID[id]
			repos[t.Repo] = true
			base := fmt.Sprintf("%s@%s", r.rec.Bases[t.Repo].Branch, shortSHA(r.rec.Bases[t.Repo].SHA))
			if label := r.startLabel(id); label != "" {
				base = label
			}
			plan = append(plan, logging.StoryPlanTask{
				// The fallback only: the name is fixed when the child creates its worktree, by its
				// repository's rules (specs/delivery/SPEC.md §9.1, A23).
				ID: id, Repo: t.Repo, Base: base, Branch: persistence.StoryTaskBranch(r.loc.slug, id, 1) + " or by " + t.Repo + "'s rules",
				Jira: jiraKey(t, persistence.StoryTask{}),
			})
		}
		r.reporter.StoryRunPlan(plan, len(repos))
		// --mode auto and a stdin that is not a terminal go on.
		if r.opts.mode != domain.ModeAuto && isTerminal(r.stdin) {
			r.reporter.StoryConfirm(len(plan), len(repos))
			if !confirmed(r.stdin) {
				r.reporter.StoryCancelled()
				return fmt.Errorf("story run cancelled: %w", context.Canceled)
			}
		}
		now := time.Now().UTC()
		r.rec.ApprovedAt = &now
	}
	r.rec.Status = story.StatusRunning
	return r.persist()
}

// parentBranch is the branch of a parent task: the one its record has - the name its child's run
// recorded, which a repository's rules may have chosen - else, for a parent that has not run, the
// fallback its child will use unless they do.
func (r *storyRunner) parentBranch(id string) string {
	rt := r.rec.Tasks[id]
	if rt.Branch != "" {
		return rt.Branch
	}
	return persistence.StoryTaskBranch(r.loc.slug, id, max(rt.Attempt, 1))
}

// startLabel names what a task with parents starts from, for the plan and As built: its only
// parent's branch, or the spec branch with the parents merged on it, "story/<slug>/spec
// (PS02 + PS03)". "" for a task without parents: it starts from the story base.
func (r *storyRunner) startLabel(id string) string {
	parents, _ := story.Parents(r.spec.tasks, id)
	switch len(parents) {
	case 0:
		return ""
	case 1:
		return r.parentBranch(parents[0])
	}
	return fmt.Sprintf("%s (%s)", persistence.StorySpecBranch(r.loc.slug), strings.Join(parents, " + "))
}

// targetBranch is the branch a task's merge request targets: its only parent's branch, else the
// spec branch.
func (r *storyRunner) targetBranch(id string) string {
	if parents, _ := story.Parents(r.spec.tasks, id); len(parents) == 1 {
		return r.parentBranch(parents[0])
	}
	return persistence.StorySpecBranch(r.loc.slug)
}

// readAnswer reads one line from in a byte at a time, so nothing past it is consumed: the
// children share the terminal's stdin.
func readAnswer(in io.Reader) (string, error) {
	var b strings.Builder
	var one [1]byte
	for b.Len() < 256 {
		n, err := in.Read(one[:])
		if n == 1 {
			if one[0] == '\n' {
				break
			}
			b.WriteByte(one[0])
		}
		if err != nil {
			if b.Len() == 0 {
				return "", err
			}
			break
		}
	}
	return strings.TrimSpace(b.String()), nil
}

// confirmed reads the answer to "[Y/n]": an empty line, y or yes is a yes; anything else, and a
// stdin that ends, is a no.
func confirmed(in io.Reader) bool {
	answer, err := readAnswer(in)
	if err != nil {
		return false
	}
	switch strings.ToLower(answer) {
	case "", "y", "yes":
		return true
	}
	return false
}

// persist saves story.json and rewrites README.md from it.
func (r *storyRunner) persist() error {
	if err := persistence.SaveStoryRecord(r.loc.storyDir, r.rec); err != nil {
		return err
	}
	return r.writeREADME()
}

// writeREADME rewrites the spec directory's README.md when it differs (§10.3).
func (r *storyRunner) writeREADME() error {
	text := story.RenderREADME(r.spec.title, r.rec.Status, r.spec.tasks, storyStates(r.rec.Tasks))
	path := filepath.Join(r.loc.specDir, "README.md")
	if current, err := os.ReadFile(path); err == nil && string(current) == text {
		return nil
	}
	if err := persistence.ReplaceFile(path, []byte(text)); err != nil {
		return fmt.Errorf("rewrite %s: %w", path, err)
	}
	return nil
}

// halt records the story's status when it stops short; a failure to save is reported, not
// returned, since the story is already ending with a better error.
func (r *storyRunner) halt(status story.Status) {
	r.rec.Status = status
	if err := r.persist(); err != nil {
		fmt.Fprintf(r.stderr, "Warning: %v\n", err)
	}
}

// childArgs are the arguments of a child: the auth overrides the operator gave, then args.
func (r *storyRunner) childArgs(args ...string) []string {
	if r.opts.claudeAuth != "" {
		args = append([]string{"--claude-auth", r.opts.claudeAuth}, args...)
	}
	if r.opts.codexAuth != "" {
		args = append([]string{"--codex-auth", r.opts.codexAuth}, args...)
	}
	return args
}

// child runs the orchestrator itself in dir, with the terminal's stdio and auth overrides when
// the operator gave it, and returns its exit code.
func (r *storyRunner) child(dir string, args ...string) int {
	args = r.childArgs(args...)
	code, err := runChild(r.ctx, r.exe, dir, args, r.stdin, r.stdout, r.stderr)
	if err != nil {
		fmt.Fprintf(r.stderr, "Error: cannot run %s in %s: %v\n", args[len(args)-1], dir, err)
	}
	return code
}

// reconcile settles every task the record still has as running: the process that ran it ended
// before its result was recorded (a crash, a kill), so its run is looked up as after a child.
func (r *storyRunner) reconcile() error {
	for _, id := range r.order {
		if r.rec.Tasks[id].Status != story.TaskRunning {
			continue
		}
		if _, err := r.settle(id, -1); err != nil {
			return err
		}
	}
	return nil
}

// applyRetry abandons the run of the task --retry names and prepares its next attempt on
// <branch>.<n>: the task is pending again, re-read at its dispatch, and the tasks stacked on it
// follow it there (§10.2).
func (r *storyRunner) applyRetry() error {
	id := r.opts.retry
	if id == "" {
		return nil
	}
	rt := r.rec.Tasks[id]
	if !retryable(rt.Status, false) {
		return &apperr.ConfigError{Msg: fmt.Sprintf("--retry %s: the task is %s now; only a failed, stopped or blocked task is dispatched again", id, orPending(rt.Status))}
	}
	r.reporter.StoryRetry(id, rt.RunID, rt.Attempt+1, persistence.StoryTaskBranch(r.loc.slug, id, rt.Attempt+1))
	rt.AbandonedCostUSD += rt.CostUSD
	rt.CostUSD = 0
	rt.Attempt++
	rt.Status = story.TaskPending
	// The branch is the new attempt's, and the child's run names it (§9.1): absent until it is read.
	rt.RunID, rt.Commit, rt.FileSHA256, rt.BaseRef, rt.Branch, rt.MR = "", "", "", "", "", nil
	r.rec.Tasks[id] = rt
	return r.persist()
}

// withoutMR are the tasks id depends on that are done and have no merge request: their branch may
// not be on the remote, so a merge request stacked on it cannot be opened (specs/delivery/SPEC.md
// §9). A task counts when its run completed with a commit and its push reported no merge request;
// one the operator marked done by committing in the kept worktree has not been pushed by anyone,
// and is the operator's to open. A task of a story that does not push (story.push: false) waits for
// none: it opens no merge request, so it needs no parent's branch on the remote and stacks on the
// parent's local commit (specs/delivery-push §4).
func (r *storyRunner) withoutMR(id string) []string {
	if r.noPush {
		return nil
	}
	var held []string
	for _, dep := range r.byID[id].DependsOn {
		rt := r.rec.Tasks[dep]
		if rt.Status != story.TaskDone || rt.MR != nil {
			continue
		}
		if run, err := r.loadRun(rt); err == nil && run.Commit != "" && (run.MR == nil || run.MR.State != domain.MRCreated) {
			held = append(held, dep)
		}
	}
	return held
}

// checkLiveRuns stops the story run, before anything else, when a task the record has as running
// has its run directory locked by a live process: a child of an earlier story run that is still
// working. The other running tasks are settled by reconcile.
func (r *storyRunner) checkLiveRuns() error {
	for _, id := range r.order {
		rt := r.rec.Tasks[id]
		if rt.Status != story.TaskRunning || r.rec.Services[rt.Repo] == "" {
			continue
		}
		found, _, _ := persistence.LoadRunDirs(filepath.Join(r.rec.Services[rt.Repo], runsBaseDir))
		run := pickStoryRun(found, r.loc.slug, id, rt.Attempt, rt.RunID)
		if run == nil {
			continue
		}
		if dir := foundRunDir(found, run); dir != "" && persistence.DirLocked(dir) {
			return &apperr.ConfigError{Msg: fmt.Sprintf("%s: run %s is still running (its run directory is locked by another process); "+
				"wait for it to end, then run the story again", id, run.ID)}
		}
	}
	return nil
}

// foundRunDir is the directory of a run pickStoryRun took from found, "" if it is not there.
func foundRunDir(found []persistence.FoundRun, run *domain.Run) string {
	for i := range found {
		if &found[i].Run == run {
			return found[i].Dir
		}
	}
	return ""
}

// loadRun reads the task's run, by its recorded ID, from its repository's runs directory.
func (r *storyRunner) loadRun(rt persistence.StoryTask) (*domain.Run, error) {
	if rt.RunID == "" {
		return nil, errors.New("the task has no run")
	}
	return persistence.NewStore(filepath.Join(r.rec.Services[rt.Repo], runsBaseDir)).LoadRun(rt.RunID)
}

// pickStoryRun is the run of attempt n of task id of story slug among the runs found in a runs
// directory: the one runID names when it is among them, else the newest. A run of another task,
// another story or another attempt is never taken - nothing is found rather than a stale run.
func pickStoryRun(found []persistence.FoundRun, slug, id string, attempt int, runID string) *domain.Run {
	var best *domain.Run
	for i := range found {
		run := &found[i].Run
		src := run.Task.Source
		if src == nil || src.Kind != domain.TaskSourceStory || src.Story != slug || src.Task != id || src.Attempt != attempt {
			continue
		}
		if runID != "" && run.ID == runID {
			return run
		}
		if best == nil || run.CreatedAt.After(best.CreatedAt) {
			best = run
		}
	}
	return best
}

// reportUnreadable says, one line per runs directory, how many runs settle ignored there because
// this version cannot read them, and how to remove them.
func (r *storyRunner) reportUnreadable() {
	for _, runs := range slices.Sorted(maps.Keys(r.unreadable)) {
		fmt.Fprintf(r.stderr, "Warning: %d run(s) in %s cannot be read by this version and are ignored; "+
			"`orchestrator runs clean --unreadable` in %s removes them\n", len(r.unreadable[runs]), runs, filepath.Dir(filepath.Dir(runs)))
	}
}

// readBranch copies into the task the branch its run's worktree was on, which the child's
// repository may have named by its rules (specs/delivery/SPEC.md §9.1): the one place the name
// becomes known to the story. A run that has no worktree yet leaves the task as it is.
func readBranch(rt *persistence.StoryTask, run *domain.Run) {
	if w := run.Worktree; w != nil && w.Branch != "" {
		rt.Branch = w.Branch
	}
}
