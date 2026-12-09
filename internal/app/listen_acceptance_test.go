package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/testexec"
)

// The acceptance write step (specs/acceptance/SPEC.md §2.1, §3).

// fakeTestsRepo is the tests' repository as checkAcceptanceTests reads it: the files the diff
// changed and their content at the head.
type fakeTestsRepo struct {
	changed []string
	files   map[string]string
	diffErr error
}

func (f fakeTestsRepo) DiffNumstat(context.Context, string, string, []string) ([]repository.FileChange, error) {
	var out []repository.FileChange
	for _, p := range f.changed {
		out = append(out, repository.FileChange{Path: p, Added: 1})
	}
	return out, f.diffErr
}

func (f fakeTestsRepo) ShowFile(_ context.Context, _, rel string) (string, bool, error) {
	text, ok := f.files[rel]
	return text, ok, nil
}

const fooTests = "pmc-test-module/src/test/java/api_tests/x/FooTests.java"

func testsRepo() fakeTestsRepo {
	files := map[string]string{
		fooTests:   "class FooTests {\n  @Test void createsAttribute() {}\n  @Test void createsAttributeTwice() {}\n}\n",
		".env.dev": "createsAttribute",
	}
	changed := []string{fooTests, "pmc-test-module/src/test/java/api_tests/x/Client.java", ".env.dev"}
	return fakeTestsRepo{changed: changed, files: files}
}

func TestCheckAcceptanceTests(t *testing.T) {
	denied := func(p string) bool { return strings.HasPrefix(filepath.Base(p), ".env") }
	ok := []string{fooTests + "#createsAttribute", " " + fooTests + "#createsAttributeTwice "}
	tests, problem := checkAcceptanceTests(context.Background(), testsRepo(), "base", "head", ok, denied)
	if problem != "" || !slices.Equal(tests, []string{fooTests + "#createsAttribute", fooTests + "#createsAttributeTwice"}) {
		t.Fatalf("a good list: %q, %q", tests, problem)
	}

	for name, c := range map[string]struct {
		list []string
		want string
	}{
		"empty":               {nil, "the list is empty"},
		"not in the diff":     {[]string{"pmc-test-module/src/test/java/api_tests/x/BarTests.java#createsAttribute"}, "is not a file the run changed"},
		"method not in file":  {[]string{fooTests + "#deletesAttribute"}, "the method deletesAttribute is not in"},
		"a prefix is no name": {[]string{fooTests + "#creates"}, "the method creates is not in"},
		"denied":              {[]string{".env.dev#createsAttribute"}, "is on the deny list"},
		"twice":               {[]string{fooTests + "#createsAttribute", fooTests + "#createsAttribute"}, "is listed twice"},
		"no method":           {[]string{fooTests}, "is not <path>#<method>"},
		"a dot segment":       {[]string{"../x/FooTests.java#createsAttribute"}, "plain segments"},
		"unreadable":          {[]string{"pmc-test-module/src/test/java/api_tests/x/Client.java#get"}, "cannot be read at the run's head"},
	} {
		if tests, problem := checkAcceptanceTests(context.Background(), testsRepo(), "base", "head", c.list, denied); tests != nil || !strings.Contains(problem, c.want) {
			t.Errorf("%s: %q, %q, want the problem %q", name, tests, problem, c.want)
		}
	}
	broken := testsRepo()
	broken.diffErr = errors.New("git failed")
	if _, problem := checkAcceptanceTests(context.Background(), broken, "base", "head", ok, denied); !strings.Contains(problem, "diff cannot be read") {
		t.Errorf("a diff that cannot be read: %q", problem)
	}
	long := make([]string, listener.MaxAcceptanceTests+1)
	for i := range long {
		long[i] = fooTests + "#createsAttribute"
	}
	if _, problem := checkAcceptanceTests(context.Background(), testsRepo(), "base", "head", long, denied); !strings.Contains(problem, "at most") {
		t.Errorf("too many: %q", problem)
	}
}

