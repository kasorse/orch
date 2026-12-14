package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/gitlab"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/slack"
)

// orchestrator jira listen (specs/jira-listener/SPEC.md): a supervisor that polls Jira for tickets
// labelled ai-run, takes them and runs each by calling the run (runTask, resumeRun) in its own
// goroutine, with its service's directory (specs/embed/SPEC.md §2): up to listener.max_parallel runs
// at once, at most one per service (specs/listener-story/SPEC.md §3). It owns Jira, the services
// directory and its state; the run knows nothing of any of them.

const (
	listenUsage = "usage: orchestrator jira listen [--config orchestrator.yaml] [--once]"

	// maxListenIssues bounds the issues one poll looks at; the rest wait for the next one.
	maxListenIssues = 200
	// listenerStateDir is the listener's own directory in the working directory: state.json, the lock
	// and the task files.
	listenerStateDir = ".orchestrator/listener"
)

// lockedWriter makes the listener's output safe for the goroutines of its runs: one Write at a time.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// listenOptions are the command line of jira listen.
type listenOptions struct {
	configPath string
	// once runs one poll and the ticket it dispatches, then returns (tests, cron).
	once bool
	// claudeAuth and codexAuth are --claude-auth and --codex-auth, checked here and passed to
	// every run; empty if not given.
	claudeAuth string
	codexAuth  string
	verbose    bool
	// onStatus, when set, gets every status the listener publishes (WithListenStatus).
	onStatus func(ListenStatus)
}

// jiraListenArgs checks the command line of `jira listen`: only --once, and none of the flags that
// say what a run is or how it runs (the listener's runs are always --mode auto, in a worktree).
func jiraListenArgs(cli cliArgs, rest []string) (once bool, err error) {
	if len(rest) < 2 || rest[1] != "listen" {
		return false, &apperr.ConfigError{Msg: listenUsage}
	}
	for _, a := range rest[2:] {
		if a != "--once" {
			return false, &apperr.ConfigError{Msg: fmt.Sprintf("jira listen takes no task text and no argument but --once, got %q\n%s", a, listenUsage)}
		}
		once = true
	}
	switch {
	case cli.mode != "":
		return false, &apperr.ConfigError{Msg: "jira listen cannot be combined with --mode: its runs are always --mode auto"}
	case len(cli.stages) > 0:
		return false, &apperr.ConfigError{Msg: "jira listen cannot be combined with --stage"}
	case cli.jiraRef != "":
		return false, &apperr.ConfigError{Msg: "jira listen cannot be combined with --jira"}
	case cli.isolation != "":
		return false, &apperr.ConfigError{Msg: "jira listen cannot be combined with --" + cli.isolation + ": its runs are always worktree runs"}
	case cli.storyTaskFile != "":
		return false, &apperr.ConfigError{Msg: "jira listen cannot be combined with a task file"}
	case cli.allowRedTests:
		return false, &apperr.ConfigError{Msg: "jira listen cannot be combined with --allow-red-tests"}
	}
	return once, nil
}

