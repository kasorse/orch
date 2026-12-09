package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/slack"
)

// Slack as the listener's second source of tasks (specs/slack-listener/SPEC.md §3.3, §4, §5, §8, §9;
// MVP.md §51.19). The Socket Mode goroutine hands each event to onSlack, which only
// records a queued entry, saves the state and wakes the loop; the loop's slackPass, before each poll,
// starts the queued tasks in the same slots as the tickets (at most one run per service, so a Slack
// task and a ticket of one service never run at once); processSlack, in the slot's goroutine, makes
// the checkout ready and calls runTask with the task as a value, as process does for a ticket. The
// thread gets Go's texts only: a reaction, the progress message (the same writer as a ticket's
// progress comment, with Slack as its sink) and the outcome message, its intent saved first and
// never posted twice. The run never learns of Slack: the task file holds the message's IDs.
//
// With mode approve (SPEC §6, listen_slack_approve.go) every new run is a plan: runTask with ModePlan
// and the approval given by the caller, which stops after the decision, resumable, and frees the slot.
// The plan is posted with Run and Cancel and the entry waits planned; only Run queues it again, and
// the loop then resumes that run, --mode auto, in a slot. Cancel, the expiry and a second click never
// start a run.
//
// A run that stops for input (SPEC §7, listen_slack_input.go) posts its questions with Run anyway and
// the entry waits needs_input: a reply in the thread or Run anyway queues it again, and the next
// attempt is a new run (with mode approve, a new plan).

// slackRunPrefix starts the slot key of a Slack task: "slack:<channel>/<ts>". A ticket's key never
// starts with it, so the two share r.runs, and a ticket waiting for its service names the task.
const slackRunPrefix = "slack:"

// slackRunKey is the slot key of the Slack task key.
func slackRunKey(key string) string { return slackRunPrefix + key }

// slackKeyOf is the Slack task key of a slot key, and whether it is one.
func slackKeyOf(runKey string) (string, bool) { return strings.CutPrefix(runKey, slackRunPrefix) }

// slackFileName is the stem of a Slack task's files: tasks/<stem>.<attempt>.json and, with more than
// one slot, logs/<stem>.<attempt>.log (SPEC §3.4).
func slackFileName(channel, ts string) string { return "slack-" + channel + "-" + ts }

// slackWait is the wait of a Slack task the infrastructure sent back to the queue (a clone, a fetch, a
// provider failing): in memory, like a ticket's next_try_at would be, and forgotten on restart.
type slackWait struct {
	failures int
	until    time.Time
}

// listenSlackAPI, when set, is the Web API's base URL the listener's Slack client calls instead of
// Slack's (SetListenSlackAPI). It exists for the integration tests' fake Slack; nothing sets it in
// production.
var listenSlackAPI atomic.Pointer[string]

// SetListenSlackAPI points every Slack client the listener builds at url (a fake's Web API, ending
// in "/"), with a short reconnection wait, and returns a function that puts the previous value back.
// It exists for the integration tests, which live in another package.
func SetListenSlackAPI(url string) (restore func()) {
	var next *string
	if url != "" {
		next = &url
	}
	previous := listenSlackAPI.Swap(next)
	return func() { listenSlackAPI.Store(previous) }
}

// newListenerSlack builds the Slack client of listener.slack (specs/slack-listener/SPEC.md §2). With
// newListenerJiraClient it is a place the credential values are read from the environment; it calls
// nothing. logf may be nil.
func newListenerSlack(cfg config.Config, logf func(format string, args ...any)) *slack.Client {
	s := cfg.Listener.Slack
	opts := slack.Options{
		BotToken: os.Getenv(s.BotTokenEnv), AppToken: os.Getenv(s.AppTokenEnv),
		BotTokenEnv: s.BotTokenEnv, AppTokenEnv: s.AppTokenEnv,
		Logf: logf,
	}
	if u := listenSlackAPI.Load(); u != nil {
		opts.APIURL = *u
		opts.Reconnect = func(int) time.Duration { return 50 * time.Millisecond }
	}
	return slack.New(opts)
}

// checkSlackNetwork is doctor --network's Slack check: auth.test with the bot token, reporting the
// bot's user and team (MVP.md §55.1).
func checkSlackNetwork(ctx context.Context, cfg config.Config) (checkOutcome, error) {
	id, err := newListenerSlack(cfg, nil).Me(ctx)
	if err != nil {
		return checkOutcome{}, err
	}
	return checkOutcome{text: fmt.Sprintf("Slack answers listener.slack.bot_token_env (%s) as %s (%s) in %s (%s)",
		cfg.Listener.Slack.BotTokenEnv, id.User, id.UserID, id.Team, id.TeamID)}, nil
}

// startSlack starts the Socket Mode goroutine (SPEC §4). It returns at once; waitSlack waits for the
// goroutine's end, after the context was cancelled. Slack refusing a token stops the listener with
// exit 2 (SPEC §9); any other failure is the client's log line and reconnection.
func (r *listenRunner) startSlack() {
	if r.slack == nil {
		return
	}
	done := make(chan struct{})
	r.slackDone = done
	r.logf("listening on Slack as %s, mode %s", r.slackBot, r.lc.Slack.Mode)
	go func() {
		defer close(done)
		if err := r.slack.Listen(r.ctx, r.onSlack); err != nil {
			r.slackAuth.Store(true)
			r.logf("Slack refused a token, the listener stops: %s", firstLineOf(err.Error()))
			r.setStop(err)
		}
	}()
}