// Go's table for the red-first check: red goes on, green is blocked, anything else failed.
func TestRedFirstOutcome(t *testing.T) {
	for _, c := range []struct {
		exit     int
		timedOut bool
		want     listener.Result
		reason   string
	}{
		{1, false, "", ""},
		{0, false, listener.ResultBlocked, "pass without the change"},
		{2, false, listener.ResultFailed, "exited with 2"},
		{-1, false, listener.ResultFailed, "exited with -1"},
		{1, true, listener.ResultFailed, "ran longer than acceptance.check.timeout (30m0s)"},
		{0, true, listener.ResultFailed, "ran longer than"},
	} {
		got, reason := redFirstOutcome(c.exit, c.timedOut, 30*time.Minute)
		if got != c.want || !strings.Contains(reason, c.reason) || (c.reason == "" && reason != "") {
			t.Errorf("exit %d, timed out %v: %q, %q, want %q with %q", c.exit, c.timedOut, got, reason, c.want, c.reason)
		}
	}
}

// The check runs through sh like test.command, with the tests, an empty environment (the shared one,
// red first) and the ticket, and its exit code is what it returns.
func TestRunAcceptanceCheck_EnvAndExit(t *testing.T) {
	for _, exit := range []int{0, 1, 2} {
		fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{ExitCode: exit, Stdout: "out"}}}
		runner := &testexec.Runner{Executor: fake}
		env := acceptanceCheckEnv([]string{fooTests + "#a", fooTests + "#b"}, "", "PAY-1")
		result, timedOut, err := runAcceptanceCheck(context.Background(), runner, "sh acceptance/check.sh", "/wt", env, time.Minute)
		if err != nil || timedOut || result.ExitCode != exit {
			t.Fatalf("exit %d: %+v, %v, %v", exit, result, timedOut, err)
		}
		call := fake.Calls[0]
		if call.Executable != "sh" || !slices.Equal(call.Args, []string{"-c", "sh acceptance/check.sh"}) || call.WorkingDir != "/wt" {
			t.Errorf("call = %+v", call)
		}
		for _, want := range []string{"ORCH_ACCEPTANCE_TESTS=" + fooTests + "#a," + fooTests + "#b", "ORCH_ACCEPTANCE_ENV=", "ORCH_TICKET=PAY-1"} {
			if !slices.Contains(call.Env, want) {
				t.Errorf("the check's environment lacks %q", want)
			}
		}
	}
}

// blockingExec runs until its context ends.
type blockingExec struct{}

func (blockingExec) Run(ctx context.Context, _ execution.Spec) (execution.ProcessResult, error) {
	<-ctx.Done()
	return execution.ProcessResult{ExitCode: -1}, ctx.Err()
}

func TestRunAcceptanceCheck_Timeout(t *testing.T) {
	_, timedOut, err := runAcceptanceCheck(context.Background(), &testexec.Runner{Executor: blockingExec{}}, "sleep 9", "/wt", nil, 10*time.Millisecond)
	if !timedOut || err == nil {
		t.Errorf("a check past its timeout: timed out %v, err %v", timedOut, err)
	}
	if got, _ := redFirstOutcome(-1, timedOut, 10*time.Millisecond); got != listener.ResultFailed {
		t.Errorf("a timed out red-first check is %q, want failed", got)
	}
	// The listener's stop is not the check's timeout.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, timedOut, _ := runAcceptanceCheck(ctx, &testexec.Runner{Executor: blockingExec{}}, "sleep 9", "/wt", nil, time.Minute); timedOut {
		t.Error("a cancelled check counts as timed out")
	}
}

// Only the acceptance write run's push opens a Draft.
func TestDraftOptions(t *testing.T) {
	run := &domain.Run{}
	if got := draftOptions(run); got != nil {
		t.Errorf("a typed task: %q", got)
	}
	run.Task.Source = &domain.TaskSource{Kind: domain.TaskSourceJira, Key: "PAY-1", Listener: true}
	if got := draftOptions(run); got != nil {
		t.Errorf("the ticket's own run: %q", got)
	}
	run.Task.Source.AcceptanceWrite = &domain.AcceptanceWrite{}
	if got := draftOptions(run); !slices.Equal(got, []string{"merge_request.draft"}) {
		t.Errorf("the write run: %q, want merge_request.draft", got)
	}
}