// listen is `orchestrator jira listen`. It returns nil after SIGTERM or SIGINT (ctx cancelled) with
// nothing left half-written, an error that maps to exit 2 for a configuration, a credential or a
// FailureAuth stop (SPEC §10), and any other error for exit 1.
//
// dir is the listener's working directory: its state, its lock, its task files and (when the
// configuration gives a relative path) its services directory. The CLI passes the process's;
// specs/embed/SPEC.md §4 lets a host name another. Nothing below reads the working directory.
func listen(ctx context.Context, dir string, opts listenOptions, stderr io.Writer) error {
	reporter := newReporter(stderr, opts.verbose)
	defer reporter.Finish()
	osExec := execution.NewOSProcessExecutor()
	registry := newRegistry(osExec)

	cfg, _, _, _, _, err := loadAndValidateConfig(opts.configPath, opts.claudeAuth, opts.codexAuth, registry, osExec, reporter,
		func(config.Config) config.DependencyOptions { return config.DependencyOptions{Listener: true} })
	if err != nil {
		return err
	}
	if cfg.Listener == nil || cfg.GitLab == nil || cfg.Jira == nil {
		return &apperr.ConfigError{Msg: fmt.Sprintf("jira listen needs the listener, gitlab and jira sections in %s", opts.configPath)}
	}
	wd, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("cannot resolve the working directory %s: %w", dir, err)
	}
	// Absolute: the credential helper git starts is given it, and git runs in other directories.
	configPath, err := filepath.Abs(opts.configPath)
	if err != nil {
		return &apperr.ConfigError{Msg: "cannot resolve the configuration path", Err: err}
	}
	exe, err := selfExecutable()
	if err != nil {
		return err
	}
	// The task file names the variables the run must keep from every process it starts; the
	// task is refused (parseListenerTask) when a name is not an upper-case variable name.
	scrub := listenerScrubEnv(cfg)
	for _, name := range scrub {
		if !scrubEnvNameRE.MatchString(name) {
			return &apperr.ConfigError{Msg: fmt.Sprintf("the variable name %q (a Jira, GitLab or Slack credential) is not an upper-case name the listener can hand to its runs", name)}
		}
	}

	stateDir := filepath.Join(wd, filepath.FromSlash(listenerStateDir))
	unlock, held, err := persistence.LockFile(filepath.Join(stateDir, "lock"))
	if err != nil {
		return err
	}
	if held {
		return &apperr.ConfigError{Msg: fmt.Sprintf("another orchestrator jira listen is running in %s (%s is locked)", wd, filepath.Join(stateDir, "lock"))}
	}
	defer unlock()

	servicesDir := cfg.Listener.ServicesDir
	if !filepath.IsAbs(servicesDir) {
		servicesDir = filepath.Join(wd, servicesDir)
	}
	servicesDir = filepath.Clean(servicesDir)

	// The runs' context is the listener's, and is also cancelled when the listener stops for a reason
	// of its own (a credential, a state it cannot save): every run is then cut off and resumed on restart.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &listenRunner{
		ctx: runCtx, cancel: cancel, bg: context.WithoutCancel(ctx), cfg: cfg, lc: cfg.Listener,
		configPath: configPath, wd: wd, exe: exe, once: opts.once, claudeAuth: opts.claudeAuth, codexAuth: opts.codexAuth,
		stderr: &lockedWriter{w: stderr}, osExec: osExec,
		servicesDir: servicesDir, stateFile: filepath.Join(stateDir, "state.json"), tasksDir: filepath.Join(stateDir, "tasks"),
		logsDir: filepath.Join(stateDir, "logs"), scrub: scrub, now: time.Now, sleep: sleepContext,
		runs: map[string]string{}, wake: make(chan struct{}, 1),
		plansDir: filepath.Join(stateDir, listenerPlansDir), registry: registry,
		heartbeat: filepath.Join(stateDir, heartbeatFile), onStatus: opts.onStatus,
	}
	// The Jira client takes the credentials from the environment at its construction; the
	// environment is shaped after it (specs/embed/SPEC.md §2.4), and the git processes of the
	// checkout get the shaped one.
	r.jira = newListenerJiraClient(cfg)
	if cfg.Listener.Slack != nil {
		// Like Jira's, the Slack client takes its tokens at its construction, before the environment
		// loses them (specs/slack-listener/SPEC.md §9).
		r.slack = newListenerSlack(cfg, r.logf)
	}
	if cfg.Listener.Story != nil {
		r.catalog = newListenerGitLab(cfg, r.logf)
	}
	var pipelines *gitlab.Client
	if cfg.Listener.Pipeline != nil || cfg.Listener.Review != nil {
		pipelines = newListenerGitLab(cfg, r.logf)
		r.pipelines, r.reviseClient, r.gitlabBase = pipelines, pipelines, cfg.GitLab.BaseURL
	}
	if err := r.environment(); err != nil {
		return err
	}
	if pipelines != nil {
		// The token that reads the pipelines must not be able to write (MVP.md §54.3).
		if err := pipelines.CheckReadOnly(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
	if cfg.Listener.Review != nil {
		notes, user, err := reviewWriter(ctx, cfg)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		r.notes, r.botUser = notes, user
	}
	r.checkout = &serviceCheckout{
		servicesDir: servicesDir, baseURL: cfg.GitLab.BaseURL, allowedGroups: cfg.GitLab.AllowedGroups,
		cloneTimeout: cfg.Listener.CloneTimeout, executor: osExec, env: os.Environ(),
	}

	bot, err := r.jira.Myself(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	r.bot = bot
	// The children a plan creates are reported by this account: before the first poll, it must be one
	// the poll accepts (specs/listener-story/SPEC.md §2, A15).
	if err := checkStoryReporter(cfg.Listener, bot); err != nil {
		return err
	}
	if r.slack != nil {
		// auth.test before the first poll: the bot's own user, whose messages are ignored (SPEC §2.1).
		id, err := r.slack.Me(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		r.slackBot = id.UserID
	}

	if err := r.loadState(); err != nil {
		return err
	}
	if err := r.checkout.removeStaleClones(); err != nil {
		return err
	}
	r.logf("listening on %s for %s tickets labelled %s", cfg.Jira.BaseURL, strings.Join(cfg.Listener.Query.Projects, ", "), cfg.Listener.Query.Label)
	r.startSlack()
	return r.run()
}

// listenerScrubEnv is the credential variables the listener names in every task file: the Jira
// ones, the GitLab token, when there is one, the read-only API token of the Epic's catalog and,
// with listener.slack, the two Slack tokens (specs/slack-listener/SPEC.md §1).
func listenerScrubEnv(cfg config.Config) []string {
	var names []string
	for _, n := range append([]string{cfg.Jira.TokenEnv, cfg.Jira.EmailEnv, cfg.GitLab.TokenEnv, cfg.GitLab.APITokenEnv}, cfg.Listener.SlackEnvNames()...) {
		if n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

// newListenerJiraClient builds the listener's Jira client. With newJiraWriteClient, taskFromJira and
// storyRunner.newJiraClient it is a place the credential values are read from the environment.
func newListenerJiraClient(cfg config.Config) *jira.Client {
	j := cfg.Jira
	creds := jira.NewCredentials(j.Auth, os.Getenv(j.EmailEnv), os.Getenv(j.TokenEnv))
	fields := make([]jira.Field, len(j.Fields))
	for i, f := range j.Fields {
		fields[i] = jira.Field{ID: f.ID, Label: f.Label}
	}
	sprintField := ""
	if j.Create != nil {
		sprintField = j.Create.SprintField
	}
	return jira.NewHTTPClient(jira.Options{
		BaseURL: j.BaseURL, Auth: j.Auth, EmailEnv: j.EmailEnv, TokenEnv: j.TokenEnv,
		Timeout: j.Timeout, MaxRetries: j.MaxRetries, Fields: fields, SprintField: sprintField,
		UserAgent: "orchestrator/" + Version,
	}, creds)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// listenRunner is one running listener.
type listenRunner struct {
	ctx context.Context
	// cancel cancels ctx: the listener stopping for a reason of its own cuts every run off.
	cancel context.CancelFunc
	// bg is ctx without its cancellation: what is written after a run ended must also happen when
	// the listener was told to stop.
	bg          context.Context
	cfg         config.Config
	lc          *config.ListenerConfig
	configPath  string
	wd          string
	exe         string
	once        bool
	claudeAuth  string
	codexAuth   string
	stderr      io.Writer
	osExec      execution.ProcessExecutor
	servicesDir string
	stateFile   string
	tasksDir    string
	// logsDir holds <KEY>.<attempt>.log (an acceptance fix's <KEY>.<attempt>.acceptance-fix.<n>.log),
	// the output of a run when more than one run goes at once.
	logsDir string
	scrub   []string

	jira     *jira.Client
	bot      string
	checkout *serviceCheckout
	// runTaskFn, when set, stands in for runTask in the ticket's own run and its acceptance write
	// run (runListenerTask): the tests' seam. nil in production.
	runTaskFn func(ctx context.Context, dir, configPath string, task *listenerTask, out io.Writer) error
	// checkFn, when set, stands in for the acceptance check after a green pipeline (acceptanceCheck):
	// the tests' seam. nil in production.
	checkFn func(key string, a listener.Acceptance, envBranch string, acc config.AcceptanceConfig) checkRun
	// reviseFn, when set, stands in for runTask in an acceptance fix run and in the write step that
	// updates the tests' merge request (runRevise): the tests' seam. nil in production.
	reviseFn func(ctx context.Context, dir, configPath string, req *reviseRequest, out io.Writer) error
	// resumeFn, when set, stands in for resumeRun in a run the listener resumes after a restart
	// (resumeListenerRun): the tests' seam. nil in production.
	resumeFn func(ctx context.Context, dir, configPath, id string, out io.Writer) error

	// What an Epic's plan needs (specs/listener-story/SPEC.md §5–§7): the providers its calls run
	// on, the GitLab catalog (nil without listener.story) and the directory its artifacts go to.
	registry *provider.Registry
	catalog  planGitLab
	plansDir string
	// pipelines reads the merge requests' pipelines (nil without listener.pipeline); gitlabBase is
	// gitlab.base_url, which the links to them are built from.
	pipelines  pipelineGitLab
	gitlabBase string
	// reviseClient is the same client as a fix run's resolution takes it (nil in unit tests).
	reviseClient reviseGitLab
	// The review loop (listen_review.go; nil and 0 without listener.review): notes writes the
	// answers, botUser is the GitLab user it writes as. roles and ignored are what the loop's
	// goroutine remembers of the authors and of the notes it refused.
	notes   reviewNotes
	botUser int
	roles   map[string]int
	ignored map[int]bool

	// mu guards state, runs, planning, stopErr and fatal: the runs' goroutines and the loop change them.
	mu    sync.Mutex
	state listener.State
	// runs are the runs in progress (a slot each, specs/listener-story/SPEC.md §3): ticket key to
	// the service it runs in, "" until the service is known.
	runs map[string]string
	// tests are the tests' services whose slot a ticket holds beside its own during its acceptance
	// write step (specs/acceptance/SPEC.md §2.1, A6): ticket key to the tests' service.
	tests map[string]string
	// checkTails are, by ticket key, the output of the red check whose acceptance fix is due, kept for
	// the loop that starts it (dueAcceptanceFix, startAcceptanceFix): in memory only, never in the
	// state (SPEC §7).
	checkTails map[string]checkTail
	// planning is the Epic whose plan is in progress, "" when none: the plan holds every slot (A12),
	// so while it is set no slot is free and nothing starts.
	planning string
	// stopErr, once set, is why the listener stops with exit 2 (SPEC §10).
	stopErr error
	// fatal is the first error of a run's goroutine that ends the listener with exit 1.
	fatal error
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
	// wg counts the runs' goroutines; wake tells the loop that one ended.
	wg   sync.WaitGroup
	wake chan struct{}
	// jiraAuth is set when Jira refused the credentials: nothing more is written to it.
	jiraAuth atomic.Bool
	// waitingOn is, by ticket key, the blocker it was last logged waiting for (SPEC §4 of
	// specs/listener-story): in memory, not in the state. Only the loop's goroutine reads it.
	waitingOn map[string]string
	// busyOn is the same for a ticket that waits for its service's run (SPEC §3).
	busyOn map[string]string
	// nextRetain is when the retention pass is due again; limitLogged says the search's limit was
	// already reported. Only the loop's goroutine reads them.
	nextRetain  time.Time
	limitLogged bool

	// Slack (listen_slack.go; nil and empty without listener.slack): the client, the bot's own user
	// (auth.test), whether Slack refused a token (nothing more is written to it), the end of the
	// Socket Mode goroutine, and by task key the in-memory wait of a task the infrastructure sent back
	// to the queue (guarded by mu).
	slack      *slack.Client
	slackBot   string
	slackAuth  atomic.Bool
	slackDone  chan struct{}
	slackRetry map[string]slackWait

	// The status (listen_status.go): heartbeat is heartbeat.json's path, "" for none; statusMu makes
	// publish one call at a time; the rest is guarded by mu.
	heartbeat       string
	onStatus        func(ListenStatus)
	statusMu        sync.Mutex
	heartbeatFailed bool
	lastPoll        time.Time
	lastPollOK      time.Time
	pollErr         string
	outcomes        map[string]int
	stopped         bool
}

func (r *listenRunner) logf(format string, args ...any) {
	fmt.Fprintf(r.stderr, "listen: "+format+"\n", args...)
}

// maxRuns is the number of slots.
func (r *listenRunner) maxRuns() int { return max(1, r.lc.MaxParallel) }

// entryOf is the entry of key, empty when there is none.
func (r *listenRunner) entryOf(key string) listener.Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Tickets[key]
}

// entry is the entry of key and whether there is one.
func (r *listenRunner) entry(key string) (listener.Entry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Entry(key)
}

// unfinished are the keys whose cycle is not finished.
func (r *listenRunner) unfinished() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Unfinished()
}

// begin starts a new cycle of key in the state (not saved: update does it).
func (r *listenRunner) begin(key string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.Begin(key)
}

// setEntry replaces the entry of key and saves.
func (r *listenRunner) setEntry(key string, e listener.Entry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.state.Set(key, e); err != nil {
		return err
	}
	return r.saveLocked()
}

// setStop makes err the reason the listener stops (the first one wins) and cuts every run off.
func (r *listenRunner) setStop(err error) {
	r.mu.Lock()
	if r.stopErr == nil {
		r.stopErr = err
	}
	r.mu.Unlock()
	if r.cancel != nil {
		r.cancel()
	}
}

func (r *listenRunner) stopError() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopErr
}

// fail records the first error of a run's goroutine that ends the listener, and cuts every run off.
func (r *listenRunner) fail(err error) {
	r.mu.Lock()
	if r.fatal == nil {
		r.fatal = err
	}
	r.mu.Unlock()
	if r.cancel != nil {
		r.cancel()
	}
}

func (r *listenRunner) fatalErr() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fatal
}

// halted reports whether nothing more may be started: the listener was told to stop, or a stop of
// SPEC §10 happened.
func (r *listenRunner) halted() bool { return r.stopping() || r.stopError() != nil }

// slotFree reports whether fewer than max_parallel runs are in progress.
func (r *listenRunner) slotFree() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.planning == "" && len(r.runs) < r.maxRuns()
}

// noRuns reports whether nothing is in progress: no run and no plan. An Epic's plan starts only then.
func (r *listenRunner) noRuns() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.runs) == 0 && r.planning == ""
}

