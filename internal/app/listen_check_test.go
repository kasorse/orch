package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/testexec"
)

// The service's run with the tests' diff and the check after the green pipeline
// (specs/acceptance/SPEC.md §2.2, §2.3).

const checkOutputLine = "the check's own output: Tests run: 1, Failures: 1"

// checkSeen is what the check was asked to run.
type checkSeen struct {
	key       string
	envBranch string
	a         listener.Acceptance
	acc       config.AcceptanceConfig
}

// checkRunner is watchRunner with PAY-1's acceptance tests written and to be checked, billing's
// configuration with an acceptance section, its merge request from PAY-1-srp-attributes with a green
// pipeline, and the check standing in with result; seen gets what each check was asked.
func checkRunner(t *testing.T, out *bytes.Buffer, result checkRun) (*listenRunner, *slotJira, *fakePipelines, *[]checkSeen) {
	t.Helper()
	r, fake, p := watchRunner(t, out)
	r.osExec = execution.NewOSProcessExecutor()
	configs := t.TempDir()
	r.lc.ConfigsDir = configs
	ckWrite(t, filepath.Join(configs, "billing", "orchestrator.yaml"),
		"version: 2\nacceptance:\n  when: {labels: [ai-qa]}\n  project: acme/pim-qa\n  check: {command: sh check.sh, timeout: 5m}\n")
	runDir := persistence.NewStore(filepath.Join(r.servicesDir, "billing", runsBaseDir)).RunDir(watchRun)
	if err := os.MkdirAll(filepath.Join(runDir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.update("PAY-1", func(e *listener.Entry) {
		e.Acceptance = &listener.Acceptance{Project: "acme/pim-qa", Service: "pim-qa", Branch: "PAY-1-core-qa",
			SHA: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), MRIID: 3,
			Tests: []string{fooTests + "#createsAttribute"}, Phase: listener.AcceptanceChecking}
	}); err != nil {
		t.Fatal(err)
	}
	seen := &[]checkSeen{}
	r.checkFn = func(key string, a listener.Acceptance, envBranch string, acc config.AcceptanceConfig) checkRun {
		*seen = append(*seen, checkSeen{key: key, envBranch: envBranch, a: a, acc: acc})
		return result
	}
	p.mr = domain.MergeRequest{State: domain.MRStateOpened, SourceBranch: "PAY-1-srp-attributes", Pipeline: &domain.Pipeline{ID: 61, Status: "success"}}
	return r, fake, p, seen
}

// pass runs one watch pass and waits for the check it started.
func pass(t *testing.T, r *listenRunner) {
	t.Helper()
	if err := r.watchPass(); err != nil {
		t.Fatal(err)
	}
	r.wg.Wait()
}

// ran is a check that ran to its end with exit.
func ran(exit int) checkRun {
	return checkRun{ran: true, result: domain.TestResult{ExitCode: exit, Stdout: checkOutputLine + "\n", Stderr: "warn\n"}}
}

// Green: the check runs against the merge request's source branch, in a slot of the tests' service,
// and the ticket ends done with both merge requests and the tests in the comment, never the output.
func TestCheck_GreenEndsDoneWithBothMergeRequests(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, seen := checkRunner(t, &out, ran(0))
	pass(t, r)

	if len(*seen) != 1 {
		t.Fatalf("%d check(s)\n%s", len(*seen), out.String())
	}
	s := (*seen)[0]
	if s.key != "PAY-1" || s.envBranch != "PAY-1-srp-attributes" || s.a.SHA != strings.Repeat("a", 40) ||
		s.acc.CheckCommand != "sh check.sh" || s.acc.CheckTimeout != 5*time.Minute {
		t.Errorf("the check was asked %+v", s)
	}
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultDone || e.Acceptance == nil {
		t.Fatalf("entry = %+v", e)
	}
	posts := fake.posted()
	if len(posts) != 2 {
		t.Fatalf("posts = %q, want the waiting comment and the final one", posts)
	}
	wants := []string{
		"the acceptance tests pass against its deployed branch",
		"[!3|https://gitlab.example.com/acme/pim-qa/-/merge_requests/3]",
		"[!7|https://gitlab.example.com/acme/billing/-/merge_requests/7]",
		"stays a Draft",
		"FooTests.java#createsAttribute",
	}
	for _, want := range wants {
		if !strings.Contains(posts[1], want) {
			t.Errorf("the final comment lacks %q: %s", want, posts[1])
		}
	}
	if strings.Contains(posts[1], "Failures") {
		t.Errorf("the check's output reached the comment: %s", posts[1])
	}
	var status ListenStatus
	r.onStatus = func(st ListenStatus) { status = st }
	r.publish()
	if status.Outcomes["done"] != 1 || len(status.Checking) != 0 || len(status.Running) != 0 {
		t.Errorf("status = %+v, want one done, counted once", status)
	}
	log, err := os.ReadFile(persistence.NewStore(filepath.Join(r.servicesDir, "billing", runsBaseDir)).CallLogPath(watchRun, checkLog, "stdout"))
	if err != nil || !strings.Contains(string(log), checkOutputLine) || !strings.Contains(string(log), "--- acceptance check at ") {
		t.Errorf("the check's output in the ticket's run: %q, %v", log, err)
	}
}

// Red without a fix left: blocked, the tests and the deployed branch named, no output (the fix run
// while acceptance.max_fixes lasts: listen_acceptance_fix_test.go).
func TestCheck_RedBlocksWithTheTestsNamed(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, _ := checkRunner(t, &out, ran(1))
	ckWrite(t, filepath.Join(r.lc.ConfigsDir, "billing", "orchestrator.yaml"),
		"version: 2\nacceptance:\n  when: {labels: [ai-qa]}\n  project: acme/pim-qa\n  check: {command: sh check.sh, timeout: 5m}\n  max_fixes: 0\n")
	pass(t, r)
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultBlocked {
		t.Fatalf("entry = %+v", e)
	}
	posts := fake.posted()
	if len(posts) != 3 || !strings.Contains(posts[1], `failed against the deployed branch PAY\\-1\\-srp\\-attributes`) ||
		!strings.Contains(posts[1], "FooTests.java#createsAttribute") || strings.Contains(posts[1], "Failures") ||
		!strings.Contains(posts[2], `{"transition":{"id":"21"}}`) {
		t.Errorf("posts = %q, want the red comment and the blocked transition", posts)
	}
}

// Report: failed with Go's reason, for an exit the table does not know, a timeout and a check that
// could not run; no output in the comment.
func TestCheck_ReportFails(t *testing.T) {
	type reportCase struct {
		name   string
		result checkRun
		want   string
	}
	cases := []reportCase{
		{name: "exit 2", result: ran(2), want: "exited with 2, which is neither passed (0) nor failed tests (1)"},
		{name: "timed out", result: checkRun{ran: true, timedOut: true, result: domain.TestResult{ExitCode: -1}}, want: "ran longer than acceptance.check.timeout (5m0s)"},
		{name: "no run", result: checkRun{problem: "cannot run: its worktree of the tests cannot be made"}, want: "the acceptance check cannot run: its worktree"},
	}
	for _, c := range cases {
		name := c.name
		var out bytes.Buffer
		r, fake, _, _ := checkRunner(t, &out, c.result)
		pass(t, r)
		e := r.entryOf("PAY-1")
		if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || !strings.Contains(e.Reason, c.want) {
			t.Errorf("%s: entry = %+v", name, e)
		}
		posts := fake.posted()
		if len(posts) != 3 || !strings.Contains(posts[1], "could not judge the change") || !strings.Contains(posts[1], c.want) ||
			strings.Contains(posts[1], "Failures") || !strings.Contains(posts[2], `{"transition":{"id":"22"}}`) {
			t.Errorf("%s: posts = %q", name, posts)
		}
	}
}

// A pipeline that is report ends the ticket as today: no check. So does a service whose acceptance
// section was taken out, done without it (SPEC §5).
func TestCheck_SkippedWithoutAGreenPipelineOrTheSection(t *testing.T) {
	var out bytes.Buffer
	r, _, p, seen := checkRunner(t, &out, ran(0))
	p.mr.Pipeline = &domain.Pipeline{ID: 61, Status: "something_new"}
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(*seen) != 0 || e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed {
		t.Errorf("a report pipeline: %d check(s), entry %+v", len(*seen), e)
	}

	r, fake, _, seen := checkRunner(t, &out, ran(1))
	ckWrite(t, filepath.Join(r.lc.ConfigsDir, "billing", "orchestrator.yaml"), "version: 2\n")
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(*seen) != 0 || e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultDone {
		t.Errorf("without the section: %d check(s), entry %+v", len(*seen), e)
	}
	if posts := fake.posted(); len(posts) != 2 || strings.Contains(posts[1], "acceptance") {
		t.Errorf("without the section: posts = %q", posts)
	}
}

// Green only by the verdict's table (canceled, skipped): the branch may not be deployed, so the tests
// are not run and the ticket fails with the pipeline's status as the reason.
func TestCheck_NotRunWithoutASuccessfulPipeline(t *testing.T) {
	for _, status := range []string{"canceled", "skipped"} {
		var out bytes.Buffer
		r, fake, p, seen := checkRunner(t, &out, ran(0))
		p.mr.Pipeline = &domain.Pipeline{ID: 61, Status: status}
		pass(t, r)
		e := r.entryOf("PAY-1")
		if len(*seen) != 0 || e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed ||
			!strings.Contains(e.Reason, "the pipeline did not succeed") || !strings.Contains(e.Reason, status) {
			t.Errorf("%s: %d check(s), entry %+v", status, len(*seen), e)
		}
		if posts := fake.posted(); len(posts) != 3 || !strings.Contains(posts[1], "did not succeed") {
			t.Errorf("%s: posts = %q", status, posts)
		}
	}
}

// A manual pipeline (the jobs left are manual: a branch environment's on_stop, PMC-1522's
// delete:dev:branch) ran its deployment: the tests are checked against it.
func TestCheck_RunAfterAManualPipeline(t *testing.T) {
	var out bytes.Buffer
	r, _, p, seen := checkRunner(t, &out, ran(0))
	p.mr.Pipeline = &domain.Pipeline{ID: 61, Status: "manual"}
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(*seen) != 1 || e.Outcome != listener.ResultDone {
		t.Errorf("%d check(s), entry %+v", len(*seen), e)
	}
}

// The check holds a slot of the tests' service: while it runs the ticket is checking, in Running and
// Checking; with the tests' service busy it waits, still watching.
func TestCheck_HoldsTheTestsSlot(t *testing.T) {
	var out bytes.Buffer
	r, _, _, seen := checkRunner(t, &out, ran(0))
	if !r.holdTests("PAY-9", "pim-qa") {
		t.Fatal("pim-qa is not free")
	}
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(*seen) != 0 || e.Phase != listener.PhaseWatching {
		t.Fatalf("with pim-qa busy: %d check(s), entry %+v", len(*seen), e)
	}
	r.releaseTests("PAY-9")

	var during ListenStatus
	canStartTests := true
	r.checkFn = func(string, listener.Acceptance, string, config.AcceptanceConfig) checkRun {
		r.onStatus = func(st ListenStatus) { during = st }
		r.publish()
		r.onStatus = nil
		canStartTests = r.canStart("pim-qa")
		return ran(0)
	}
	pass(t, r)
	if !slices.Equal(during.Checking, []string{"PAY-1"}) || !slices.Equal(during.Running, []string{"PAY-1"}) || len(during.Watching) != 0 {
		t.Errorf("status during the check = %+v", during)
	}
	if canStartTests {
		t.Error("a run could start in pim-qa during the check")
	}
}

// A source branch that is not a plain value never reaches the check's environment.
func TestCheck_ValuesAreCheckedByPattern(t *testing.T) {
	var out bytes.Buffer
	r, fake, p, seen := checkRunner(t, &out, ran(0))
	p.mr.SourceBranch = "x y"
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(*seen) != 0 || e.Outcome != listener.ResultFailed || !strings.Contains(e.Reason, "not a plain branch name") {
		t.Errorf("%d check(s), entry %+v, posts %q", len(*seen), e, fake.posted())
	}
	for _, c := range []struct {
		key, branch string
		tests       []string
		want        string
	}{
		{"PAY-1", "PAY-1-srp-attributes", []string{fooTests + "#a"}, ""},
		{"PAY-1", "", []string{fooTests + "#a"}, "branch"},
		{"PAY-1", "a,b", []string{fooTests + "#a"}, "branch"},
		{"PAY-1", "main", nil, "no test"},
		{"PAY-1", "main", []string{"x#a b"}, "is not <path>#<method>"},
		{"pay 1", "main", []string{fooTests + "#a"}, "issue key"},
	} {
		if got := checkValuesProblem(c.key, c.branch, c.tests); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("checkValuesProblem(%q, %q, %q) = %q, want %q", c.key, c.branch, c.tests, got, c.want)
		}
	}
}