// waitSlack waits for the Socket Mode goroutine to end; the caller cancelled r.ctx.
func (r *listenRunner) waitSlack() {
	if r.slackDone != nil {
		<-r.slackDone
	}
}

// slackEntry is the Slack entry of key and whether there is one.
func (r *listenRunner) slackEntry(key string) (listener.SlackEntry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state.SlackEntry(key)
}

// hasSlack reports whether key is a Slack task.
func (r *listenRunner) hasSlack(key string) bool {
	_, ok := r.slackEntry(key)
	return ok
}

// updateSlack changes the Slack entry of key and saves.
func (r *listenRunner) updateSlack(key string, change func(e *listener.SlackEntry)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.state.SlackEntry(key)
	if !ok {
		return fmt.Errorf("%s is not a Slack task", key)
	}
	change(&e)
	if err := r.state.SetSlack(key, e); err != nil {
		return err
	}
	return r.saveLocked()
}

// slackAllowed reports whether user is in listener.slack.users.
func (r *listenRunner) slackAllowed(user string) bool {
	return r.lc.Slack != nil && slices.Contains(r.lc.Slack.Users, user)
}

// onSlack is the handler of the Socket Mode goroutine, one event at a time (SPEC §4): it never starts
// a run. A message from a user in listener.slack.users becomes a queued entry and wakes the loop;
// anyone else's gets one reply and a log line. A click by such a user decides a plan (onSlackAction);
// anyone else's does nothing.
func (r *listenRunner) onSlack(ev slack.Event) {
	if r.halted() {
		return
	}
	if !listener.ValidSlackChannel(ev.Channel) || !listener.ValidSlackTS(ev.TS) || !listener.ValidSlackUser(ev.User) {
		r.logf("slack: an event with an unexpected channel, ts or user is ignored")
		return
	}
	if ev.Kind == slack.EventAction {
		if !r.slackAllowed(ev.User) {
			r.logf("slack: a click by %s, who is not in listener.slack.users, is ignored", ev.User)
			return
		}
		r.onSlackAction(ev)
		return
	}
	if ev.Kind == slack.EventMessage {
		r.onSlackMessage(ev)
	}
}

// onSlackMessage takes one message (SPEC §3.1, §3.3).
func (r *listenRunner) onSlackMessage(ev slack.Event) {
	key := listener.SlackKey(ev.Channel, ev.TS)
	thread := ev.TS
	if ev.ThreadTS != "" {
		thread = ev.ThreadTS
	}
	if !r.slackAllowed(ev.User) {
		r.logf("slack: %s: %s is not in listener.slack.users; the message is refused", key, ev.User)
		r.slackReply(key, ev.Channel, thread, listener.SlackNotAllowed())
		return
	}
	if _, ok := r.slackEntry(key); ok {
		// Slack delivers an event again when its acknowledgement was late: the task exists.
		return
	}
	if ev.ThreadTS != "" && ev.ThreadTS != ev.TS {
		// A reply in the thread of a task is never a new task: an answer to its questions, if it
		// waits for one (SPEC §7.1).
		if parent := listener.SlackKey(ev.Channel, ev.ThreadTS); r.hasSlack(parent) {
			r.onSlackReply(ev, parent)
			return
		}
	}
	known := r.slackServices()
	msg, err := listener.ParseSlack(ev.Text, ev.Channel, listener.SlackParse{
		Bot: r.slackBot, Services: known, Channels: r.lc.Slack.Channels,
		Ticket: func(ref string) (string, error) { return jira.ParseRef(ref, r.cfg.Jira.BaseURL) },
	})
	if err != nil {
		r.logf("slack: %s: the message is refused: %s", key, firstLineOf(err.Error()))
		r.slackReply(key, ev.Channel, thread, listener.SlackRefusal(err, known))
		return
	}
	if msg.Ticket != "" {
		if e, ok := r.entry(msg.Ticket); ok && e.Phase != listener.PhaseFinished {
			r.logf("slack: %s: %s is in progress from Jira; the message is refused", key, msg.Ticket)
			r.slackReply(key, ev.Channel, thread, listener.SlackTicketBusy(msg.Ticket))
			return
		}
	}

	e := listener.SlackEntry{
		Channel: ev.Channel, TS: ev.TS, User: ev.User, Text: msg.Text, Ticket: msg.Ticket,
		Service: msg.Service, Project: r.lc.Slack.Services[msg.Service],
		Phase: listener.SlackQueued, QueuedAt: r.now().UTC(),
	}
	r.mu.Lock()
	if err := r.state.AddSlack(e); err != nil {
		r.mu.Unlock()
		r.logf("slack: %s is not taken: %v", key, err)
		return
	}
	if err := r.saveLocked(); err != nil {
		r.state.DropSlack(key)
		r.mu.Unlock()
		r.fail(err)
		return
	}
	ahead := r.slackAheadLocked(key, e)
	free := r.planning == "" && len(r.runs) < r.maxRuns()
	r.mu.Unlock()
	r.publish()

	what := firstNonEmpty(e.Ticket, "a message")
	r.logf("%s queued (%s by %s, service %s)", slackRunKey(key), what, e.User, firstNonEmpty(e.Service, "from the ticket"))
	r.slackReact(key, e.Channel, e.TS, listener.SlackReactionQueued)
	if ahead > 0 || !free {
		r.slackReply(key, e.Channel, e.TS, listener.SlackQueuedText(e.Service, ahead))
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// slackServices are the services a message may name: the directories under services_dir and the
// keys of listener.slack.services, sorted.
func (r *listenRunner) slackServices() []string {
	var names []string
	if r.checkout != nil {
		names, _ = r.checkout.serviceDirs()
	}
	for name := range r.lc.Slack.Services {
		if !slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) }) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// slackAheadLocked is how many tasks a new Slack task waits for: the queued Slack tasks of its service
// before it and the run in progress there (any queued task before it when its service is not known
// yet). The caller holds mu.
func (r *listenRunner) slackAheadLocked(key string, e listener.SlackEntry) int {
	n := 0
	for k, o := range r.state.Slack {
		if k == key || o.Phase != listener.SlackQueued {
			continue
		}
		if e.Service != "" && !strings.EqualFold(o.Service, e.Service) {
			continue
		}
		if o.QueuedAt.Before(e.QueuedAt) || (o.QueuedAt.Equal(e.QueuedAt) && k < key) {
			n++
		}
	}
	if e.Service != "" {
		if _, busy := r.holderLocked(e.Service); busy {
			n++
		}
	}
	return n
}

// queuedSlack are the keys of the queued Slack tasks in queued_at order.
func (r *listenRunner) queuedSlack() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var keys []string
	for k, e := range r.state.Slack {
		if e.Phase == listener.SlackQueued {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := r.state.Slack[keys[i]], r.state.Slack[keys[j]]
		if !a.QueuedAt.Equal(b.QueuedAt) {
			return a.QueuedAt.Before(b.QueuedAt)
		}
		return keys[i] < keys[j]
	})
	return keys
}