// holder is the ticket whose run is in progress in service, if any.
func (r *listenRunner) holder(service string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.holderLocked(service)
}

func (r *listenRunner) holderLocked(service string) (string, bool) {
	for key, s := range r.runs {
		if s != "" && strings.EqualFold(s, service) {
			return key, true
		}
	}
	for key, s := range r.tests {
		if strings.EqualFold(s, service) {
			return key, true
		}
	}
	return "", false
}

// holdTests takes the slot of the tests' service for the ticket key, beside the one of its own
// service: false when another run is in progress there.
func (r *listenRunner) holdTests(key, service string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if holder, busy := r.holderLocked(service); busy && holder != key {
		return false
	}
	if r.tests == nil {
		r.tests = map[string]string{}
	}
	r.tests[key] = service
	return true
}

// releaseTests gives the tests' slot of key back.
func (r *listenRunner) releaseTests(key string) {
	r.mu.Lock()
	delete(r.tests, key)
	r.mu.Unlock()
}

// canStart reports whether a run in service may start now: a slot is free and no run of the
// service is in progress. An empty service (not known yet) needs only a slot.
func (r *listenRunner) canStart(service string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.planning != "" || len(r.runs) >= r.maxRuns() {
		return false
	}
	if service == "" {
		return true
	}
	_, busy := r.holderLocked(service)
	return !busy
}

// inSlot reports whether key holds a slot: a run, a check or a plan of it is in progress, or its
// goroutine has not given the slot back yet. The loop starts nothing else for key until then.
func (r *listenRunner) inSlot(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, held := r.runs[key]
	return held
}

// bind records the service the run of key turned out to be in. It is false when another run is in
// progress there.
func (r *listenRunner) bind(key, service string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if holder, busy := r.holderLocked(service); busy && holder != key {
		return false
	}
	r.runs[key] = service
	return true
}

// startRun takes a slot for the ticket key (in service, "" if unknown) and calls body in a goroutine
// of its own; the slot is held until body returns, that is until the outcome is written. An error of
// body ends the listener; a panic in it is the ticket's alone (cycle).
func (r *listenRunner) startRun(key, service string, body func() error) {
	r.start(key, service, false, body)
}

// startPlan is startRun for an Epic's plan, which takes every slot: it is called only when noRuns,
// and until body returns no slot is free (SPEC §3).
func (r *listenRunner) startPlan(key string, body func() error) {
	r.start(key, "", true, body)
}

func (r *listenRunner) start(key, service string, exclusive bool, body func() error) {
	r.mu.Lock()
	r.runs[key] = service
	if exclusive {
		r.planning = key
	}
	r.mu.Unlock()
	r.publish()
	r.wg.Add(1)
	go func() {
		defer func() {
			r.mu.Lock()
			delete(r.runs, key)
			delete(r.tests, key)
			if r.planning == key {
				r.planning = ""
			}
			r.endedLocked(key)
			r.mu.Unlock()
			r.publish()
			select {
			case r.wake <- struct{}{}:
			default:
			}
			r.wg.Done()
		}()
		if err := r.cycle(key, body); err != nil {
			r.fail(err)
		}
	}()
}

// cycle calls body, the part of the ticket's cycle that goes on in its slot. A panic in it outside
// the run's own call (which execute contains) stays in this goroutine too (specs/listener-story/SPEC.md
// §3), and the other runs go on: a cycle whose outcome is not decided yet is ended as failed, with the
// panic as its reason; one whose outcome was decided keeps it, and what is left to write of it is
// written when the listener starts again (SPEC §9).
func (r *listenRunner) cycle(key string, body func() error) error {
	panicked, err := r.guard(key, body)
	if panicked == "" {
		return err
	}
	if skey, ok := slackKeyOf(key); ok {
		return r.slackPanicked(skey, panicked)
	}
	e, ok := r.entry(key)
	switch {
	case !ok || e.Phase == listener.PhaseFinished:
		return nil
	case e.Outcome != "":
		r.logf("%s: what is left to write of its outcome %s is written when the listener starts again", key, e.Outcome)
		return nil
	}
	again, err := r.guard(key, func() error { return r.endBefore(key, listener.ResultFailed, "internal error: "+panicked) })
	if again != "" {
		r.logf("%s: its cycle is ended when the listener starts again", key)
		return nil
	}
	return err
}

// guard calls f and returns the first line of what it panicked with, "" when it did not panic. The
// goroutine's stack goes to stderr, where the listener logs.
func (r *listenRunner) guard(key string, f func() error) (panicked string, err error) {
	defer func() {
		if p := recover(); p != nil {
			panicked = oneLineText(firstLineOf(fmt.Sprint(p)), 300)
			if panicked == "" {
				panicked = "a panic"
			}
			fmt.Fprintf(r.stderr, "listen: %s: the listener panicked in its cycle: %s\n%s\n", key, panicked, debug.Stack())
			err = nil
		}
	}()
	return "", f()
}

// waitForSlot blocks until a run in service may start, false when the listener is told to stop first.
func (r *listenRunner) waitForSlot(service string) bool {
	for !r.canStart(service) {
		// The wait can last a run: the status is published again every poll_interval meanwhile.
		tick := time.NewTimer(max(r.lc.PollInterval, time.Second))
		select {
		case <-r.wake:
		case <-tick.C:
			r.publish()
		case <-r.ctx.Done():
			tick.Stop()
			return false
		}
		tick.Stop()
	}
	return !r.stopping()
}

// runLog is where the output of a run goes: the listener's stderr with one slot, else the file
// logs/<KEY>.<attempt>.log (appended to, so a resumed run goes on in it), whose path it returns. The
// returned function closes the file.
func (r *listenRunner) runLog(key string, attempt int) (io.Writer, string, func()) {
	return r.runLogAs(key, fmt.Sprint(attempt))
}