// The write run's task file carries the operator's instructions into the run's task source.
func TestListenerTask_Acceptance(t *testing.T) {
	in, err := parseListenerTask(listenerTaskJSON(t, func(m map[string]any) {
		m["acceptance"] = map[string]any{"instructions": "Tag the tests."}
	}))
	if err != nil {
		t.Fatal(err)
	}
	src := listenerTaskSource(in)
	if !src.WritesAcceptance() || src.AcceptanceWrite.Instructions != "Tag the tests." {
		t.Errorf("source = %+v", src)
	}
	if listenerTaskSource(listenerTask{Key: "PAY-1"}).WritesAcceptance() {
		t.Error("a ticket's own run is a write run")
	}
	_, err = parseListenerTask(listenerTaskJSON(t, func(m map[string]any) {
		m["acceptance"] = map[string]any{"instructions": strings.Repeat("x", 16<<10+1)}
	}))
	if err == nil || !strings.Contains(err.Error(), "acceptance.instructions") {
		t.Errorf("instructions over 16 KiB: %v", err)
	}
}

// The labels decide: a ticket without one of acceptance.when.labels runs as today.
func TestAcceptanceFor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orchestrator.yaml")
	write := func(s string) {
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("version: 2\n")
	if acceptanceFor(path, []string{"ai-run", "ai-qa"}) != nil {
		t.Error("a service without acceptance")
	}
	write("version: 2\nacceptance:\n  when: {labels: [ai-qa]}\n  project: HnBI/pim/pim-qa\n  check: {command: sh check.sh}\n")
	if acceptanceFor(path, []string{"ai-run", "service:sku-master"}) != nil {
		t.Error("a ticket without the label wants acceptance tests")
	}
	acc := acceptanceFor(path, []string{"ai-run", "ai-qa"})
	if acc == nil || acc.TestsService() != "pim-qa" || !acc.RedFirst {
		t.Errorf("a ticket with the label: %+v", acc)
	}
}

// The tests' slot is held beside the ticket's own, and freed after.
func TestListenSlots_TestsSlot(t *testing.T) {
	r := newSlotRunner(t, 2, &bytes.Buffer{})
	if !r.holdTests("PAY-1", "pim-qa") {
		t.Fatal("the tests' slot is not free")
	}
	if holder, busy := r.holder("PIM-QA"); !busy || holder != "PAY-1" {
		t.Errorf("holder(pim-qa) = %q, %v", holder, busy)
	}
	if r.canStart("pim-qa") || r.holdTests("PAY-2", "pim-qa") {
		t.Error("a second run may start in pim-qa while PAY-1 writes its tests there")
	}
	r.releaseTests("PAY-1")
	if !r.canStart("pim-qa") {
		t.Error("the tests' slot is still taken")
	}
}

// A write run that ends without a push ends the ticket as any run does: the entry finished, an
// attempt counted, the comment and the transition written, and the run not recorded as the
// ticket's (it is the tests' service's). The service's run does not start: ended is true.
func TestAfterWrite_WithoutAPushEndsTheTicket(t *testing.T) {
	fake := newSlotJira(t, "In Progress")
	r := newSlotRunner(t, 1, &bytes.Buffer{})
	r.jira = fake.client()
	running(t, r, "PAY-1", &listener.Acceptance{Project: "HnBI/pim/pim-qa", Service: "pim-qa", Phase: listener.AcceptanceWriting})

	ended, err := r.afterWrite("PAY-1", t.TempDir(), "", acceptanceConfigForTest(), runResult{ExitCode: 1, Error: "the run failed"})
	if err != nil || !ended {
		t.Fatalf("afterWrite = %v, %v, want the ticket ended", ended, err)
	}
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || e.Attempts != 1 || e.RunID != "" {
		t.Errorf("entry = %+v, want finished as failed, one attempt, no run of the ticket's", e)
	}
	if posts := fake.posted(); len(posts) != 2 || !strings.Contains(posts[0], "/PAY-1/comment") {
		t.Errorf("posts = %q, want the comment and the transition", posts)
	}
}

// running puts key in the state as process leaves it when a run of sku-master starts: claimed, then
// running, with acc as its acceptance entry.
func running(t *testing.T, r *listenRunner, key string, acc *listener.Acceptance) {
	t.Helper()
	claimed(t, r, key, listener.Entry{Status: "In Progress", Phase: listener.PhaseClaimed})
	if err := r.update(key, func(e *listener.Entry) {
		e.Service, e.Acceptance = "sku-master", acc
		e.Phase, e.StartedAt = listener.PhaseRunning, time.Now().UTC()
	}); err != nil {
		t.Fatal(err)
	}
}