// slackReady reports whether the queued Slack task key may be started now: it holds no slot, and it
// does not wait after a failure of the infrastructure.
func (r *listenRunner) slackReady(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, inSlot := r.runs[slackRunKey(key)]; inSlot {
		return false
	}
	w, waits := r.slackRetry[key]
	return !waits || !r.now().Before(w.until)
}

// slackPass is the loop's Slack turn, before each poll (SPEC §4): it starts the queued Slack tasks in
// queued_at order while a slot is free, at most one run per service. A task whose service has a run in
// progress (a ticket's or another task's) waits and holds nothing back: the next one, or a ticket of
// another service, may take the slot.
func (r *listenRunner) slackPass() {
	if r.slack == nil {
		return
	}
	for _, key := range r.queuedSlack() {
		if r.halted() || !r.slotFree() {
			return
		}
		e, ok := r.slackEntry(key)
		if !ok || e.Phase != listener.SlackQueued || !r.slackReady(key) || !r.canStart(e.Service) {
			continue
		}
		r.start(slackRunKey(key), e.Service, false, func() error { return r.processSlack(key) })
	}
}

// processSlack takes a queued Slack task as far as its outcome, in its slot (SPEC §3.3, §4): the
// ticket it names (read, never written), the service and its checkout, the configuration, the task
// file and the run, --mode auto.
func (r *listenRunner) processSlack(key string) error {
	runKey := slackRunKey(key)
	e, ok := r.slackEntry(key)
	if !ok || e.Phase != listener.SlackQueued {
		return nil
	}
	service, project := e.Service, e.Project
	var ticket *domain.Ticket
	var comments []domain.TicketComment
	if e.Ticket != "" {
		if t, ok := r.entry(e.Ticket); ok && t.Phase != listener.PhaseFinished {
			return r.closeSlack(key, listener.ResultBlocked, "the listener is running "+e.Ticket+" from Jira",
				listener.SlackTicketBusy(e.Ticket), listener.SlackReactionFailed)
		}
		t, err := r.jira.Fetch(r.ctx, e.Ticket)
		if err != nil {
			return r.slackJiraProblem(key, e.Ticket, err)
		}
		ticket = &t
		if service == "" {
			// The ticket names the service and the project, as for a ticket of the Jira flow (A5).
			dirs, err := r.checkout.serviceDirs()
			if err != nil {
				return r.requeueSlack(key, err)
			}
			if service, err = listener.Service(t.Labels, t.Components, dirs, r.lc.Labels.ServicePrefix); err != nil {
				return r.endSlackBefore(key, listener.ResultBlocked, err.Error())
			}
			if project, err = listener.Project(t.Labels, r.lc.Labels.ProjectPrefix); err != nil {
				return r.endSlackBefore(key, listener.ResultBlocked, err.Error())
			}
			if !r.bind(runKey, service) {
				// A run is in progress there now: back to the queue, with its service known.
				r.logf("%s waits: a run is in progress in its service %s", runKey, service)
				return r.updateSlack(key, func(e *listener.SlackEntry) { e.Service, e.Project = service, project })
			}
		}
		if comments, err = r.jira.Comments(r.ctx, e.Ticket); err != nil {
			return r.slackJiraProblem(key, e.Ticket, err)
		}
	}
	if err := r.updateSlack(key, func(e *listener.SlackEntry) { e.Service, e.Project = service, project }); err != nil {
		return err
	}

	res, err := r.checkout.prepare(r.ctx, service, project)
	if err != nil {
		return r.slackCheckoutProblem(key, err)
	}
	configPath, err := r.configFor(res.Dir)
	if err != nil {
		return r.endSlackBefore(key, listener.ResultFailed, err.Error())
	}
	e, _ = r.slackEntry(key)
	if run := r.previousSlackRun(key, res.Dir, e); run != nil {
		if r.stopping() {
			return nil
		}
		if err := r.updateSlack(key, func(e *listener.SlackEntry) {
			e.Phase, e.StartedAt, e.Interrupted = listener.SlackRunning, r.now().UTC(), false
			e.RunID, e.RunDir = run.ID, listener.RunDir(e.Service, run.ID)
		}); err != nil {
			return err
		}
		if e.ApprovedBy != "" && slackPlanWaits(run) {
			r.logf("%s: resuming its plan %s, approved by %s", runKey, run.ID, e.ApprovedBy)
		} else {
			r.logf("%s: resuming its earlier run %s", runKey, run.ID)
		}
		return r.resumeSlack(key, res.Dir, configPath, run.ID)
	}

	text := e.Text
	if ticket != nil {
		// The message's text is the operator's notes on the ticket (A5).
		if text, err = jira.Render(*ticket, e.Text, r.cfg.Jira.MaxBytes, jira.RenderOptions{Comments: comments, Bot: r.bot, Own: r.entryOf(e.Ticket).Comments}); err != nil {
			return r.endSlackBefore(key, listener.ResultBlocked,
				fmt.Sprintf("The ticket %s and its discussion are longer than %d bytes; shorten it.", e.Ticket, r.cfg.Jira.MaxBytes))
		}
	}
	attempt := e.Attempts + 1
	task, err := r.writeSlackTask(e, ticket, text, attempt)
	if err != nil {
		return r.endSlackBefore(key, listener.ResultFailed, err.Error())
	}
	if r.stopping() {
		return nil
	}
	// With mode approve every new run is a plan, approved in advance by this caller (no question on
	// stdin): it stops after the decision, and only Run in the thread lets it go on (SPEC §6). An
	// approval given to an earlier run is not this one's.
	mode, what := domain.ModeAuto, "running"
	if r.slackApprove() {
		mode, what = domain.ModePlan, "planning"
	}
	if err := r.updateSlack(key, func(e *listener.SlackEntry) {
		e.Phase, e.StartedAt, e.Attempts, e.Interrupted = listener.SlackRunning, r.now().UTC(), attempt, false
		e.RunID, e.RunDir = "", ""
		if mode == domain.ModePlan {
			e.ApprovedBy = ""
		}
	}); err != nil {
		return err
	}
	r.mu.Lock()
	delete(r.slackRetry, key)
	r.mu.Unlock()
	out, logPath, closeLog := r.runLog(slackFileName(e.Channel, e.TS), attempt)
	defer closeLog()
	r.logf("%s %s in %s%s", runKey, what, service, logSuffix(logPath))
	return r.executeSlack(key, res.Dir, func(ctx context.Context) error {
		return runTask(ctx, res.Dir, configPath, "", "", "", &task, nil, nil, false, "", mode,
			r.claudeAuth, r.codexAuth, false, strings.NewReader(""), plainWriter{out}, out)
	})
}