// runLogAs is runLog with the file logs/<KEY>.<name>.log: an acceptance fix run's is
// <attempt>.acceptance-fix.<n>, apart from the pipeline's fix runs, which are numbered after the
// attempts.
func (r *listenRunner) runLogAs(key, name string) (io.Writer, string, func()) {
	if r.maxRuns() <= 1 {
		return r.stderr, "", func() {}
	}
	path := filepath.Join(r.logsDir, fmt.Sprintf("%s.%s.log", key, name))
	if err := os.MkdirAll(r.logsDir, 0o755); err == nil {
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
			return f, path, func() { _ = f.Close() }
		}
	}
	r.logf("%s: cannot open %s, its output goes here", key, path)
	return r.stderr, "", func() {}
}

// logSuffix is the " (log: path)" a start line ends with when the run has a log file.
func logSuffix(path string) string {
	if path == "" {
		return ""
	}
	return " (log: " + path + ")"
}

// environment shapes the listener's own process environment, once, at start (specs/embed/SPEC.md
// §2.4; SPEC §6.2): what every git process the listener starts and every process a run starts
// inherits is then what the child of the earlier design was given.
//
//   - The credential helper's entries (GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n, GIT_CONFIG_VALUE_n) are
//     set. They name `<exe> git-credential --config <path>` and hold no secret.
//   - The Jira variables, with listener.slack the Slack ones, and the parent-session variables are
//     removed. It runs after the Jira and Slack clients were built: they took the values at their
//     construction.
//   - The names of the Jira and GitLab variables are registered with execution.ScrubCredentials:
//     provider CLIs and the test command never get the GitLab token, while git keeps it, for the
//     helper.
//
// os.Setenv and os.Unsetenv are process-global: the listener's process is the listener's.
func (r *listenRunner) environment() error {
	execution.ScrubCredentials(r.scrub...)

	env := withListenerGit(os.Environ(), r.exe, r.cfg.GitLab.BaseURL, "--config", r.configPath)
	// The helper's entries are the last three, after the GIT_CONFIG entries the environment held.
	for _, kv := range env[len(env)-3:] {
		name, value, _ := strings.Cut(kv, "=")
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("cannot set %s for git's credential helper: %w", name, err)
		}
	}

	// The Slack tokens go too: like the Jira client, the Slack client took them at its construction,
	// and no process of a run, git included, gets a Slack variable (specs/slack-listener/SPEC.md §9).
	unset := append([]string{r.cfg.Jira.EmailEnv, r.cfg.Jira.TokenEnv}, r.cfg.Listener.SlackEnvNames()...)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); execution.IsParentSessionVar(name) {
			unset = append(unset, name)
		}
	}
	for _, name := range unset {
		if name == "" {
			continue
		}
		if err := os.Unsetenv(name); err != nil {
			return fmt.Errorf("cannot remove %s from the environment: %w", name, err)
		}
	}
	return nil
}

// loadState reads state.json; a missing file is an empty state, a corrupt one stops the listener.
func (r *listenRunner) loadState() error {
	data, err := os.ReadFile(r.stateFile)
	if errors.Is(err, os.ErrNotExist) {
		r.state = listener.NewState()
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read the listener state: %w", err)
	}
	st, err := listener.ParseState(data)
	if err != nil {
		return &apperr.ConfigError{Msg: fmt.Sprintf("%s: %v; fix or remove it", r.stateFile, err)}
	}
	r.state = st
	return nil
}