// The check's environment: the tests joined by ",", the deployed branch and the ticket.
func TestCheck_Environment(t *testing.T) {
	fake := &execution.FakeProcessExecutor{Results: []execution.ProcessResult{{ExitCode: 1}}}
	env := acceptanceCheckEnv([]string{fooTests + "#a", fooTests + "#b"}, "PAY-1-srp-attributes", "PAY-1")
	if _, _, err := runAcceptanceCheck(context.Background(), &testexec.Runner{Executor: fake}, "sh check.sh", "/wt", env, time.Minute); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ORCH_ACCEPTANCE_TESTS=" + fooTests + "#a," + fooTests + "#b", "ORCH_ACCEPTANCE_ENV=PAY-1-srp-attributes", "ORCH_TICKET=PAY-1"} {
		if !slices.Contains(fake.Calls[0].Env, want) {
			t.Errorf("the check's environment lacks %q", want)
		}
	}
}

// A check the listener's stop cut off decides nothing; on restart the ticket waits for its green
// pipeline again and the check runs again. An outcome whose writes began is written, not decided again.
func TestCheck_CutOffAndRecovered(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, seen := checkRunner(t, &out, checkRun{cut: true})
	pass(t, r)
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseChecking || e.Outcome != "" || len(fake.posted()) != 1 {
		t.Fatalf("a cut check: entry %+v, posts %q", e, fake.posted())
	}
	if err := r.update("PAY-1", func(e *listener.Entry) { e.Outcome, e.Reason = listener.ResultBlocked, "x" }); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverEntry("PAY-1"); err != nil {
		t.Fatal(err)
	}
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseWatching || e.Outcome != "" {
		t.Fatalf("recovered: %+v", e)
	}
	r.checkFn = func(key string, a listener.Acceptance, envBranch string, acc config.AcceptanceConfig) checkRun {
		*seen = append(*seen, checkSeen{key: key})
		return ran(0)
	}
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(*seen) != 2 || e.Outcome != listener.ResultDone {
		t.Fatalf("checked again: %d check(s), entry %+v", len(*seen), e)
	}

	// Decided, its comment begun: the outcome stays, and only what is left is written.
	r, fake, _, seen = checkRunner(t, &out, ran(0))
	if err := r.update("PAY-1", func(e *listener.Entry) {
		e.Phase, e.Outcome, e.Reason = listener.PhaseChecking, listener.ResultBlocked, "the acceptance tests failed against the deployed branch"
		e.Writes.Comment = listener.Write{State: listener.WriteIntent}
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverEntry("PAY-1"); err != nil {
		t.Fatal(err)
	}
	pass(t, r)
	posts := fake.posted()
	if e := r.entryOf("PAY-1"); len(*seen) != 0 || e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultBlocked ||
		len(posts) != 2 || !strings.Contains(posts[1], "/transitions") {
		t.Errorf("what is left: %d check(s), entry %+v, posts %q", len(*seen), e, posts)
	}

	// Decided red, its comment failed and cleared, its transition begun: the comment written after the
	// restart is the acceptance one with the tests, not the pipeline's.
	r, fake, _, seen = checkRunner(t, &out, ran(0))
	if err := r.update("PAY-1", func(e *listener.Entry) {
		e.Phase, e.Outcome, e.Reason = listener.PhaseChecking, listener.ResultBlocked, acceptanceRedReason
		e.Writes.Transition = listener.Write{State: listener.WriteIntent}
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverEntry("PAY-1"); err != nil {
		t.Fatal(err)
	}
	pass(t, r)
	posts = fake.posted()
	if len(*seen) != 0 || len(posts) < 2 || !strings.Contains(posts[1], "The acceptance tests failed against the deployed branch") ||
		!strings.Contains(posts[1], "createsAttribute") || strings.Contains(posts[1], "pipeline") {
		t.Errorf("the comment after the restart: %d check(s), posts %q", len(*seen), posts)
	}
}

// fakeDiffRepo is the tests' clone as acceptanceDiff reads it.
type fakeDiffRepo struct {
	names    []string
	diff     string
	excluded []string
}

func (f *fakeDiffRepo) DiffNames(context.Context, string, string) ([]string, error) {
	return f.names, nil
}

func (f *fakeDiffRepo) DiffCommits(_ context.Context, _, _ string, exclude []string) (string, error) {
	f.excluded = exclude
	return f.diff, nil
}

// The tests' diff: a denied file by name only, the rest as git gives it, cut at its end to the bound.
func TestAcceptanceDiff(t *testing.T) {
	denied := func(p string) bool { return strings.HasPrefix(filepath.Base(p), ".env") }
	repo := &fakeDiffRepo{names: []string{fooTests, ".env.dev"}, diff: "+++ b/" + fooTests + "\n+  @Test void createsAttribute() {}\n"}
	got, err := acceptanceDiff(context.Background(), repo, "b", "a", denied, 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(repo.excluded, []string{".env.dev"}) || !strings.HasPrefix(got, `Withheld (on the deny list): ".env.dev"`) ||
		!strings.Contains(got, "void createsAttribute()") {
		t.Errorf("diff = %q, excluded %q", got, repo.excluded)
	}

	repo.diff = strings.Repeat("+ a line of a long test, with é in it .............................................\n", 1000)
	got, err = acceptanceDiff(context.Background(), repo, "b", "a", denied, 16<<10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > 16<<10 || !utf8.ValidString(got) || !strings.Contains(got, "[The diff is cut here: ") || !strings.HasPrefix(got, "Withheld") {
		t.Errorf("a long diff: %d bytes, ends %q", len(got), got[max(0, len(got)-200):])
	}
}

// The service's run's task carries the tests' diff beside the ticket, never in its description (what
// the decision reads), and the run's task source has it.
func TestServiceTask_CarriesTheTestsDiff(t *testing.T) {
	r := newSlotRunner(t, 1, &bytes.Buffer{})
	r.tasksDir = t.TempDir()
	tests := &domain.AcceptanceTests{Project: "g/qa/pim-qa", Branch: "PMC-1-core-qa", Diff: "+++ b/FooTests.java\n+ void createsAttribute() {}\n"}
	ticket := domain.Ticket{Key: "PMC-1", URL: "https://jira.example/browse/PMC-1", FetchedAt: time.Now()}
	task, err := r.writeTaskWith(ticket, "Add the attribute.", 1, nil, nil, tests)
	if err != nil {
		t.Fatal(err)
	}
	read, err := readListenerTask(filepath.Join(r.tasksDir, "PMC-1.1.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []listenerTask{task, read} {
		if in.Description != "Add the attribute." || in.AcceptanceTests == nil || *in.AcceptanceTests != *tests || in.Acceptance != nil {
			t.Errorf("task = %+v", in)
		}
		src := listenerTaskSource(in)
		if got := src.AcceptanceTestsOf(); got == nil || got.Diff != tests.Diff || src.WritesAcceptance() {
			t.Errorf("source = %+v", src)
		}
	}
	for name, c := range map[string]struct {
		mutate func(m map[string]any)
		want   string
	}{
		"with the write run's part": {func(m map[string]any) {
			m["acceptance"] = map[string]any{}
			m["acceptance_tests"] = map[string]any{"project": "g/qa/pim-qa", "branch": "b", "diff": ""}
		}, "do not go together"},
		"a bad branch": {func(m map[string]any) {
			m["acceptance_tests"] = map[string]any{"project": "g/qa/pim-qa", "branch": "a b", "diff": ""}
		}, "acceptance_tests.branch"},
		"a diff too long": {func(m map[string]any) {
			m["acceptance_tests"] = map[string]any{"project": "g/qa/pim-qa", "branch": "b", "diff": strings.Repeat("x", domain.MaxAcceptanceDiff+1)}
		}, "acceptance_tests.diff"},
	} {
		if _, err := parseListenerTask(listenerTaskJSON(t, c.mutate)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// Without the tests' commits recorded the service's run is not given them.
func TestAcceptanceTestsPart_NeedsTheCommits(t *testing.T) {
	r := newSlotRunner(t, 1, &bytes.Buffer{})
	running(t, r, "PAY-1", &listener.Acceptance{Project: "g/qa/pim-qa", Service: "pim-qa", Branch: "PAY-1-core-qa",
		SHA: strings.Repeat("a", 40), Tests: []string{fooTests + "#a"}, Phase: listener.AcceptanceChecking})
	if part, problem := r.acceptanceTestsPart("PAY-1", ""); part != nil || !strings.Contains(problem, "not recorded") {
		t.Errorf("without a base: %+v, %q", part, problem)
	}
}