// writeSlackTask records the task of a Slack run as tasks/slack-<channel>-<ts>.<attempt>.json (SPEC
// §3.4): the message's IDs, the ticket it named, and the text; validated as the run will take it.
func (r *listenRunner) writeSlackTask(e listener.SlackEntry, ticket *domain.Ticket, text string, attempt int) (listenerTask, error) {
	in := listenerTask{
		V: listenerTaskVersion, Description: text, ScrubEnv: r.scrub,
		Slack:           &domain.SlackRef{Channel: e.Channel, TS: e.TS, User: e.User},
		ClarifyOverride: e.Override,
	}
	if ticket != nil {
		in.Key, in.URL, in.FetchedAt = ticket.Key, taskURL(ticket.URL), ticket.FetchedAt.UTC()
	}
	data, err := json.Marshal(in)
	if err != nil {
		return listenerTask{}, err
	}
	task, err := parseListenerTask(data)
	if err != nil {
		return listenerTask{}, err
	}
	if err := os.MkdirAll(r.tasksDir, 0o755); err != nil {
		return listenerTask{}, fmt.Errorf("cannot create %s: %w", r.tasksDir, err)
	}
	file := filepath.Join(r.tasksDir, fmt.Sprintf("%s.%d.json", slackFileName(e.Channel, e.TS), attempt))
	if err := persistence.ReplaceFile(file, data); err != nil {
		return listenerTask{}, fmt.Errorf("cannot write %s: %w", file, err)
	}
	return task, nil
}