// saveLocked writes state.json atomically; the caller holds mu.
func (r *listenRunner) saveLocked() error {
	data, err := r.state.Marshal()
	if err != nil {
		return fmt.Errorf("cannot save the listener state: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(r.stateFile), 0o755); err != nil {
		return fmt.Errorf("cannot save the listener state: %w", err)
	}
	if err := persistence.ReplaceFile(r.stateFile, data); err != nil {
		return fmt.Errorf("cannot save the listener state: %w", err)
	}
	return nil
}

// update changes the entry of key and saves.
func (r *listenRunner) update(key string, change func(e *listener.Entry)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.state.Tickets[key]
	change(&e)
	if err := r.state.Set(key, e); err != nil {
		return err
	}
	return r.saveLocked()
}

// compose is a comment as the listener posts it: with listener.signature: false without the marker
// line, so it reads as the account's own.
func (r *listenRunner) compose(body []string, runID string) string {
	text := listener.ComposeFor(jira.Escape, body, runID)
	if r.lc.Unsigned {
		text = strings.TrimPrefix(text, listener.Marker+"\n")
	}
	return text
}

// own records the id of a comment posted without the marker: the discussion is read from it.
// A comment that may have been posted has no id and is then read as a person's.
func (r *listenRunner) own(e *listener.Entry, id string) {
	if !r.lc.Unsigned || id == "" {
		return
	}
	e.Comments = append(e.Comments, id)
	if n := len(e.Comments) - listener.MaxOwnComments; n > 0 {
		e.Comments = e.Comments[n:]
	}
}

// isAuth reports whether err is Jira refusing the credentials, and if so makes it the reason the
// listener stops.
func (r *listenRunner) isAuth(err error) bool {
	var jerr *apperr.JiraError
	if errors.As(err, &jerr) && jerr.Kind == apperr.JiraAuth {
		r.jiraAuth.Store(true)
		r.setStop(err)
		return true
	}
	return false
}

// stopping reports whether the listener was told to stop.
func (r *listenRunner) stopping() bool { return r.ctx.Err() != nil }

// run is the listener after its start: it recovers what a previous listener left (SPEC §9), polls
// until it is told to stop or a stop of §10 happens, then waits for every run's goroutine.
func (r *listenRunner) run() error {
	err := r.recover()
	if err == nil && r.stopError() == nil {
		err = r.adoptReviews()
	}
	if err == nil && r.stopError() == nil {
		err = r.serve()
	}
	if err != nil {
		// Nothing more is polled: what is in progress is cut off, to be resumed on restart.
		r.cancel()
	}
	r.wg.Wait()
	if r.slackDone != nil {
		// Every run has ended: the Socket Mode goroutine is stopped (a --once listener, too) and its
		// last event handled before the listener returns.
		r.cancel()
		r.waitSlack()
	}
	r.mu.Lock()
	r.stopped = true
	r.mu.Unlock()
	r.publish()
	switch {
	case r.fatalErr() != nil:
		return r.fatalErr()
	case r.stopError() != nil:
		return r.stopError()
	}
	return err
}

// serve polls whenever a slot is free (SPEC §3): at start after the recovery, when a run ends, and
// every poll_interval; not while every slot is taken. With once it polls once, as soon as a slot is
// free: with one slot, after the run the recovery resumed, as before the slots.
func (r *listenRunner) serve() error {
	failures := 0
	for {
		// The runs the recovery resumed, or the last poll started, may hold every slot: the poll, its
		// search included, waits for one of them to end.
		r.publish()
		if r.halted() || !r.waitForSlot("") {
			return nil
		}
		// A run that ended before this poll is seen by it.
		select {
		case <-r.wake:
		default:
		}
		r.retain()
		if err := r.watchPass(); err != nil {
			return err
		}
		if err := r.reviewPass(); err != nil {
			return err
		}
		// The queued Slack tasks take the free slots first, in the order they came (SPEC §4 of
		// specs/slack-listener); the poll's tickets take what is left. A plan or a question nobody
		// answered in time ends first (§6.4): it never runs.
		r.expireSlack()
		r.slackPass()
		err := r.poll()
		if !isFatalListen(err) {
			r.polled(err)
			r.publish()
		}
		switch {
		case r.stopError() != nil || r.stopping():
			return nil
		case err != nil && !isFatalListen(err):
			if r.once {
				return err
			}
			failures++
			wait := listener.Backoff(r.lc.PollInterval, failures+1)
			r.logf("the poll failed, the next one is in %s: %s", wait, firstLineOf(err.Error()))
			if r.sleep(r.ctx, wait) != nil {
				return nil
			}
			continue
		case err != nil:
			return err
		}
		failures = 0
		if r.once {
			return nil
		}
		if !r.idle() {
			return nil
		}
	}
}

// idle waits for the next poll: a run ending, or poll_interval when a slot is free. It is false
// when the listener was told to stop.
func (r *listenRunner) idle() bool {
	if !r.slotFree() {
		// Every slot is taken: waitForSlot waits for a run to end, publishing the status meanwhile.
		return !r.stopping()
	}
	t := time.NewTimer(r.lc.PollInterval)
	defer t.Stop()
	tick := t.C
	select {
	case <-tick:
	case <-r.wake:
	case <-r.ctx.Done():
		return false
	}
	return true
}

// listenFatal wraps an error that ends the listener with exit 1 (the state cannot be saved, say).
type listenFatal struct{ err error }

func (e listenFatal) Error() string { return e.err.Error() }
func (e listenFatal) Unwrap() error { return e.err }

func isFatalListen(err error) bool {
	var f listenFatal
	return errors.As(err, &f)
}

// poll searches once and dispatches, in the search's order, every ticket that can be taken while a
// slot is free (SPEC §3).
func (r *listenRunner) poll() error {
	// A claim that may have reached Jira and whose status could not be read is settled first.
	for _, key := range r.unfinished() {
		if r.entryOf(key).Phase != listener.PhaseClaiming || r.halted() {
			continue
		}
		if err := r.recoverEntry(key); err != nil {
			return listenFatal{err}
		}
	}
	if r.halted() {
		return nil
	}
	q := r.lc.Query
	heads, err := r.jira.Search(r.ctx, jira.BuildJQL(q.Projects, q.Label, q.Statuses, q.Reporters), maxListenIssues)
	if err != nil {
		r.isAuth(err)
		return err
	}
	if len(heads) >= maxListenIssues && !r.limitLogged {
		r.limitLogged = true
		r.logf("the search returned %d tickets, the most one poll looks at: the rest wait for a later poll", len(heads))
	}
	for _, h := range heads {
		if r.halted() || !r.slotFree() {
			return nil
		}
		if !r.eligible(h) || r.blocked(h) {
			continue
		}
		if err := r.dispatch(h); err != nil {
			if errors.Is(err, errEpicWaits) {
				// Nothing after the Epic is started in this poll, or the runs that come after it would
				// keep it waiting for ever: it is planned when the runs in progress have ended.
				return nil
			}
			return listenFatal{err}
		}
	}
	return nil
}

// errEpicWaits is dispatch's answer for an Epic that cannot be planned yet because a run is in
// progress (SPEC §3, A12): it is not claimed, and the poll goes no further.
var errEpicWaits = errors.New("an Epic waits for the runs in progress")

// serviceOf is the service the head names, "" when it cannot be named: such a ticket is dispatched
// all the same and blocked in process (SPEC §3).
func (r *listenRunner) serviceOf(h domain.TicketHead) string {
	dirs, err := r.checkout.serviceDirs()
	if err != nil {
		return ""
	}
	service, err := listener.Service(h.Labels, h.Components, dirs, r.lc.Labels.ServicePrefix)
	if err != nil {
		return ""
	}
	return service
}

// serviceBusy reports whether a run of service is in progress, so that h is skipped: not claimed, and
// logged once for the run it waits for.
func (r *listenRunner) serviceBusy(h domain.TicketHead, service string) bool {
	holder, busy := r.holder(service)
	if !busy {
		delete(r.busyOn, h.Key)
		return false
	}
	if r.busyOn == nil {
		r.busyOn = map[string]string{}
	}
	if r.busyOn[h.Key] != holder {
		r.busyOn[h.Key] = holder
		r.logf("%s waits for %s, which is running in %s", h.Key, holder, service)
	}
	return true
}

// eligible is the Go re-check of what the JQL filtered (SPEC §3.3): the search is a filter, not a
// boundary.
func (r *listenRunner) eligible(h domain.TicketHead) bool {
	q := r.lc.Query
	project, _, _ := strings.Cut(h.Key, "-")
	if !slices.ContainsFunc(q.Projects, func(p string) bool { return strings.EqualFold(p, project) }) ||
		!slices.Contains(h.Labels, q.Label) ||
		!slices.ContainsFunc(q.Statuses, func(s string) bool { return strings.EqualFold(s, h.Status) }) ||
		!slices.Contains(q.Reporters, h.Reporter) {
		return false
	}
	e, ok := r.entry(h.Key)
	switch {
	case !ok:
		return true
	case e.Phase != listener.PhaseFinished:
		return false
	case e.Outcome == listener.ResultSpent:
		return false
	}
	return !e.Waiting(r.now())
}

// blocked reports whether h waits for an unfinished blocker (specs/listener-story/SPEC.md §4): with
// listener.blockers set, a ticket with a blocker whose status is not done is skipped, without a
// claim, a comment, an attempt or a state entry. It logs once per ticket and blocker; what it
// remembers is in memory only, and forgotten when the ticket no longer waits.
func (r *listenRunner) blocked(h domain.TicketHead) bool {
	b := r.lc.Blockers
	if b == nil {
		return false
	}
	blocker, waits := listener.Waiting(h, b.LinkType, b.DoneStatuses)
	if !waits {
		delete(r.waitingOn, h.Key)
		return false
	}
	if r.waitingOn == nil {
		r.waitingOn = map[string]string{}
	}
	if r.waitingOn[h.Key] != blocker.Key {
		r.waitingOn[h.Key] = blocker.Key
		status := blocker.Status
		if status == "" {
			status = "no status"
		}
		r.logf("%s waits for %s (%s)", h.Key, blocker.Key, status)
	}
	return true
}

// isEpic reports whether the issue type is one story.jira_issue_types sends to a story plan.
func (r *listenRunner) isEpic(issueType string) bool {
	types := []string{"Epic"}
	if r.cfg.Story != nil && len(r.cfg.Story.JiraIssueTypes) > 0 {
		types = r.cfg.Story.JiraIssueTypes
	}
	return slices.ContainsFunc(types, func(t string) bool { return strings.EqualFold(t, strings.TrimSpace(issueType)) })
}

// dispatch claims the ticket (SPEC §4) and starts its cycle in a slot of its own: the claim is made
// here, the run in a goroutine. A claim that cannot be made leaves everything as it was and the next
// ticket is tried; so does a ticket whose service has a run in progress (SPEC §3).
func (r *listenRunner) dispatch(h domain.TicketHead) error {
	key := h.Key
	// What can never run is ended from the queue, before any claim (SPEC §3.3, §8).
	if e, ok := r.entry(key); ok && e.Spent(r.lc.MaxAttempts) {
		return r.endUnclaimed(h, listener.ResultSpent, "")
	}
	epic := r.isEpic(h.Type)
	if epic && r.lc.Story == nil {
		return r.endUnclaimed(h, listener.ResultBlocked,
			fmt.Sprintf("%s is an %s: plan it as a story (orchestrator story plan --jira %s); the listener runs one ticket as one run in one service.", key, h.Type, key))
	}
	// The service is computed from the head before the claim: at most one run per service. An Epic
	// has none: its plan takes every slot, so it starts only when nothing is in progress.
	service := ""
	if epic {
		if !r.noRuns() {
			r.epicWaits(key)
			return errEpicWaits
		}
		delete(r.busyOn, key)
	} else {
		service = r.serviceOf(h)
		if service != "" && r.serviceBusy(h, service) {
			return nil
		}
	}

	transitions, err := r.jira.Transitions(r.ctx, key)
	if err != nil {
		if !r.isAuth(err) && !r.stopping() {
			r.logf("%s skipped: cannot read its transitions: %s", key, firstLineOf(err.Error()))
		}
		return nil
	}
	start, ok := findTransition(transitions, r.lc.Transitions.Start)
	if !ok {
		r.logf("%s skipped: the transition %q is not offered", key, r.lc.Transitions.Start)
		return nil
	}
	startStatus := start.To
	if startStatus == "" {
		startStatus = r.lc.Transitions.Start
	}

	prev, had := r.entry(key)
	if err := r.begin(key); err != nil {
		r.logf("%s skipped: %v", key, err)
		return nil
	}
	if err := r.update(key, func(e *listener.Entry) {
		e.Status = startStatus
		if epic {
			e.Kind = listener.KindPlan
		} else {
			carryAcceptance(e, prev)
		}
	}); err != nil {
		return err
	}
	if err := r.jira.Transition(r.ctx, key, start.ID); err != nil {
		if !jira.MayExist(err) {
			// Refused, or never sent: a person, or another listener, moved the ticket first, and the
			// workflow allows the claim from the queue's status only. This is the only lock in Jira
			// (SPEC §4), so the ticket is skipped whatever its status is now.
			if !r.isAuth(err) && !r.stopping() {
				r.logf("%s skipped: the claim was refused: %s", key, firstLineOf(err.Error()))
			}
			return r.restore(key, prev, had)
		}
		// The claim may have reached Jira: the entry stays claiming until the status tells (SPEC §9).
		if r.stopping() {
			r.logf("%s: the claim may have been made; its status is read when the listener starts again", key)
			return nil
		}
		status, serr := r.jira.Status(r.bg, key)
		switch {
		case serr != nil:
			r.isAuth(serr)
			r.logf("%s: the claim may have been made and its status cannot be read; it is read again before the next poll: %s", key, firstLineOf(serr.Error()))
			return nil
		case !strings.EqualFold(status, startStatus):
			r.logf("%s skipped: the claim failed: %s", key, firstLineOf(err.Error()))
			return r.restore(key, prev, had)
		}
	}
	if err := r.update(key, func(e *listener.Entry) { e.Phase = listener.PhaseClaimed }); err != nil {
		return err
	}
	if epic {
		r.logf("%s claimed: planning it", key)
		r.startPlan(key, func() error { return r.plan(key) })
		return nil
	}
	r.logf("%s claimed", key)
	r.startRun(key, service, func() error { return r.process(h, prev, service) })
	return nil
}

// epicWaits logs once per Epic that it waits for the runs in progress.
func (r *listenRunner) epicWaits(key string) {
	if r.busyOn == nil {
		r.busyOn = map[string]string{}
	}
	if r.busyOn[key] != "runs" {
		r.busyOn[key] = "runs"
		r.logf("%s is an Epic to plan: it waits for the runs in progress", key)
	}
}

// carryAcceptance gives the entry of a new claim the earlier cycle's acceptance tests, prev's, with
// the service they were the tests of (specs/acceptance/SPEC.md §5, Q4): State.Begin drops them, and
// until process records its decision on them (acceptancePlan) a ticket that goes back to the queue -
// the tests' merge request unread, a checkout or a Jira read that failed - keeps them for the next
// pick, which reads them as its prev. A fix that was due is not carried: a new cycle starts none.
func carryAcceptance(e *listener.Entry, prev listener.Entry) {
	if prev.Acceptance == nil || prev.Service == "" {
		return
	}
	a := *prev.Acceptance
	a.Fixing = false
	e.Service, e.Acceptance = prev.Service, &a
}

// decidedAcceptance is what the entry records of the earlier tests once acceptancePlan decided on
// them, so that a ticket that goes back to the queue before its write step or its service's run ends
// is decided the same way at the next pick, ai-restart's label gone by then or not: the tests a retry
// keeps; the tests whose open merge request the write step updates (Q4), as a write step not finished
// (writing), which the next pick updates again; else none.
func decidedAcceptance(kept, prior *listener.Acceptance) *listener.Acceptance {
	switch {
	case kept != nil:
		return kept
	case prior != nil:
		p := *prior
		p.Phase, p.Fixes, p.Fixing = listener.AcceptanceWriting, 0, false
		return &p
	}
	return nil
}

// restore puts the entry of key back as it was before a claim that did not happen.
func (r *listenRunner) restore(key string, prev listener.Entry, had bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if had {
		r.state.Tickets[key] = prev
	} else {
		r.state.Drop(key)
	}
	return r.saveLocked()
}

// process takes a claimed ticket as far as its outcome. named is the service dispatch named from the
// head before the claim, whose slot the run holds; "" when it could not be named, and it is named
// here, where why it cannot be is the ticket's outcome.
func (r *listenRunner) process(h domain.TicketHead, prev listener.Entry, named string) error {
	key := h.Key
	service := named
	if service == "" {
		dirs, err := r.checkout.serviceDirs()
		if err != nil {
			return r.endInfra(key, err)
		}
		if service, err = listener.Service(h.Labels, h.Components, dirs, r.lc.Labels.ServicePrefix); err != nil {
			return r.endBefore(key, listener.ResultBlocked, err.Error())
		}
		// Named only now (the services directory changed since the claim, a moment ago): the run
		// takes the service's slot, or goes back to the queue when a run is in progress there.
		if !r.bind(key, service) {
			return r.endInfra(key, fmt.Errorf("a run is in progress in its service %s", service))
		}
	}
	project, err := listener.Project(h.Labels, r.lc.Labels.ProjectPrefix)
	if err != nil {
		return r.endBefore(key, listener.ResultBlocked, err.Error())
	}
	if err := r.update(key, func(e *listener.Entry) {
		if !strings.EqualFold(prev.Service, service) {
			// The tests the claim carried were another service's.
			e.Acceptance = nil
		}
		e.Service = service
	}); err != nil {
		return err
	}
	if went, err := r.continueWatch(h, prev, service); went || err != nil {
		return err
	}

	res, err := r.checkout.prepare(r.ctx, service, project)
	if err != nil {
		return r.checkoutProblem(key, err)
	}
	configPath, err := r.configFor(res.Dir)
	if err != nil {
		return r.endBefore(key, listener.ResultFailed, err.Error())
	}
	if reason := r.acceptanceProblem(configPath, service, project); reason != "" {
		return r.endBefore(key, listener.ResultBlocked, reason)
	}
	ticket, err := r.jira.Fetch(r.ctx, key)
	if err != nil {
		return r.jiraProblem(key, err)
	}
	hash := r.ticketHash(ticket)
	restart := slices.Contains(ticket.Labels, r.lc.Labels.Restart)
	// The labels as the ticket was claimed decide (specs/acceptance/SPEC.md §2): nil goes as today. An
	// earlier cycle's tests are kept by a retry, and rewritten by ai-restart (§5, Q4).
	acc, kept, prior, err := r.acceptancePlan(key, configPath, h.Labels, prev, service, restart)
	switch {
	case r.halted():
		return nil
	case errors.Is(err, errTestsMRUnread):
		// The ticket goes back to the queue with the earlier tests the claim carried, and the merge
		// request is read again at the next pick.
		return r.endInfra(key, err)
	case err != nil:
		return err
	}
	if err := r.update(key, func(e *listener.Entry) { e.Acceptance = decidedAcceptance(kept, prior) }); err != nil {
		return err
	}
	if kept != nil {
		r.logf("%s: its acceptance tests on %s are kept; the service's run starts", key, kept.Branch)
	}
	if run := r.previousRun(key, res.Dir, service, prev, hash, restart); run != nil {
		if r.stopping() {
			return nil
		}
		if err := r.update(key, func(e *listener.Entry) {
			e.Phase, e.StartedAt = listener.PhaseRunning, r.now().UTC()
			e.RunID, e.RunDir, e.TicketHash = run.ID, listener.RunDir(service, run.ID), hash
		}); err != nil {
			return err
		}
		r.logf("%s: resuming its earlier run %s", key, run.ID)
		return r.resume(key, res.Dir, configPath, run.ID)
	}
	// A label of listener.labels.stages picks the stages, as run --stage does; labels that disagree
	// run nothing (specs/listener-ticket/SPEC.md §2.2). A resume above keeps its persisted decision.
	stages, err := listener.Stages(ticket.Labels, r.lc.Labels.StageSets())
	if err != nil {
		return r.endBefore(key, listener.ResultBlocked, err.Error())
	}
	if acc != nil && stages != nil {
		// The tests' run and the service's run each end in a push; a stage set may leave it out.
		return r.endBefore(key, listener.ResultBlocked,
			"An acceptance label cannot be combined with a label of listener.labels.stages: remove one of them.")
	}
	comments, err := r.jira.Comments(r.ctx, key)
	if err != nil {
		return r.jiraProblem(key, err)
	}
	text, err := jira.Render(ticket, "", r.cfg.Jira.MaxBytes, jira.RenderOptions{Comments: comments, Bot: r.bot, Own: r.entryOf(key).Comments})
	if err != nil {
		return r.endBefore(key, listener.ResultBlocked,
			fmt.Sprintf("The ticket and its discussion are longer than %d bytes; shorten it.", r.cfg.Jira.MaxBytes))
	}
	attempt := r.entryOf(key).Attempts + 1
	task, err := r.writeTask(ticket, text, attempt, stages)
	if err != nil {
		return r.endInfra(key, err)
	}

	if r.stopping() {
		return nil
	}
	if restart {
		// Best effort: a label left behind only makes the next cycle start a new run again.
		if err := r.jira.RemoveLabel(r.ctx, key, r.lc.Labels.Restart); err != nil {
			r.isAuth(err)
			r.logf("%s: cannot remove the label %s: %s", key, r.lc.Labels.Restart, firstLineOf(err.Error()))
		}
	}
	if acc != nil {
		if kept == nil {
			// The ticket's acceptance tests first, by a run in the tests' service (specs/acceptance/
			// SPEC.md §2.1): a write step that ends the ticket leaves the service's run unstarted.
			if ended, err := r.writeAcceptance(key, ticket, text, attempt, stages, *acc, prior, restart); ended || err != nil {
				return err
			}
			if r.stopping() {
				return nil
			}
		}
		if task, err = r.serviceTask(key, configPath, task); err != nil || r.entryOf(key).Phase == listener.PhaseFinished {
			return err
		}
	}
	return r.runService(key, service, res.Dir, configPath, task, attempt, hash)
}

// errTestsMRUnread is acceptancePlan's: GitLab did not answer for the tests' merge request.
var errTestsMRUnread = errors.New("its acceptance tests' merge request cannot be read")

// runService is the service's run of the ticket's task, in dir under configPath: the last part of
// the cycle, after the write step of its acceptance tests when it has them.
func (r *listenRunner) runService(key, service, dir, configPath string, task listenerTask, attempt int, hash string) error {
	if err := r.update(key, func(e *listener.Entry) {
		e.Phase, e.StartedAt, e.TicketHash, e.Interrupted = listener.PhaseRunning, r.now().UTC(), hash, false
	}); err != nil {
		return err
	}
	// With one slot the run's progress goes to the listener's stderr; with more, to a file of its own.
	out, logPath, closeLog := r.runLog(key, attempt)
	defer closeLog()
	r.logf("%s running in %s%s", key, service, logSuffix(logPath))
	return r.execute(key, dir, true, func(ctx context.Context) error {
		return r.runListenerTask(ctx, dir, configPath, &task, out)
	})
}

// serviceTask is task with the acceptance tests the ticket's entry records (specs/acceptance/SPEC.md
// §2.2): their diff after the ticket, as fenced data, the task file written again with it. Its
// description, which the decision reads, stays the ticket's. A diff that cannot be read ends the
// ticket failed (the entry's phase is then finished).
func (r *listenRunner) serviceTask(key, configPath string, task listenerTask) (listenerTask, error) {
	part, problem := r.acceptanceTestsPart(key, configPath)
	if problem != "" {
		return task, r.endBefore(key, listener.ResultFailed, problem)
	}
	ticket := domain.Ticket{Key: task.Key, URL: task.URL, FetchedAt: task.FetchedAt}
	attempt := r.entryOf(key).Attempts + 1
	next, err := r.writeTaskWith(ticket, task.Description, attempt, task.Stages, nil, part)
	if err != nil {
		return task, r.endInfra(key, err)
	}
	r.logf("%s: the service's run gets the acceptance tests' diff (%d bytes)", key, len(part.Diff))
	return next, nil
}

// acceptancePlan is what the cycle does about the ticket's acceptance tests (specs/acceptance/SPEC.md
// §2, §5, Q4). acc is the service's section when the ticket has tests: a label of when.labels as it
// was claimed, or an earlier cycle's tests in the same service without ai-restart (the decision is
// kept for the ticket's life); nil goes as today, the section removed included. kept, when set, is
// the earlier cycle's tests a retry keeps: the write step is skipped and the service's run starts
// with them. prior, when set, is an earlier cycle's tests whose Draft merge request is open: the
// write step is a revise update of it (ai-restart, or a write step that pushed and did not finish);
// a closed one is a new run. errTestsMRUnread says the merge request could not be read. prev is the
// earlier cycle's entry as the claim found it; until process records the decision (decidedAcceptance)
// the entry holds prev's tests (carryAcceptance), so a requeue before it decides the same at the next
// pick.
func (r *listenRunner) acceptancePlan(key, configPath string, labels []string, prev listener.Entry, service string, restart bool) (acc *config.AcceptanceConfig, kept, prior *listener.Acceptance, err error) {
	acc = acceptanceFor(configPath, labels)
	earlier := prev.Acceptance
	if earlier == nil || !strings.EqualFold(prev.Service, service) {
		return acc, nil, nil, nil
	}
	if acc == nil && !restart {
		if svc, err := config.Load(configPath); err == nil && svc.Acceptance != nil {
			a := *svc.Acceptance
			acc = &a
		}
	}
	if acc == nil || earlier.Project != acc.Project || earlier.Service != acc.TestsService() {
		return acc, nil, nil, nil
	}
	if !restart && earlier.Phase == listener.AcceptanceChecking {
		// A retry after the write step keeps the tests at their recorded commit (§5).
		k := *earlier
		k.Fixes, k.Fixing = 0, false
		return acc, &k, nil, nil
	}
	if earlier.MRIID <= 0 || earlier.Branch == "" || r.pipelines == nil {
		return acc, nil, nil, nil
	}
	mr, err := r.pipelines.MergeRequest(r.ctx, earlier.Project, earlier.MRIID)
	if err != nil {
		r.gitlabProblem(key, err)
		return acc, nil, nil, errTestsMRUnread
	}
	if mr.State != domain.MRStateOpened {
		r.logf("%s: its acceptance tests' merge request !%d is %s: a new write run starts", key, earlier.MRIID, mr.State)
		return acc, nil, nil, nil
	}
	p := *earlier
	if mr.SourceBranch != "" {
		p.Branch = mr.SourceBranch
	}
	r.logf("%s: its acceptance tests' merge request !%d is open: the write step updates it", key, earlier.MRIID)
	return acc, nil, &p, nil
}

// runListenerTask is the run of a ticket's task (its own run, or its acceptance write run) in dir
// under configPath, --mode auto, its progress to out: runTask, or runTaskFn when a test set it.
func (r *listenRunner) runListenerTask(ctx context.Context, dir, configPath string, task *listenerTask, out io.Writer) error {
	if r.runTaskFn != nil {
		return r.runTaskFn(ctx, dir, configPath, task, out)
	}
	return runTask(ctx, dir, configPath, "", "", "", task, nil, task.Stages, false, "", domain.ModeAuto,
		r.claudeAuth, r.codexAuth, false, strings.NewReader(""), plainWriter{out}, out)
}

// runRevise is a revise update run the listener makes in dir under configPath (an acceptance fix
// run, the write step's update of the tests' merge request), --mode auto, its progress to out:
// runTask, or reviseFn when a test set it.
func (r *listenRunner) runRevise(ctx context.Context, dir, configPath string, req *reviseRequest, out io.Writer) error {
	if r.reviseFn != nil {
		return r.reviseFn(ctx, dir, configPath, req, out)
	}
	return runTask(ctx, dir, configPath, "", "", "", nil, req, nil, false, "", domain.ModeAuto,
		r.claudeAuth, r.codexAuth, false, strings.NewReader(""), plainWriter{out}, out)
}

// resumeListenerRun resumes the run id in dir under configPath, --mode auto, its progress to out: a
// run a restart found cut off (resume, recoverWriting). resumeRun, or resumeFn when a test set it.
func (r *listenRunner) resumeListenerRun(ctx context.Context, dir, configPath, id string, out io.Writer) error {
	if r.resumeFn != nil {
		return r.resumeFn(ctx, dir, configPath, id, out)
	}
	return resumeRun(ctx, dir, configPath, id, domain.ModeAuto, r.claudeAuth, r.codexAuth, false,
		strings.NewReader(""), plainWriter{out}, out)
}

// configFor is the configuration file the run of a service loads, absolute: the service's own
// orchestrator.yaml when it has one (the repository's own rules apply, SPEC §6.4), else
// <listener.configs_dir>/<service>/orchestrator.yaml, else listener.default_config.
func (r *listenRunner) configFor(serviceDir string) (string, error) {
	service := filepath.Base(serviceDir)
	own := filepath.Join(serviceDir, defaultConfigPath)
	if _, err := os.Stat(own); err == nil {
		return own, nil
	}
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(r.wd, p)
	}
	if r.lc.ConfigsDir != "" {
		path := abs(filepath.Join(r.lc.ConfigsDir, service, defaultConfigPath))
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
		if r.lc.DefaultConfig == "" {
			return "", fmt.Errorf("the service %s has no %s and there is no %s", service, defaultConfigPath, path)
		}
	}
	def := r.lc.DefaultConfig
	if def == "" {
		return "", fmt.Errorf("the service %s has no %s and listener.default_config is not set", service, defaultConfigPath)
	}
	if _, err := os.Stat(abs(def)); err != nil {
		return "", fmt.Errorf("the service %s has no %s and listener.default_config %s cannot be read", service, defaultConfigPath, r.lc.DefaultConfig)
	}
	return abs(def), nil
}