func acceptanceConfigForTest() config.AcceptanceConfig {
	return config.AcceptanceConfig{Labels: []string{"ai-qa"}, Project: "HnBI/pim/pim-qa", CheckCommand: "sh check.sh",
		CheckTimeout: time.Minute, RedFirst: true, MaxFixes: 2}
}

// A write run that opened its merge request but left no worktree to check its tests in ends the
// ticket failed with Go's reason: the tests' Draft is never taken as the ticket's merge request, so
// no pipeline watch starts on it and no review threads are read from it (SPEC §11).
func TestAfterWriteRun_AMergeRequestWithoutAWorktreeFails(t *testing.T) {
	fake := newSlotJira(t, "In Progress")
	r := newSlotRunner(t, 1, &bytes.Buffer{})
	r.jira = fake.client()
	r.lc.Pipeline = &config.ListenerPipeline{MaxFixes: 2, Timeout: 2 * time.Hour}
	p := &fakePipelines{mr: domain.MergeRequest{State: domain.MRStateOpened}}
	r.pipelines, r.gitlabBase = p, "https://gitlab.example.com"
	running(t, r, "PAY-1", &listener.Acceptance{Project: "HnBI/pim/pim-qa", Service: "pim-qa", Phase: listener.AcceptanceWriting})

	run := &domain.Run{ID: watchRun, Status: domain.RunCompleted, Commit: strings.Repeat("a", 40),
		MR: &domain.RunMR{State: domain.MRCreated, IID: 3, URL: "https://gitlab.example.com/HnBI/pim/pim-qa/-/merge_requests/3"}}
	ended, err := r.afterWriteRun("PAY-1", t.TempDir(), "", acceptanceConfigForTest(), runResult{RunID: watchRun}, run)
	if err != nil || !ended {
		t.Fatalf("afterWriteRun = %v, %v, want the ticket ended", ended, err)
	}
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || e.Attempts != 1 || e.Pipeline != nil || e.Review != nil ||
		e.RunID != "" || e.Acceptance == nil || e.Acceptance.Tests != nil {
		t.Errorf("entry = %+v, want finished as failed, nothing watched, no tests recorded", e)
	}
	if p.calls != 0 {
		t.Errorf("GitLab was asked for the merge request %d time(s)", p.calls)
	}
	posts := fake.posted()
	if len(posts) != 2 || !strings.Contains(posts[0], "left no branch and commit to check its tests at") ||
		!strings.Contains(posts[1], `{"transition":{"id":"22"}}`) {
		t.Errorf("posts = %q, want Go's reason and the failed transition", posts)
	}
}

func TestContainsWord(t *testing.T) {
	for _, c := range []struct {
		text, word string
		want       bool
	}{
		{"void createsAttribute() {}", "createsAttribute", true},
		{"createsAttribute", "createsAttribute", true},
		{"createsAttributeTwice() createsAttribute_x", "createsAttribute", false},
		{"xcreatesAttribute createsAttribute(", "createsAttribute", true},
		{"def test_create():", "test_create", true},
		{"anything", "", false},
	} {
		if got := containsWord(c.text, c.word); got != c.want {
			t.Errorf("containsWord(%q, %q) = %v, want %v", c.text, c.word, got, c.want)
		}
	}
}

// seenRun is what the fake run saw when the listener called it: its directory, its configuration,
// its task and the ticket's entry at that moment.
type seenRun struct {
	dir, configPath string
	task            listenerTask
	entry           listener.Entry
}

// acceptanceEnv is a listener with PMC-1 claimed for sku-master (g/pim/sku-master), whose
// configuration wants the ticket's acceptance tests in g/qa/pim-qa for the label ai-qa; both are
// bare repositories on disk, each service's configuration is under listener.configs_dir. The ticket
// has the labels given besides ai-run. Every run the listener makes fails at once and is recorded.
type acceptanceEnv struct {
	r       *listenRunner
	jira    *epicJira
	calls   []seenRun
	configs string
	out     *bytes.Buffer
}