// previousSlackRun is the earlier run of the task that a new turn continues instead of starting
// another: the plan Run approved (SPEC §6), or one the infrastructure stopped (a provider failure),
// with its worktree and steps. Not one that needs input or opened its merge request, and with mode
// approve never one nobody approved: that task plans again.
func (r *listenRunner) previousSlackRun(key, dir string, e listener.SlackEntry) *domain.Run {
	if !listener.ValidRunID(e.RunID) || (r.slackApprove() && e.ApprovedBy == "") {
		return nil
	}
	run, err := persistence.NewStore(filepath.Join(dir, runsBaseDir)).LoadRun(e.RunID)
	if err != nil {
		r.logf("%s: cannot read its earlier run %s, a new run starts: %s", slackRunKey(key), e.RunID, firstLineOf(err.Error()))
		return nil
	}
	if !slackRunOf(run, e) {
		return nil
	}
	approvedPlan := e.ApprovedBy != "" && slackPlanWaits(run)
	if !approvedPlan && run.Status != domain.RunStopped && run.Status != domain.RunFailed {
		return nil
	}
	if run.FailureReason == domain.FailureTaskNeedsInput || (run.MR != nil && run.MR.State == domain.MRCreated) {
		return nil
	}
	return run
}

// slackRunOf reports whether run is a run of the Slack task e: its task.source names the message.
func slackRunOf(run *domain.Run, e listener.SlackEntry) bool {
	src := run.Task.Source
	return src != nil && src.Slack != nil && src.Slack.Channel == e.Channel && src.Slack.TS == e.TS
}

// resumeSlack continues the run id of the Slack task key in the service directory dir.
func (r *listenRunner) resumeSlack(key, dir, configPath, id string) error {
	e, _ := r.slackEntry(key)
	out, logPath, closeLog := r.runLog(slackFileName(e.Channel, e.TS), max(e.Attempts, 1))
	defer closeLog()
	if logPath != "" {
		r.logf("%s: its output goes to %s", slackRunKey(key), logPath)
	}
	return r.executeSlack(key, dir, func(ctx context.Context) error {
		return resumeRun(ctx, dir, configPath, id, domain.ModeAuto, r.claudeAuth, r.codexAuth, false,
			strings.NewReader(""), plainWriter{out}, out)
	})
}

// executeSlack is execute for a Slack task: one call of the run in dir, in this process, with the
// progress message's writer in its context and a panic contained, then the outcome.
func (r *listenRunner) executeSlack(key, dir string, call func(ctx context.Context) error) error {
	runKey := slackRunKey(key)
	ctx, rec := withResultRecorder(r.ctx)
	pw := r.startSlackProgress(key)
	if pw != nil {
		ctx = withProgress(ctx, pw.report)
	}
	err := r.contained(runKey, func() error {
		if h := listenRunHook.Load(); h != nil {
			(*h)(runKey)
		}
		return call(ctx)
	})
	pw.stop()
	return r.afterSlackRun(key, dir, buildResult(rec, err))
}

// afterSlackRun decides the outcome of a Slack task's run that returned res, as afterRun does for a
// ticket (listener.Decide): a run cut off by the stop stays running, to be resumed on restart; a
// provider failure goes back to the queue after a wait; anything else ends the task with its outcome
// message.
func (r *listenRunner) afterSlackRun(key, dir string, res runResult) error {
	runKey := slackRunKey(key)
	line, code := res, res.ExitCode
	e, ok := r.slackEntry(key)
	if !ok {
		return nil
	}
	var run *domain.Run
	if listener.ValidRunID(line.RunID) {
		if loaded, err := persistence.NewStore(filepath.Join(dir, runsBaseDir)).LoadRun(line.RunID); err == nil {
			run = loaded
			e.RunID, e.RunDir = line.RunID, listener.RunDir(e.Service, line.RunID)
		} else {
			r.logf("%s: cannot read run %s: %s", runKey, line.RunID, firstLineOf(err.Error()))
		}
	}
	if listener.CutOff(code, r.stopping()) {
		e.Interrupted = true
		if err := r.setSlack(key, e); err != nil {
			return err
		}
		r.logf("%s: the run was interrupted; it is resumed when the listener starts again", runKey)
		return nil
	}
	if code == listener.ExitOK && e.ApprovedBy == "" && run != nil && run.Mode == domain.ModePlan && slackPlanWaits(run) {
		// The plan of mode approve stopped after its decision: posted with Run and Cancel (SPEC §6).
		return r.planSlack(key, dir, run)
	}
	reason := firstNonEmpty(line.FailureReason)
	if reason == "" && run != nil {
		reason = run.FailureReason
	}
	mrCreated := run != nil && run.MR != nil && run.MR.State == domain.MRCreated
	answer := ""
	if code == listener.ExitOK && !mrCreated {
		answer = r.runAnswer(runKey, dir, run)
	}
	d := listener.Decide(listener.RunOutcome{
		ExitCode: code, FailureKind: line.FailureKind, FailureReason: reason,
		MRCreated: mrCreated, Answered: answer != "",
	})
	switch {
	case d.Transition == listener.ResultNone:
		// Cancelled by someone else: it stays where it is, to be resumed on restart.
		e.Interrupted = true
		return r.setSlack(key, e)
	case d.Backoff || d.Stop:
		if err := r.setSlack(key, e); err != nil {
			return err
		}
		r.endSlackProgress(key, firstNonEmpty(line.RunID, e.RunID), listener.ResultRetry)
		if d.Stop {
			r.setStop(&apperr.ConfigError{Msg: fmt.Sprintf("the run of %s failed on a credential: %s", runKey, firstLineOf(firstNonEmpty(line.Error, reason)))})
		}
		return r.requeueSlack(key, fmt.Errorf("the run ended with exit %d", code))
	}
	if err := r.setSlack(key, e); err != nil {
		return err
	}
	if code != listener.ExitOK {
		r.logf("%s: the run ended with exit %d", runKey, code)
	}
	r.endSlackProgress(key, firstNonEmpty(line.RunID, e.RunID), d.Transition)
	text := r.slackOutcomeText(e, d, &outcome{run: run, line: line, answer: answer})
	if d.Comment == listener.CommentNeedsInput && run != nil {
		// The task needs more detail (SPEC §7.1): the questions with Run anyway, and the task waits.
		return r.askSlack(key, run, text)
	}
	return r.closeSlack(key, d.Transition, reason, text, listener.SlackReaction(code, d))
}