// acceptanceProblem is why the service's acceptance section cannot be used with this listener
// (specs/acceptance/SPEC.md §1), "" when it can or the service has none: the checks that need the
// listener's configuration, which the service's own Validate cannot make. service and project are
// the ticket's ("" for a project the labels do not name). A configuration that does not load is the
// run's to report, as before.
func (r *listenRunner) acceptanceProblem(configPath, service, project string) string {
	svc, err := config.Load(configPath)
	if err != nil || svc.Acceptance == nil {
		return ""
	}
	problems := config.AcceptanceListenerProblems(*svc.Acceptance, r.cfg, service, project)
	if len(problems) == 0 {
		return ""
	}
	return "The acceptance section of " + service + "'s configuration cannot be used: " + strings.Join(problems, "; ") + "."
}

// writeTask records the task of the run (SPEC §7.2) as tasks/<KEY>.<attempt>.json, the record and
// the input a restart reads back, and returns it as the value the run takes (specs/embed/SPEC.md
// §2.1). stages is what a label of listener.labels.stages chose, nil for a decided run.
func (r *listenRunner) writeTask(t domain.Ticket, text string, attempt int, stages []domain.Stage) (listenerTask, error) {
	return r.writeTaskAs(t, text, attempt, stages, nil)
}

// writeTaskAs is writeTask with the acceptance write run's part (specs/acceptance/SPEC.md §2.1), nil
// for the ticket's own run; such a task is tasks/<KEY>.<attempt>.acceptance.json.
func (r *listenRunner) writeTaskAs(t domain.Ticket, text string, attempt int, stages []domain.Stage, acc *listenerAcceptance) (listenerTask, error) {
	return r.writeTaskWith(t, text, attempt, stages, acc, nil)
}