func newAcceptanceEnv(t *testing.T, labels ...string) *acceptanceEnv {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	root := t.TempDir()
	planRemote(t, root, "g/pim/sku-master")
	planRemote(t, root, "g/qa/pim-qa")
	env := &acceptanceEnv{out: &bytes.Buffer{}, configs: t.TempDir()}
	r := newSlotRunner(t, 1, env.out)
	env.r = r
	env.jira = newEpicJira(t, "In Progress", labels...)
	env.jira.issueType = "Task"
	r.jira, r.bot = env.jira.client(), "bot-1"
	r.lc.Labels = config.ListenerLabels{ServicePrefix: "service:", ProjectPrefix: "gitlab:", Restart: "ai-restart"}
	r.lc.Pipeline = &config.ListenerPipeline{MaxFixes: 2, Timeout: 2 * time.Hour}
	r.lc.ConfigsDir = env.configs
	r.cfg = config.Config{Jira: &config.JiraConfig{MaxBytes: 1 << 16}, Listener: r.lc,
		GitLab: &config.GitLabConfig{BaseURL: "https://gitlab.example", APITokenEnv: "GITLAB_API_TOKEN", AllowedGroups: []string{"g"}}}
	ckWrite(t, filepath.Join(env.configs, "sku-master", "orchestrator.yaml"),
		"version: 2\nacceptance:\n  when: {labels: [ai-qa]}\n  project: g/qa/pim-qa\n  check: {command: sh check.sh}\n")
	ckWrite(t, filepath.Join(env.configs, "pim-qa", "orchestrator.yaml"), "version: 2\n")
	r.checkout = ckCheckout(t, root)
	r.tasksDir = filepath.Join(t.TempDir(), "tasks")
	r.runTaskFn = func(_ context.Context, dir, configPath string, task *listenerTask, _ io.Writer) error {
		env.calls = append(env.calls, seenRun{dir: dir, configPath: configPath, task: *task, entry: r.entryOf(task.Key)})
		return errors.New("the provider failed")
	}
	claimed(t, r, "PMC-1", listener.Entry{Status: "In Progress", Phase: listener.PhaseClaimed})
	return env
}

// process takes PMC-1 through the listener's cycle as dispatch starts it, for sku-master.
func (env *acceptanceEnv) process(t *testing.T) {
	t.Helper()
	h := domain.TicketHead{Key: "PMC-1", Type: "Task", Status: "In Progress", Reporter: "rep-1", Labels: env.jira.labelsNow()}
	if err := env.r.process(h, listener.Entry{}, "sku-master"); err != nil {
		t.Fatalf("process: %v\n%s", err, env.out.String())
	}
}

// A ticket with the label gets its write run first, in the tests' service: its clone, its
// configuration and its task with the acceptance part, with Entry.Acceptance written before the run
// starts. The write run ending without a push ends the ticket, and the service's run never starts.
func TestProcess_TheWriteRunComesFirstInTheTestsService(t *testing.T) {
	env := newAcceptanceEnv(t, "ai-qa", "gitlab:g/pim/sku-master")
	env.process(t)

	if len(env.calls) != 1 {
		t.Fatalf("%d run(s), want the write run alone\n%s", len(env.calls), env.out.String())
	}
	c := env.calls[0]
	if want := filepath.Join(env.r.checkout.servicesDir, "pim-qa"); c.dir != want {
		t.Errorf("the write run ran in %s, want the tests' clone %s", c.dir, want)
	}
	if want := filepath.Join(env.configs, "pim-qa", "orchestrator.yaml"); c.configPath != want {
		t.Errorf("the write run's configuration is %s, want the tests' %s", c.configPath, want)
	}
	if c.task.Acceptance == nil || c.task.Key != "PMC-1" {
		t.Errorf("the write run's task = %+v", c.task)
	}
	if a := c.entry.Acceptance; a == nil || a.Project != "g/qa/pim-qa" || a.Service != "pim-qa" || a.Phase != listener.AcceptanceWriting ||
		c.entry.Phase != listener.PhaseRunning || c.entry.Service != "sku-master" {
		t.Errorf("the entry as the write run started: %+v, acceptance %+v", c.entry, c.entry.Acceptance)
	}
	if _, err := os.Stat(filepath.Join(env.r.tasksDir, "PMC-1.1.acceptance.json")); err != nil {
		t.Errorf("the write run's task file: %v", err)
	}
	e := env.r.entryOf("PMC-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || e.Attempts != 1 || e.RunID != "" {
		t.Errorf("entry = %+v, want finished as failed with one attempt", e)
	}
	if !env.r.canStart("pim-qa") {
		t.Error("the tests' slot is still held")
	}
	if comments := env.jira.commentBodies(); len(comments) != 1 {
		t.Errorf("comments = %q, want the outcome's one", comments)
	}
}