// setSlack replaces the Slack entry of key and saves.
func (r *listenRunner) setSlack(key string, e listener.SlackEntry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.state.SetSlack(key, e); err != nil {
		return err
	}
	return r.saveLocked()
}

// slackOutcomeText is the outcome message of a run (SPEC §5.3), from Decide's decision and what the
// run left: every value a model, a person or a ticket wrote is escaped by the text, a model's answer
// was redacted first (runAnswer), and what looks like a secret in a reason is withheld.
func (r *listenRunner) slackOutcomeText(e listener.SlackEntry, d listener.Decision, oc *outcome) string {
	res := listener.SlackResult{Decision: d, RunID: firstNonEmpty(oc.line.RunID, e.RunID), Answer: oc.answer, Rounds: e.Rounds}
	run := oc.run
	reason := oc.line.FailureReason
	if run != nil {
		found := domain.ComputeOutcome(*run, nil)
		res.Verdict, res.Cost = string(found.ReviewVerdict), found.Usage.CostUSD
		if run.MR != nil {
			res.MergeRequest = run.MR.URL
		}
		res.Stages = workflowStages(run)
		res.Failed = r.scrubText(lastFailure(run))
		res.Points, res.Assumed = r.openPoints(run), r.assumedPoints(run)
		if reason == "" {
			reason = run.FailureReason
		}
		if mr := run.MR; mr != nil && reason == "" && d.Comment == listener.CommentFailure {
			reason = firstNonEmpty(mr.Error, mr.Skipped)
		}
	}
	if d.Comment == listener.CommentError {
		reason = firstNonEmpty(oc.line.Error, reason)
	}
	res.Reason = r.scrubText(firstNonEmpty(reason, oc.line.Error))
	return listener.SlackOutcome(res)
}

// closeSlack finishes the Slack task key with result and posts text, its outcome message, in the
// task's thread, then the reaction (SPEC §5.3). The intent is saved with the outcome, before the
// post: a task never gets its outcome twice, and a failed post is a log line.
func (r *listenRunner) closeSlack(key string, result listener.Result, reason, text, reaction string) error {
	runKey := slackRunKey(key)
	var e listener.SlackEntry
	post := false
	if err := r.updateSlack(key, func(x *listener.SlackEntry) {
		post = x.Writes.Outcome == (listener.SlackWrite{})
		x.Phase, x.Outcome, x.Interrupted = listener.SlackFinished, result, false
		x.Reason = oneLineText(reason, 900)
		x.FinishedAt = r.now().UTC()
		if post {
			x.Writes.Outcome = listener.SlackWrite{Intent: true}
		}
		e = *x
	}); err != nil {
		return err
	}
	r.mu.Lock()
	delete(r.slackRetry, key)
	r.mu.Unlock()
	r.logf("%s finished: %s", runKey, result)
	if !post || r.slack == nil || r.slackAuth.Load() {
		return nil
	}
	ts, err := r.slack.Post(r.bg, e.Channel, e.TS, text)
	switch {
	case err == nil:
		if err := r.updateSlack(key, func(e *listener.SlackEntry) { e.Writes.Outcome = listener.SlackWrite{TS: ts} }); err != nil {
			return err
		}
	case slackNotSent(err):
		r.slackProblem(r.bg, key, "cannot post its outcome", err)
		if err := r.updateSlack(key, func(e *listener.SlackEntry) { e.Writes.Outcome = listener.SlackWrite{} }); err != nil {
			return err
		}
	default:
		r.slackProblem(r.bg, key, "its outcome may have been posted and is not posted again", err)
	}
	r.slackReact(key, e.Channel, e.TS, reaction)
	return nil
}