// writeTaskWith is writeTaskAs with the acceptance tests the service's run of the ticket is given
// (specs/acceptance/SPEC.md §2.2), nil for none.
func (r *listenRunner) writeTaskWith(t domain.Ticket, text string, attempt int, stages []domain.Stage, acc *listenerAcceptance, tests *domain.AcceptanceTests) (listenerTask, error) {
	in := listenerTask{
		V: listenerTaskVersion, Key: t.Key, URL: taskURL(t.URL), FetchedAt: t.FetchedAt.UTC(),
		Description: text, ScrubEnv: r.scrub, Stages: stages, Acceptance: acc, AcceptanceTests: tests,
	}
	name := fmt.Sprintf("%s.%d.json", t.Key, attempt)
	if acc != nil {
		name = fmt.Sprintf("%s.%d.acceptance.json", t.Key, attempt)
	}
	data, err := json.Marshal(in)
	if err != nil {
		return listenerTask{}, err
	}
	// Validated as the run will take it, so a task it would refuse never starts one. The value the
	// run gets is what the file holds.
	task, err := parseListenerTask(data)
	if err != nil {
		return listenerTask{}, err
	}
	if err := os.MkdirAll(r.tasksDir, 0o755); err != nil {
		return listenerTask{}, fmt.Errorf("cannot create %s: %w", r.tasksDir, err)
	}
	file := filepath.Join(r.tasksDir, name)
	if err := persistence.ReplaceFile(file, data); err != nil {
		return listenerTask{}, fmt.Errorf("cannot write %s: %w", file, err)
	}
	return task, nil
}