// A ticket without the label runs as today: one run, in its service, with its own task.
func TestProcess_WithoutTheLabelRunsAsToday(t *testing.T) {
	env := newAcceptanceEnv(t, "gitlab:g/pim/sku-master")
	env.process(t)

	if len(env.calls) != 1 {
		t.Fatalf("%d run(s), want the ticket's own\n%s", len(env.calls), env.out.String())
	}
	c := env.calls[0]
	if want := filepath.Join(env.r.checkout.servicesDir, "sku-master"); c.dir != want || c.task.Acceptance != nil || c.entry.Acceptance != nil {
		t.Errorf("the run: dir %s (want %s), task acceptance %+v, entry acceptance %+v", c.dir, want, c.task.Acceptance, c.entry.Acceptance)
	}
	if _, err := os.Stat(filepath.Join(env.r.checkout.servicesDir, "pim-qa")); !os.IsNotExist(err) {
		t.Errorf("the tests' repository was cloned for a ticket without the label: %v", err)
	}
}

// An acceptance label with a stage-set label is blocked before any run: a stage set may leave out the
// push the write step and the service's run each end in.
func TestProcess_AnAcceptanceLabelWithAStagesLabelIsBlocked(t *testing.T) {
	env := newAcceptanceEnv(t, "ai-qa", "ai-review-only", "gitlab:g/pim/sku-master")
	env.r.lc.Labels.Stages = map[string][]string{"ai-review-only": {"review"}}
	env.process(t)

	if len(env.calls) != 0 {
		t.Fatalf("%d run(s) started\n%s", len(env.calls), env.out.String())
	}
	if e := env.r.entryOf("PMC-1"); e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultBlocked ||
		!strings.Contains(e.Reason, "cannot be combined") {
		t.Errorf("entry = %+v, want blocked", e)
	}
}

// With a run in progress in the tests' service, the ticket goes back to the queue: no run starts, no
// attempt is counted and no acceptance entry is written.
func TestProcess_ABusyTestsServiceSendsTheTicketBack(t *testing.T) {
	env := newAcceptanceEnv(t, "ai-qa", "gitlab:g/pim/sku-master")
	if !env.r.holdTests("PMC-9", "pim-qa") {
		t.Fatal("pim-qa is not free")
	}
	env.process(t)

	if len(env.calls) != 0 {
		t.Fatalf("%d run(s) started while pim-qa was busy", len(env.calls))
	}
	e := env.r.entryOf("PMC-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultRetry || e.Attempts != 0 || e.Retries != 1 || e.Acceptance != nil {
		t.Errorf("entry = %+v, want back in the queue", e)
	}
	if holder, _ := env.r.holder("pim-qa"); holder != "PMC-9" {
		t.Errorf("pim-qa is held by %q, want PMC-9", holder)
	}
	if comments := env.jira.commentBodies(); len(comments) != 0 {
		t.Errorf("comments = %q, want none", comments)
	}
}

// Tests that pass without the change block the ticket, with the tests named and no output.
func TestEndWrite_RedFirstBlocked(t *testing.T) {
	fake := newSlotJira(t, "In Progress")
	r := newSlotRunner(t, 1, &bytes.Buffer{})
	r.jira = fake.client()
	running(t, r, "PAY-1", nil)
	_, reason := redFirstOutcome(0, false, time.Minute)
	body := listener.AcceptanceRedFirst(jira.Escape, "PAY-1-core-qa", []string{fooTests + "#createsAttribute"})
	if err := r.endWriteBody("PAY-1", runResult{}, nil, listener.ResultBlocked, reason, body); err != nil {
		t.Fatal(err)
	}
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultBlocked || e.Attempts != 1 {
		t.Errorf("entry = %+v", e)
	}
	posts := fake.posted()
	if len(posts) != 2 || !strings.Contains(posts[0], "pass without the change") || !strings.Contains(posts[0], "FooTests.java#createsAttribute") ||
		!strings.Contains(posts[1], `{"transition":{"id":"21"}}`) {
		t.Errorf("posts = %q, want the red-first comment and the blocked transition", posts)
	}
}