// endSlackBefore finishes a Slack task that cannot be run at all, before any run (SPEC §8's blocked
// and failed before a run, as for a ticket): the outcome message says why.
func (r *listenRunner) endSlackBefore(key string, result listener.Result, reason string) error {
	r.logf("%s: %s", slackRunKey(key), firstLineOf(reason))
	return r.closeSlack(key, result, reason, listener.SlackNotRun(result, reason), listener.SlackReactionFailed)
}

// requeueSlack puts a Slack task the infrastructure stopped back in the queue: no message, and a wait
// before it is started again (listener.Backoff over poll_interval, as for a ticket's retry).
func (r *listenRunner) requeueSlack(key string, cause error) error {
	if err := r.updateSlack(key, func(e *listener.SlackEntry) {
		if e.Phase != listener.SlackQueued {
			e.Phase, e.QueuedAt = listener.SlackQueued, r.now().UTC()
		}
		e.Interrupted = false
	}); err != nil {
		return err
	}
	r.mu.Lock()
	if r.slackRetry == nil {
		r.slackRetry = map[string]slackWait{}
	}
	w := r.slackRetry[key]
	w.failures++
	wait := listener.Backoff(r.lc.PollInterval, w.failures)
	w.until = r.now().Add(wait)
	r.slackRetry[key] = w
	r.mu.Unlock()
	r.logf("%s goes back to the queue for %s: %s", slackRunKey(key), wait, firstLineOf(cause.Error()))
	return nil
}

// slackCheckoutProblem maps a checkout failure as checkoutProblem does for a ticket.
func (r *listenRunner) slackCheckoutProblem(key string, err error) error {
	if r.stopping() {
		return nil
	}
	var ce *checkoutError
	if !errors.As(err, &ce) {
		return r.requeueSlack(key, err)
	}
	switch ce.Kind.class() {
	case classBlocked:
		return r.endSlackBefore(key, listener.ResultBlocked, ce.Msg)
	case classFailed:
		return r.endSlackBefore(key, listener.ResultFailed, ce.Msg)
	case classStop:
		r.setStop(&apperr.ConfigError{Msg: "GitLab refused the credential in " + r.cfg.GitLab.TokenEnv + ": " + ce.Msg})
	}
	return r.requeueSlack(key, ce)
}

// slackJiraProblem maps a failed read of the ticket a message named: a credential stops the listener,
// a ticket Jira does not show ends the task blocked, anything else is infrastructure.
func (r *listenRunner) slackJiraProblem(key, ticket string, err error) error {
	if r.stopping() {
		return nil
	}
	if r.isAuth(err) {
		return nil
	}
	var jerr *apperr.JiraError
	if errors.As(err, &jerr) && jerr.Kind == apperr.JiraNotFound {
		return r.endSlackBefore(key, listener.ResultBlocked, fmt.Sprintf("Jira does not show %s to the listener's account.", ticket))
	}
	return r.requeueSlack(key, err)
}

// slackPanicked ends a Slack task whose cycle panicked outside the run (cycle): failed, with the panic
// as its reason, unless it already ended.
func (r *listenRunner) slackPanicked(key, panicked string) error {
	e, ok := r.slackEntry(key)
	if !ok || e.Phase == listener.SlackFinished {
		return nil
	}
	again, err := r.guard(slackRunKey(key), func() error {
		return r.endSlackBefore(key, listener.ResultFailed, "internal error: "+panicked)
	})
	if again != "" {
		r.logf("%s: it stays %s; the listener takes it up again when it starts again", slackRunKey(key), e.Phase)
		return nil
	}
	return err
}

// slackReply posts text in the thread of the message key started, a failure being a log line.
func (r *listenRunner) slackReply(key, channel, thread, text string) {
	if r.slack == nil || r.slackAuth.Load() {
		return
	}
	if _, err := r.slack.Post(r.ctx, channel, thread, text); err != nil {
		r.slackProblem(r.ctx, key, "cannot reply", err)
	}
}

// slackReact adds emoji to the message key started, a failure being a log line.
func (r *listenRunner) slackReact(key, channel, ts, emoji string) {
	if r.slack == nil || r.slackAuth.Load() {
		return
	}
	if err := r.slack.React(r.bg, channel, ts, emoji); err != nil {
		r.slackProblem(r.bg, key, "cannot react", err)
	}
}

// slackProblem logs a failed Slack call. Slack refusing a token stops the listener with exit 2, as
// Jira's does (SPEC §9); nothing more is written to Slack then.
func (r *listenRunner) slackProblem(ctx context.Context, key, what string, err error) {
	var se *apperr.SlackError
	if errors.As(err, &se) && se.Kind == apperr.SlackAuth {
		r.slackAuth.Store(true)
		r.setStop(err)
	}
	if ctx.Err() == nil || r.slackAuth.Load() {
		r.logf("%s: %s: %s", slackRunKey(key), what, firstLineOf(err.Error()))
	}
}