// taskURL is the address the run records for the ticket. It is only displayed; the task file
// requires https, and config allows plain http for a Jira on a loopback address.
func taskURL(u string) string {
	if rest, ok := strings.CutPrefix(u, "http://"); ok {
		return "https://" + rest
	}
	return u
}

// checkoutProblem maps a checkout failure to SPEC §8 and §10.
func (r *listenRunner) checkoutProblem(key string, err error) error {
	if r.stopping() {
		return nil
	}
	var ce *checkoutError
	if !errors.As(err, &ce) {
		return r.endInfra(key, err)
	}
	r.logf("%s: %s", key, firstLineOf(ce.Error()))
	switch ce.Kind.class() {
	case classBlocked:
		return r.endBefore(key, listener.ResultBlocked, ce.Msg)
	case classFailed:
		return r.endBefore(key, listener.ResultFailed, ce.Msg)
	case classStop:
		r.setStop(&apperr.ConfigError{Msg: "GitLab refused the credential in " + r.cfg.GitLab.TokenEnv + ": " + ce.Msg})
	}
	return r.endInfra(key, ce)
}

// jiraProblem maps a failed read of the ticket: a credential stops the listener, anything else is
// infrastructure.
func (r *listenRunner) jiraProblem(key string, err error) error {
	if r.stopping() {
		return nil
	}
	r.isAuth(err)
	return r.endInfra(key, err)
}

// endInfra puts a claimed ticket that did not run back in the queue: no comment, no attempt, and a
// wait before it is picked again (SPEC §8).
func (r *listenRunner) endInfra(key string, cause error) error {
	r.logf("%s goes back to the queue: %s", key, firstLineOf(cause.Error()))
	if err := r.update(key, func(e *listener.Entry) {
		e.Retries++
		e.Interrupted = false
		e.Outcome = listener.ResultRetry
		e.NextTryAt = r.now().UTC().Add(listener.Backoff(r.lc.PollInterval, e.Retries))
	}); err != nil {
		return err
	}
	return r.write(key, listener.Infrastructure(), nil)
}

// endBefore finishes a ticket that cannot be run at all, before any run: a comment saying why and
// the blocked or failed transition, or for a spent ticket the one comment and failed. No attempt is
// counted (SPEC §8).
func (r *listenRunner) endBefore(key string, result listener.Result, reason string) error {
	if err := r.update(key, func(e *listener.Entry) {
		e.Outcome = result
		e.Interrupted = false
		e.Reason = oneLineText(reason, 900)
		e.Retries = 0
	}); err != nil {
		return err
	}
	return r.write(key, listener.Before(result == listener.ResultBlocked), nil)
}

// endUnclaimed finishes a ticket found in the queue that can never run (its attempts spent, an Epic)
// without claiming it: one comment and the failed or blocked transition from the status it is in,
// which is where it must still be when they are written. The entry is held (claimed) and its outcome
// recorded in one save, so a restart writes what is missing (recoverClaimed).
func (r *listenRunner) endUnclaimed(h domain.TicketHead, result listener.Result, reason string) error {
	if err := r.begin(h.Key); err != nil {
		r.logf("%s skipped: %v", h.Key, err)
		return nil
	}
	if err := r.update(h.Key, func(e *listener.Entry) {
		e.Status, e.Phase, e.Outcome = h.Status, listener.PhaseClaimed, result
		e.Reason = oneLineText(reason, 900)
		e.Retries = 0
	}); err != nil {
		return err
	}
	return r.write(h.Key, listener.Before(result == listener.ResultBlocked), nil)
}