// slackNotSent reports whether a failed post never reached Slack: only a 429, answered before the
// call was processed. Anything else may have been posted, and is never posted again.
func slackNotSent(err error) bool {
	var se *apperr.SlackError
	return errors.As(err, &se) && se.Kind == apperr.SlackRate
}

// recoverSlack is the restart of the Slack tasks (SPEC §8): a running one goes on in a slot of its own,
// as a ticket's does; a queued one stays queued for slackPass; planned and needs_input wait for their
// expiry. Without listener.slack they all wait, untouched.
func (r *listenRunner) recoverSlack() {
	r.mu.Lock()
	var running []string
	waiting := 0
	for k, e := range r.state.Slack {
		switch e.Phase {
		case listener.SlackRunning:
			running = append(running, k)
		case listener.SlackFinished:
		default:
			waiting++
		}
	}
	r.mu.Unlock()
	sort.Strings(running)
	if r.slack == nil {
		if n := len(running) + waiting; n > 0 {
			r.logf("%d Slack task(s) wait in the state: listener.slack is not configured", n)
		}
		return
	}
	for _, key := range running {
		if r.halted() {
			return
		}
		e, ok := r.slackEntry(key)
		if !ok || e.Phase != listener.SlackRunning {
			continue
		}
		r.logf("%s was running when the listener stopped", slackRunKey(key))
		if !r.waitForSlot(e.Service) {
			return
		}
		r.start(slackRunKey(key), e.Service, false, func() error { return r.recoverSlackRunning(key) })
	}
}

// recoverSlackRunning resumes the interrupted run of a Slack task, posts the outcome of one that
// ended, or queues the task again when its run never began.
func (r *listenRunner) recoverSlackRunning(key string) error {
	runKey := slackRunKey(key)
	e, ok := r.slackEntry(key)
	if !ok || e.Phase != listener.SlackRunning {
		return nil
	}
	dir := filepath.Join(r.servicesDir, e.Service)
	run := r.findSlackRun(dir, e)
	if run == nil {
		return r.updateSlack(key, func(e *listener.SlackEntry) {
			e.Phase, e.QueuedAt, e.Interrupted = listener.SlackQueued, r.now().UTC(), false
		})
	}
	if err := r.updateSlack(key, func(e *listener.SlackEntry) {
		e.RunID, e.RunDir = run.ID, listener.RunDir(e.Service, run.ID)
	}); err != nil {
		return err
	}
	mrCreated := run.MR != nil && run.MR.State == domain.MRCreated
	answer := ""
	if !mrCreated {
		answer = r.runAnswer(runKey, dir, run)
	}
	code, kind := listener.ExitFromRun(run.Status, run.FailureReason, mrCreated || answer != "")
	line := runResult{RunID: run.ID, Status: string(run.Status), ExitCode: code, FailureReason: run.FailureReason, FailureKind: kind}
	resumable := run.Status == domain.RunPending || run.Status == domain.RunRunning || code == listener.ExitCancelled ||
		(e.Interrupted && run.Status != domain.RunCompleted && run.FailureReason != domain.FailureTaskNeedsInput)
	if r.slackApprove() && e.ApprovedBy == "" {
		// Nobody approved this run (SPEC §6, §8): it is never resumed. A plan that stopped after its
		// decision is posted; one cut off before it plans again; any other ending is its outcome.
		switch {
		case slackPlanWaits(run):
			return r.planSlack(key, dir, run)
		case resumable:
			r.logf("%s: its plan %s was cut off before its decision; it plans again", runKey, run.ID)
			return r.updateSlack(key, func(e *listener.SlackEntry) {
				e.Phase, e.QueuedAt, e.Interrupted = listener.SlackQueued, r.now().UTC(), false
			})
		}
		return r.afterSlackRun(key, dir, line)
	}
	if !resumable {
		return r.afterSlackRun(key, dir, line)
	}
	configPath, err := r.configFor(dir)
	if err != nil {
		return r.endSlackBefore(key, listener.ResultFailed, err.Error())
	}
	r.logf("%s: resuming run %s", runKey, run.ID)
	return r.resumeSlack(key, dir, configPath, run.ID)
}

// findSlackRun is the run the task's last call created: the recorded one, else the newest run of
// this message in the service that began after the call was about to start.
func (r *listenRunner) findSlackRun(dir string, e listener.SlackEntry) *domain.Run {
	if e.RunID != "" {
		run, err := persistence.NewStore(filepath.Join(dir, runsBaseDir)).LoadRun(e.RunID)
		if err != nil {
			r.logf("%s: cannot read run %s: %s", slackRunKey(listener.SlackKey(e.Channel, e.TS)), e.RunID, firstLineOf(err.Error()))
			return nil
		}
		return run
	}
	found, _, _ := persistence.LoadRunDirs(filepath.Join(dir, runsBaseDir))
	var best *domain.Run
	for i := range found {
		run := &found[i].Run
		if !slackRunOf(run, e) || run.CreatedAt.Before(e.StartedAt.Add(-time.Second)) {
			continue
		}
		if best == nil || run.CreatedAt.After(best.CreatedAt) {
			best = run
		}
	}
	return best
}
