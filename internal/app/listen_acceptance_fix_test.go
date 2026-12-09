package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
)

// The acceptance fix run, restart, retry and ai-restart (specs/acceptance/SPEC.md §4, §5, Q2, Q4).

// seenFix is what an acceptance fix run (or the write step's update) was started with, and the
// ticket's entry at that moment.
type seenFix struct {
	dir, configPath string
	req             reviseRequest
	entry           listener.Entry
}

// fixRecorder makes every revise run the listener starts fail at once, recorded in seen.
func fixRecorder(r *listenRunner, seen *[]seenFix, key string) {
	r.reviseFn = func(_ context.Context, dir, configPath string, req *reviseRequest, _ io.Writer) error {
		*seen = append(*seen, seenFix{dir: dir, configPath: configPath, req: *req, entry: r.entryOf(key)})
		return errors.New("the provider failed")
	}
}

// A red check with fixes left makes a fix run due, which the loop's next pass starts: a revise update
// of the service's merge request in the service's slot, with Go's requirement and the check's output
// as evidence. It counts in acceptance.max_fixes only, and the pipeline it checked is not taken for
// the fix's.
func TestAcceptanceFix_ARedCheckStartsAFixRun(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, _ := checkRunner(t, &out, ran(1))
	var seen []seenFix
	fixRecorder(r, &seen, "PAY-1")
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(seen) != 0 || e.Phase != listener.PhaseWatching || e.Pipeline.Judged != 61 ||
		e.Acceptance.Fixes != 1 || !e.Acceptance.Fixing || r.inSlot("PAY-1") {
		t.Fatalf("after the red check: %d fix run(s), entry %+v, acceptance %+v", len(seen), e, e.Acceptance)
	}
	pass(t, r)

	if len(seen) != 1 {
		t.Fatalf("%d fix run(s)\n%s", len(seen), out.String())
	}
	f := seen[0]
	if f.dir != filepath.Join(r.servicesDir, "billing") || f.req.Target != "https://gitlab.example.com/acme/billing/-/merge_requests/7" || f.req.review {
		t.Errorf("the fix run: dir %s, request %+v", f.dir, f.req)
	}
	for _, want := range []string{"failed against the deployed branch: " + fooTests + "#createsAttribute.", "The tests are not yours to change.", "change nothing and explain why"} {
		if !strings.Contains(f.req.Requirement, want) {
			t.Errorf("the requirement lacks %q: %s", want, f.req.Requirement)
		}
	}
	if len(f.req.Criteria) != 2 || len(f.req.Evidence) == 0 || !strings.Contains(f.req.Evidence[0].Text, checkOutputLine) {
		t.Errorf("criteria %q, evidence %+v", f.req.Criteria, f.req.Evidence)
	}
	e := f.entry
	if e.Phase != listener.PhaseRunning || e.Attempts != 1 || e.Pipeline.Fixes != 0 || e.Pipeline.Judged != 61 ||
		e.Acceptance.Fixes != 1 || !e.Acceptance.Fixing || e.RunID != "" {
		t.Errorf("the entry as the fix started: %+v, acceptance %+v, pipeline %+v", e, e.Acceptance, e.Pipeline)
	}
	// The run failed: the ticket fails, its tests named nowhere in Jira's comment but Go's reason.
	e = r.entryOf("PAY-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || e.Attempts != 1 || e.Acceptance.Fixing ||
		!strings.Contains(e.Reason, "The acceptance fix run did not deliver: the provider failed") {
		t.Errorf("after the fix run: %+v", e)
	}
	if posts := fake.posted(); len(posts) != 3 || !strings.Contains(posts[1], "did not deliver") || strings.Contains(posts[1], "Failures") {
		t.Errorf("posts = %q", posts)
	}
	if !r.canStart("billing") || !r.canStart("pim-qa") {
		t.Error("a slot is still held")
	}
}

// Only the loop starts the due fix: not while the check still holds its slot, nor while a run is in
// progress in the service; it starts on the pass after both are free, its output in a log of its own.
func TestAcceptanceFix_TheLoopStartsIt(t *testing.T) {
	var out bytes.Buffer
	r, _, _, checks := checkRunner(t, &out, ran(1))
	r.lc.MaxParallel, r.logsDir = 2, t.TempDir()
	var seen []seenFix
	fixRecorder(r, &seen, "PAY-1")
	pass(t, r)

	// The check's goroutine has not given its slot back yet.
	r.mu.Lock()
	r.runs["PAY-1"] = "pim-qa"
	r.mu.Unlock()
	pass(t, r)
	r.mu.Lock()
	delete(r.runs, "PAY-1")
	r.mu.Unlock()
	// Another ticket's run in billing.
	if !r.holdTests("PAY-9", "billing") {
		t.Fatal("billing is not free")
	}
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(seen) != 0 || len(*checks) != 1 || e.Phase != listener.PhaseWatching || !e.Acceptance.Fixing {
		t.Fatalf("while a slot was held: %d fix run(s), %d check(s), entry %+v", len(seen), len(*checks), e)
	}
	r.releaseTests("PAY-9")
	pass(t, r)
	if len(seen) != 1 || len(*checks) != 1 || seen[0].entry.Phase != listener.PhaseRunning {
		t.Fatalf("with billing free: %d fix run(s), %d check(s)", len(seen), len(*checks))
	}
	if _, err := os.Stat(filepath.Join(r.logsDir, "PAY-1.1.acceptance-fix.1.log")); err != nil {
		t.Errorf("the fix run's log: %v", err)
	}
}

// After a restart (or with --once) the due fix's evidence is the check's output kept in the ticket's
// run: the fix starts without the check running again.
func TestAcceptanceFix_AfterARestartTheKeptOutput(t *testing.T) {
	var out bytes.Buffer
	r, _, _, checks := checkRunner(t, &out, ran(1))
	var seen []seenFix
	fixRecorder(r, &seen, "PAY-1")
	pass(t, r)
	r.forgetCheckTail("PAY-1") // what a new listener does not have
	pass(t, r)
	if len(seen) != 1 || len(*checks) != 1 {
		t.Fatalf("%d fix run(s), %d check(s)", len(seen), len(*checks))
	}
	if ev := seen[0].req.Evidence; len(ev) < 2 || !strings.Contains(ev[0].Text, checkOutputLine) || strings.Contains(ev[0].Text, "--- acceptance check at") ||
		strings.TrimSpace(ev[1].Text) != "warn" {
		t.Errorf("evidence = %+v", ev)
	}
}

// fixingEntry puts PAY-1 where startAcceptanceFix leaves it: running its first acceptance fix, after
// the green pipeline 61 was checked.
func fixingEntry(t *testing.T, r *listenRunner, fixes int) listener.Entry {
	t.Helper()
	if err := r.update("PAY-1", func(e *listener.Entry) {
		e.Phase, e.RunID, e.RunDir, e.StartedAt = listener.PhaseRunning, "", "", time.Now().UTC()
		e.Pipeline.Judged = 61
		a := *e.Acceptance
		a.Fixes, a.Fixing = fixes, true
		e.Acceptance = &a
	}); err != nil {
		t.Fatal(err)
	}
	return r.entryOf("PAY-1")
}

// A fix that pushed goes back to watching: the checked pipeline is not checked again, the next one
// is, and its green check ends the ticket done. No attempt and no pipeline fix is counted.
func TestAcceptanceFix_APushWatchesThenChecksAgain(t *testing.T) {
	var out bytes.Buffer
	r, fake, p, seen := checkRunner(t, &out, ran(0))
	e := fixingEntry(t, r, 1)
	run := &domain.Run{Status: domain.RunCompleted, Commit: strings.Repeat("c", 40), MR: &domain.RunMR{State: domain.MRUpdated}}
	if err := r.afterFix("PAY-1", e, run, runResult{}); err != nil {
		t.Fatal(err)
	}
	e = r.entryOf("PAY-1")
	if e.Phase != listener.PhaseWatching || e.Attempts != 1 || e.Pipeline.Fixes != 0 || e.Acceptance.Fixes != 1 || e.Acceptance.Fixing {
		t.Fatalf("after the push: %+v, acceptance %+v", e, e.Acceptance)
	}
	pass(t, r)
	if len(*seen) != 0 || r.entryOf("PAY-1").Phase != listener.PhaseWatching {
		t.Fatalf("the checked pipeline was checked again: %d check(s), %+v", len(*seen), r.entryOf("PAY-1"))
	}
	p.mr.Pipeline = &domain.Pipeline{ID: 62, Status: "success"}
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(*seen) != 1 || e.Outcome != listener.ResultDone || e.Attempts != 1 {
		t.Fatalf("after the next pipeline: %d check(s), %+v", len(*seen), e)
	}
	if posts := fake.posted(); len(posts) != 2 || !strings.Contains(posts[1], "the acceptance tests pass") {
		t.Errorf("posts = %q", posts)
	}
}

// acceptance.max_fixes spent: a red check blocks the ticket, the fixes named, and no fix run starts.
func TestAcceptanceFix_MaxFixesSpentBlocks(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, _ := checkRunner(t, &out, ran(1))
	var seen []seenFix
	fixRecorder(r, &seen, "PAY-1")
	if err := r.update("PAY-1", func(e *listener.Entry) {
		a := *e.Acceptance
		a.Fixes = 2
		e.Acceptance = &a
	}); err != nil {
		t.Fatal(err)
	}
	pass(t, r)
	e := r.entryOf("PAY-1")
	if len(seen) != 0 || e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultBlocked || e.Attempts != 1 {
		t.Fatalf("%d fix run(s), entry %+v", len(seen), e)
	}
	posts := fake.posted()
	if len(posts) != 3 || !strings.Contains(posts[1], "after 2 fix attempt(s)") || !strings.Contains(posts[1], "FooTests.java#createsAttribute") ||
		!strings.Contains(posts[2], `{"transition":{"id":"21"}}`) {
		t.Errorf("posts = %q", posts)
	}

	// max_fixes: 0 is no fix at all.
	r, _, _, _ = checkRunner(t, &out, ran(1))
	fixRecorder(r, &seen, "PAY-1")
	ckWrite(t, filepath.Join(r.lc.ConfigsDir, "billing", "orchestrator.yaml"),
		"version: 2\nacceptance:\n  when: {labels: [ai-qa]}\n  project: acme/pim-qa\n  check: {command: sh check.sh, timeout: 5m}\n  max_fixes: 0\n")
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(seen) != 0 || e.Outcome != listener.ResultBlocked {
		t.Errorf("max_fixes 0: %d fix run(s), entry %+v", len(seen), e)
	}
}

// A fix run that changed nothing judged a test: the ticket is blocked with the run's summary as the
// reason (O3), the tests named.
func TestAcceptanceFix_NoChangeBlocksWithTheSummary(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, _ := checkRunner(t, &out, ran(1))
	e := fixingEntry(t, r, 1)
	const fixRun = "0198a5f0-0000-7000-8000-000000000002"
	artifacts := filepath.Join(persistence.NewStore(filepath.Join(r.servicesDir, "billing", runsBaseDir)).RunDir(fixRun), "artifacts")
	if err := os.MkdirAll(artifacts, 0o755); err != nil {
		t.Fatal(err)
	}
	ckWrite(t, filepath.Join(artifacts, "001-implement.json"), `{"summary": "createsAttribute expects 201, but the ticket says 200; nothing changed."}`)
	run := &domain.Run{ID: fixRun, Status: domain.RunCompleted, MR: &domain.RunMR{Skipped: commitNothingChanged},
		Executions: []domain.StepExecution{{Index: 1, Action: domain.ActionImplement, Status: domain.StepCompleted}}}
	if err := r.afterFix("PAY-1", e, run, runResult{RunID: fixRun}); err != nil {
		t.Fatal(err)
	}
	e = r.entryOf("PAY-1")
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultBlocked || e.Acceptance.Fixing || e.Acceptance.Fixes != 1 ||
		!strings.Contains(e.Reason, "changed nothing: createsAttribute expects 201") {
		t.Fatalf("entry = %+v", e)
	}
	posts := fake.posted()
	if len(posts) != 3 || !strings.Contains(posts[1], "a person decides") || !strings.Contains(posts[1], "but the ticket says 200") ||
		!strings.Contains(posts[1], "FooTests.java#createsAttribute") || !strings.Contains(posts[2], `{"transition":{"id":"21"}}`) {
		t.Errorf("posts = %q", posts)
	}

	// A change the run made and did not commit (an approval rule) is not "changed nothing": failed,
	// with the reason the commit was skipped.
	r, fake, _, _ = checkRunner(t, &out, ran(1))
	e = fixingEntry(t, r, 1)
	skipped := "policy.paths requires manual approval: db/** (1 file); commit what you want yourself."
	run = &domain.Run{ID: fixRun, Status: domain.RunCompleted, MR: &domain.RunMR{Skipped: skipped}}
	if err := r.afterFix("PAY-1", e, run, runResult{RunID: fixRun, ExitCode: 6}); err != nil {
		t.Fatal(err)
	}
	e = r.entryOf("PAY-1")
	if e.Outcome != listener.ResultFailed || strings.Contains(e.Reason, "changed nothing") ||
		!strings.Contains(e.Reason, "The acceptance fix run did not deliver: policy.paths requires manual approval") {
		t.Errorf("a change not committed: %+v", e)
	}
	if posts := fake.posted(); len(posts) != 3 || strings.Contains(posts[1], "a person decides") || !strings.Contains(posts[2], `{"transition":{"id":"22"}}`) {
		t.Errorf("a change not committed: posts = %q", posts)
	}
}

// A fix the guard stopped on a protected path is blocked and not counted; one cut by its provider
// goes back to watching, to be checked again.
func TestAcceptanceFix_GuardAndProvider(t *testing.T) {
	var out bytes.Buffer
	r, _, _, _ := checkRunner(t, &out, ran(1))
	e := fixingEntry(t, r, 1)
	reason := "implement changed protected paths; the run stopped\n  .gitlab-ci.yml"
	if err := r.afterFix("PAY-1", e, &domain.Run{Status: domain.RunFailed, FailureReason: reason}, runResult{ExitCode: listener.ExitWorkflow}); err != nil {
		t.Fatal(err)
	}
	if e := r.entryOf("PAY-1"); e.Outcome != listener.ResultBlocked || e.Acceptance.Fixes != 0 || !strings.Contains(e.Reason, ".gitlab-ci.yml") {
		t.Errorf("stopped by the guard: %+v, acceptance %+v", e, e.Acceptance)
	}

	r, _, _, _ = checkRunner(t, &out, ran(1))
	e = fixingEntry(t, r, 1)
	if err := r.afterFix("PAY-1", e, nil, runResult{ExitCode: listener.ExitProvider}); err != nil {
		t.Fatal(err)
	}
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseWatching || e.Pipeline.Judged != 0 || e.Acceptance.Fixes != 1 || e.Acceptance.Fixing {
		t.Errorf("cut by its provider: %+v, acceptance %+v", e, e.Acceptance)
	}
}

// A restart while a fix run was starting (no run found) watches again, the fix that never ran not
// counted; the pipeline is checked again. A fix run cut off and found is judged as an acceptance fix
// when it ends.
func TestAcceptanceFix_Restart(t *testing.T) {
	var out bytes.Buffer
	r, _, _, seen := checkRunner(t, &out, ran(0))
	fixingEntry(t, r, 1)
	if err := r.recoverEntry("PAY-1"); err != nil {
		t.Fatal(err)
	}
	e := r.entryOf("PAY-1")
	if e.Phase != listener.PhaseWatching || e.Acceptance.Fixing || e.Acceptance.Fixes != 0 || e.Pipeline.Judged != 0 {
		t.Fatalf("recovered: %+v, acceptance %+v", e, e.Acceptance)
	}
	pass(t, r)
	if e := r.entryOf("PAY-1"); len(*seen) != 1 || e.Outcome != listener.ResultDone {
		t.Errorf("checked again: %d check(s), %+v", len(*seen), e)
	}
}

// The write step cut off by a restart: its run is looked for in the tests' service; one that cannot
// be found sends the ticket back to the queue, and an outcome decided before the stop is written.
func TestAcceptanceWrite_Restart(t *testing.T) {
	fake := newSlotJira(t, "In Progress")
	r := newSlotRunner(t, 1, &bytes.Buffer{})
	r.jira, r.servicesDir = fake.client(), t.TempDir()
	running(t, r, "PAY-1", &listener.Acceptance{Project: "HnBI/pim/pim-qa", Service: "pim-qa", Phase: listener.AcceptanceWriting})
	if err := r.update("PAY-1", func(e *listener.Entry) { e.Interrupted = true }); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverEntry("PAY-1"); err != nil {
		t.Fatal(err)
	}
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultRetry || e.Attempts != 0 || !r.canStart("pim-qa") {
		t.Errorf("no write run found: %+v", e)
	}

	// Its run found in the tests' service, its outcome decided before the stop: only the writes left.
	fake = newSlotJira(t, "In Progress")
	r = newSlotRunner(t, 1, &bytes.Buffer{})
	r.jira, r.servicesDir = fake.client(), t.TempDir()
	running(t, r, "PAY-1", &listener.Acceptance{Project: "HnBI/pim/pim-qa", Service: "pim-qa", Phase: listener.AcceptanceWriting})
	store := persistence.NewStore(filepath.Join(r.servicesDir, "pim-qa", runsBaseDir))
	run, err := store.NewRun(domain.Task{Description: "the ticket", CreatedAt: time.Now(),
		Source: &domain.TaskSource{Kind: domain.TaskSourceJira, Key: "PAY-1", URL: "https://jira.example/browse/PAY-1", FetchedAt: time.Now(), Listener: true}})
	if err != nil {
		t.Fatal(err)
	}
	run.Status, run.FailureReason = domain.RunFailed, "tests failed after 3 fix iterations"
	if err := store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	if err := r.update("PAY-1", func(e *listener.Entry) {
		e.StartedAt = run.CreatedAt.Add(-time.Minute)
		e.Outcome, e.Attempts = listener.ResultFailed, 1
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverEntry("PAY-1"); err != nil {
		t.Fatal(err)
	}
	e := r.entryOf("PAY-1")
	posts := fake.posted()
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || e.Attempts != 1 || e.RunID != "" ||
		len(posts) != 2 || !strings.Contains(posts[0], "tests failed after 3 fix iterations") || !strings.Contains(posts[1], `{"transition":{"id":"22"}}`) {
		t.Errorf("an outcome decided: %+v, posts %q", e, posts)
	}
}

// reviseRunIn makes, in store, the revise update run of project!iid on branch the listener starts (a
// fix run, or with write the update of the tests' merge request): pending, with no ticket of its own,
// so that only its merge request finds it again.
func reviseRunIn(t *testing.T, store *persistence.Store, project string, iid int, branch string, write bool) *domain.Run {
	t.Helper()
	sha := strings.Repeat("d", 40)
	url := fmt.Sprintf("https://gitlab.example.com/%s/-/merge_requests/%d", project, iid)
	src := &domain.TaskSource{Kind: domain.TaskSourceRevise, Revise: &domain.ReviseSource{
		Target: url, TargetKind: domain.ReviseTargetMR, Project: project, Mode: domain.ReviseUpdate,
		Branch: branch, BaseRef: sha, BaseBranch: "main",
		MR: &domain.MergeRequest{Project: project, IID: iid, URL: url, State: domain.MRStateOpened,
			SourceBranch: branch, TargetBranch: "main", SHA: sha, Title: "The change"},
	}}
	if write {
		src.AcceptanceWrite = &domain.AcceptanceWrite{}
	}
	run, err := store.NewRun(domain.Task{Description: "the requirement", CreatedAt: time.Now(), Source: src})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// failingResume stands in for resumeRun: the run found is resumed, and fails with reason.
func failingResume(t *testing.T, r *listenRunner, resumed *[]string, reason string) {
	r.resumeFn = func(ctx context.Context, dir, _, id string, _ io.Writer) error {
		*resumed = append(*resumed, filepath.Base(dir)+" "+id)
		store := persistence.NewStore(filepath.Join(dir, runsBaseDir))
		run, err := store.LoadRun(id)
		if err != nil {
			t.Error(err)
			return err
		}
		run.Status, run.FailureReason = domain.RunFailed, reason
		if err := store.SaveRun(run); err != nil {
			t.Error(err)
			return err
		}
		recordResultRun(ctx, store, run)
		return errors.New(reason)
	}
}

// An acceptance fix run cut off by a restart is found again by its merge request and resumed; what
// ends it is judged as an acceptance fix: its own reason, the fixes kept, no pipeline fix counted.
func TestAcceptanceFix_RestartResumesTheFixRun(t *testing.T) {
	var out bytes.Buffer
	r, fake, _, _ := checkRunner(t, &out, ran(1))
	fixingEntry(t, r, 1)
	run := reviseRunIn(t, persistence.NewStore(filepath.Join(r.servicesDir, "billing", runsBaseDir)), "acme/billing", 7, "PAY-1-srp-attributes", false)
	var resumed []string
	failingResume(t, r, &resumed, "tests failed after 3 fix iterations")
	if err := r.recoverEntry("PAY-1"); err != nil {
		t.Fatal(err)
	}
	e := r.entryOf("PAY-1")
	if len(resumed) != 1 || resumed[0] != "billing "+run.ID {
		t.Fatalf("resumed %q\n%s", resumed, out.String())
	}
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || e.Attempts != 1 || e.Pipeline.Fixes != 0 ||
		e.Acceptance.Fixes != 1 || e.Acceptance.Fixing || e.RunID != run.ID ||
		!strings.Contains(e.Reason, "The acceptance fix run did not deliver: tests failed after 3 fix iterations") {
		t.Errorf("after the resumed fix: %+v, acceptance %+v", e, e.Acceptance)
	}
	if posts := fake.posted(); len(posts) != 3 || !strings.Contains(posts[2], `{"transition":{"id":"22"}}`) {
		t.Errorf("posts = %q", posts)
	}
}

// The write step cut off by a restart: its run, found in the tests' service, is resumed; once it has
// pushed, its tests are checked against its diff and recorded, the tests' slot is given back, and the
// service's run starts with the ticket's task as it was recorded and the tests' diff.
func TestAcceptanceWrite_RestartResumesThenRunsTheService(t *testing.T) {
	env := newAcceptanceEnv(t, "ai-qa", "gitlab:g/pim/sku-master")
	r := env.r
	r.osExec, r.servicesDir = execution.NewOSProcessExecutor(), r.checkout.servicesDir
	ckWrite(t, filepath.Join(env.configs, "sku-master", "orchestrator.yaml"),
		"version: 2\nacceptance:\n  when: {labels: [ai-qa]}\n  project: g/qa/pim-qa\n  check: {command: sh check.sh}\n  red_first: false\n")
	// What the write run left in the tests' clone: one test file on its base.
	res, err := r.checkout.prepare(context.Background(), "pim-qa", "g/qa/pim-qa")
	if err != nil {
		t.Fatal(err)
	}
	base := ckGit(t, res.Dir, "rev-parse", "HEAD")
	ckWrite(t, filepath.Join(res.Dir, filepath.FromSlash(fooTests)), "class FooTests {\n  @Test void createsAttribute() {}\n}\n")
	ckGit(t, res.Dir, "add", "-A")
	ckGit(t, res.Dir, "commit", "-qm", "the tests")
	sha := ckGit(t, res.Dir, "rev-parse", "HEAD")
	// The ticket's task, recorded before the write step began.
	ticket := domain.Ticket{Key: "PMC-1", URL: "https://jira.example/browse/PMC-1", FetchedAt: time.Now()}
	if _, err := r.writeTask(ticket, "Add a categories dictionary.", 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.update("PMC-1", func(e *listener.Entry) {
		e.Service, e.Phase, e.StartedAt, e.Interrupted = "sku-master", listener.PhaseRunning, time.Now().UTC().Add(-time.Minute), true
		e.Acceptance = &listener.Acceptance{Project: "g/qa/pim-qa", Service: "pim-qa", Phase: listener.AcceptanceWriting}
	}); err != nil {
		t.Fatal(err)
	}
	store := persistence.NewStore(filepath.Join(res.Dir, runsBaseDir))
	run, err := store.NewRun(domain.Task{Description: "the ticket", CreatedAt: time.Now(),
		Source: &domain.TaskSource{Kind: domain.TaskSourceJira, Key: "PMC-1", URL: "https://jira.example/browse/PMC-1", FetchedAt: time.Now(), Listener: true}})
	if err != nil {
		t.Fatal(err)
	}
	var resumed []string
	r.resumeFn = func(ctx context.Context, dir, _, id string, _ io.Writer) error {
		resumed = append(resumed, filepath.Base(dir)+" "+id)
		run, err := store.LoadRun(id)
		if err != nil {
			return err
		}
		// It goes on to its push: the tests' Draft merge request.
		run.Status, run.Commit, run.Options.Isolation = domain.RunCompleted, sha, domain.IsolationWorktree
		run.Worktree = &domain.RunWorktree{Path: filepath.Join(t.TempDir(), "wt"), Branch: "PMC-1-core-qa", BaseRef: base, AdminDir: "wt"}
		run.MR = &domain.RunMR{State: domain.MRCreated, Remote: "origin", Source: "PMC-1-core-qa", Target: "main", IID: 3,
			URL: "https://gitlab.example/g/qa/pim-qa/-/merge_requests/3"}
		run.Executions = []domain.StepExecution{{Index: 0, Action: domain.ActionImplement, Status: domain.StepCompleted}}
		ckWrite(t, filepath.Join(store.RunDir(id), persistence.ArtifactRelPath(0, domain.ActionImplement)),
			`{"summary": "One test.", "acceptance_tests": ["`+fooTests+`#createsAttribute"]}`)
		if err := store.SaveRun(run); err != nil {
			return err
		}
		recordResultRun(ctx, store, run)
		return nil
	}
	testsFree := false
	record := r.runTaskFn
	r.runTaskFn = func(ctx context.Context, dir, configPath string, task *listenerTask, out io.Writer) error {
		testsFree = r.canStart("pim-qa")
		return record(ctx, dir, configPath, task, out)
	}

	if err := r.recoverEntry("PMC-1"); err != nil {
		t.Fatal(err)
	}
	if len(resumed) != 1 || resumed[0] != "pim-qa "+run.ID {
		t.Fatalf("resumed %q\n%s", resumed, env.out.String())
	}
	if len(env.calls) != 1 {
		t.Fatalf("%d run(s), want the service's\n%s", len(env.calls), env.out.String())
	}
	c := env.calls[0]
	if want := filepath.Join(r.servicesDir, "sku-master"); c.dir != want || c.task.Acceptance != nil || c.task.Description != "Add a categories dictionary." ||
		c.task.AcceptanceTests == nil || c.task.AcceptanceTests.Branch != "PMC-1-core-qa" || !strings.Contains(c.task.AcceptanceTests.Diff, "void createsAttribute()") {
		t.Errorf("the service's run: dir %s (want %s), task %+v", c.dir, want, c.task)
	}
	if a := c.entry.Acceptance; a == nil || a.Phase != listener.AcceptanceChecking || a.SHA != sha || a.Base != base || a.MRIID != 3 ||
		len(a.Tests) != 1 || a.Tests[0] != fooTests+"#createsAttribute" {
		t.Errorf("the tests as the service's run started: %+v", a)
	}
	if !testsFree {
		t.Error("the tests' slot was held during the service's run")
	}
	if e := r.entryOf("PMC-1"); e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || e.Attempts != 1 {
		t.Errorf("after the service's run: %+v", e)
	}
}

// After ai-restart the write step is an update of the tests' merge request (Q4): a restart finds its
// run by that merge request, and takes its end as the write step's.
func TestAcceptanceWrite_RestartFindsTheUpdateRun(t *testing.T) {
	fake := newSlotJira(t, "In Progress")
	r := newSlotRunner(t, 1, &bytes.Buffer{})
	r.jira, r.servicesDir, r.lc.ConfigsDir = fake.client(), t.TempDir(), t.TempDir()
	ckWrite(t, filepath.Join(r.lc.ConfigsDir, "sku-master", "orchestrator.yaml"),
		"version: 2\nacceptance:\n  when: {labels: [ai-qa]}\n  project: HnBI/pim/pim-qa\n  check: {command: sh check.sh}\n")
	ckWrite(t, filepath.Join(r.lc.ConfigsDir, "pim-qa", "orchestrator.yaml"), "version: 2\n")
	running(t, r, "PAY-1", &listener.Acceptance{Project: "HnBI/pim/pim-qa", Service: "pim-qa", Phase: listener.AcceptanceWriting,
		Branch: "PAY-1-core-qa", Base: strings.Repeat("b", 40), MRIID: 3})
	store := persistence.NewStore(filepath.Join(r.servicesDir, "pim-qa", runsBaseDir))
	run := reviseRunIn(t, store, "HnBI/pim/pim-qa", 3, "PAY-1-core-qa", true)
	run.Status, run.FailureReason = domain.RunFailed, "tests failed after 3 fix iterations"
	if err := store.SaveRun(run); err != nil {
		t.Fatal(err)
	}
	if err := r.recoverEntry("PAY-1"); err != nil {
		t.Fatal(err)
	}
	e := r.entryOf("PAY-1")
	posts := fake.posted()
	if e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed || e.Attempts != 1 || !r.canStart("pim-qa") ||
		len(posts) != 2 || !strings.Contains(posts[0], "tests failed after 3 fix iterations") || !strings.Contains(posts[1], `{"transition":{"id":"22"}}`) {
		t.Errorf("the update run's end: %+v, posts %q", e, posts)
	}
}

// reviewedCheckRunner is checkRunner with listener.review on and PAY-1 in a review round: its push's
// pipeline watched, its outcome written long ago.
func reviewedCheckRunner(t *testing.T, out *bytes.Buffer, result checkRun) (*listenRunner, *slotJira, *fakeNotes, *[]checkSeen) {
	t.Helper()
	r, fake, _, seen := checkRunner(t, out, result)
	notes := &fakeNotes{}
	r.lc.Review = &config.ListenerReview{Settle: 10 * time.Minute, MaxRounds: 2}
	r.notes, r.botUser = notes, 99
	if err := r.update("PAY-1", func(e *listener.Entry) {
		e.Outcome = listener.ResultDone
		e.Review = &listener.ReviewWatch{Project: "acme/billing", IID: 7, Rounds: 1, Seen: 12}
	}); err != nil {
		t.Fatal(err)
	}
	return r, fake, notes, seen
}

// After a review round's push the green pipeline is checked again (Q2): its verdict is a note in the
// merge request, the ticket reviews on, and Jira hears nothing.
func TestAcceptanceCheck_AfterAReviewRound(t *testing.T) {
	var out bytes.Buffer
	r, fake, notes, seen := reviewedCheckRunner(t, &out, ran(0))
	jiraPosts := len(fake.posted())
	pass(t, r)
	e := r.entryOf("PAY-1")
	if len(*seen) != 1 || e.Phase != listener.PhaseReviewing || e.Pipeline != nil || e.Outcome != listener.ResultDone || e.Review.Rounds != 1 {
		t.Fatalf("%d check(s), entry %+v", len(*seen), e)
	}
	if len(notes.sent) != 1 || !strings.Contains(notes.sent[0], "new: The acceptance tests pass against the deployed branch PAY-1-srp-attributes") ||
		len(fake.posted()) != jiraPosts {
		t.Errorf("notes %q, jira %q", notes.sent, fake.posted()[jiraPosts:])
	}

	// Red, with fixes spent: the note names the tests; no output, no Jira.
	r, fake, notes, _ = reviewedCheckRunner(t, &out, ran(1))
	jiraPosts = len(fake.posted())
	if err := r.update("PAY-1", func(e *listener.Entry) {
		a := *e.Acceptance
		a.Fixes = 2
		e.Acceptance = &a
	}); err != nil {
		t.Fatal(err)
	}
	pass(t, r)
	if e := r.entryOf("PAY-1"); e.Phase != listener.PhaseReviewing || e.Outcome != listener.ResultDone || len(fake.posted()) != jiraPosts {
		t.Fatalf("red: entry %+v, jira %q", e, fake.posted()[jiraPosts:])
	}
	if len(notes.sent) != 1 || !strings.Contains(notes.sent[0], "fail against the deployed branch") || !strings.Contains(notes.sent[0], "after 2 fix attempt(s)") ||
		!strings.Contains(notes.sent[0], "- `"+fooTests+"#createsAttribute`") || strings.Contains(notes.sent[0], "Failures") {
		t.Errorf("red: notes %q", notes.sent)
	}

	// Red with a fix left: the fix run belongs to the round (no new round), and its end is a note.
	r, fake, notes, _ = reviewedCheckRunner(t, &out, ran(1))
	jiraPosts = len(fake.posted())
	var fixes []seenFix
	fixRecorder(r, &fixes, "PAY-1")
	pass(t, r)
	pass(t, r)
	e = r.entryOf("PAY-1")
	if len(fixes) != 1 || fixes[0].entry.Review.Rounds != 1 || e.Phase != listener.PhaseReviewing || e.Review.Rounds != 1 ||
		e.Acceptance.Fixes != 1 || e.Acceptance.Fixing || e.Outcome != listener.ResultDone || len(fake.posted()) != jiraPosts {
		t.Fatalf("a fix in the round: %d fix(es), entry %+v, jira %q", len(fixes), e, fake.posted()[jiraPosts:])
	}
	if len(notes.sent) != 1 || !strings.Contains(notes.sent[0], "pushed nothing") {
		t.Errorf("a fix in the round: notes %q", notes.sent)
	}
}

// A retry after the write step keeps the tests at their recorded commit and starts at the service's
// run with them; no write run, the fixes counted afresh.
func TestProcess_ARetryKeepsTheTests(t *testing.T) {
	env := newAcceptanceEnv(t, "ai-qa", "gitlab:g/pim/sku-master")
	sha := testsHead(t, env)
	prev := listener.Entry{Attempts: 1, Service: "sku-master", Phase: listener.PhaseFinished, Outcome: listener.ResultFailed,
		Acceptance: &listener.Acceptance{Project: "g/qa/pim-qa", Service: "pim-qa", Branch: "PMC-1-core-qa", SHA: sha, Base: sha, MRIID: 3,
			Tests: []string{fooTests + "#createsAttribute"}, Phase: listener.AcceptanceChecking, Fixes: 2}}
	env.processWith(t, prev)

	if len(env.calls) != 1 {
		t.Fatalf("%d run(s), want the service's alone\n%s", len(env.calls), env.out.String())
	}
	c := env.calls[0]
	if want := filepath.Join(env.r.checkout.servicesDir, "sku-master"); c.dir != want || c.task.Acceptance != nil ||
		c.task.AcceptanceTests == nil || c.task.AcceptanceTests.Branch != "PMC-1-core-qa" {
		t.Errorf("the run: dir %s (want %s), task %+v", c.dir, want, c.task)
	}
	if a := c.entry.Acceptance; a == nil || a.SHA != sha || a.Phase != listener.AcceptanceChecking || a.Fixes != 0 {
		t.Errorf("the entry's tests as the service's run started: %+v", a)
	}
}

// ai-restart with the tests' Draft merge request open: the write step is a revise update of it, asked
// for acceptance_tests, the ticket as it is now in its requirement (Q4). With a closed one: a new run.
func TestProcess_ARestartUpdatesTheTestsMergeRequest(t *testing.T) {
	env := newAcceptanceEnv(t, "ai-qa", "ai-restart", "gitlab:g/pim/sku-master")
	p := &fakePipelines{mr: domain.MergeRequest{State: domain.MRStateOpened, SourceBranch: "PMC-1-core-qa"}}
	env.r.pipelines, env.r.gitlabBase = p, "https://gitlab.example"
	var fixes []seenFix
	fixRecorder(env.r, &fixes, "PMC-1")
	sha := strings.Repeat("a", 40)
	prev := listener.Entry{Attempts: 1, Service: "sku-master", Phase: listener.PhaseFinished, Outcome: listener.ResultDone,
		Acceptance: &listener.Acceptance{Project: "g/qa/pim-qa", Service: "pim-qa", Branch: "PMC-1-core-qa", SHA: sha, Base: strings.Repeat("b", 40), MRIID: 3,
			Tests: []string{fooTests + "#createsAttribute"}, Phase: listener.AcceptanceChecking}}
	env.processWith(t, prev)

	if len(env.calls) != 0 || len(fixes) != 1 {
		t.Fatalf("%d new run(s), %d update(s)\n%s", len(env.calls), len(fixes), env.out.String())
	}
	f := fixes[0]
	if want := filepath.Join(env.r.checkout.servicesDir, "pim-qa"); f.dir != want || f.req.Target != "https://gitlab.example/g/qa/pim-qa/-/merge_requests/3" ||
		f.req.acceptanceWrite == nil || !strings.Contains(f.req.Requirement, "The ticket PMC-1 was restarted") ||
		!strings.Contains(f.req.Requirement, "Add a categories dictionary") || len(f.req.Criteria) != 3 {
		t.Errorf("the update: dir %s, request %+v", f.dir, f.req)
	}
	// The tests last checked stay recorded through the update, for one that changes nothing.
	if a := f.entry.Acceptance; a == nil || a.Phase != listener.AcceptanceWriting || a.MRIID != 3 || a.Branch != "PMC-1-core-qa" || a.Base != strings.Repeat("b", 40) ||
		a.SHA != sha || len(a.Tests) != 1 {
		t.Errorf("the entry's tests as the update started: %+v", a)
	}
	if e := env.r.entryOf("PMC-1"); e.Phase != listener.PhaseFinished || e.Outcome != listener.ResultFailed {
		t.Errorf("after the failed update: %+v", e)
	}

	// Closed: a new write run.
	env = newAcceptanceEnv(t, "ai-qa", "ai-restart", "gitlab:g/pim/sku-master")
	p = &fakePipelines{mr: domain.MergeRequest{State: domain.MRStateClosed}}
	env.r.pipelines = p
	fixes = nil
	fixRecorder(env.r, &fixes, "PMC-1")
	env.processWith(t, prev)
	if len(fixes) != 0 || len(env.calls) != 1 || env.calls[0].task.Acceptance == nil {
		t.Errorf("a closed merge request: %d update(s), %d run(s)", len(fixes), len(env.calls))
	}

	// Unreadable: back to the queue, the earlier tests kept for the next pick, which reads the merge
	// request again and updates it.
	env = newAcceptanceEnv(t, "ai-qa", "ai-restart", "gitlab:g/pim/sku-master")
	env.r.pipelines = &fakePipelines{err: errors.New("gitlab: 503")}
	env.processWith(t, prev)
	e := env.r.entryOf("PMC-1")
	if a := e.Acceptance; len(env.calls) != 0 || e.Outcome != listener.ResultRetry || e.Service != "sku-master" || a == nil ||
		a.Phase != listener.AcceptanceChecking || a.MRIID != 3 || a.SHA != sha || len(a.Tests) != 1 {
		t.Fatalf("an unreadable merge request: %d run(s), entry %+v, acceptance %+v", len(env.calls), e, e.Acceptance)
	}
	claimed(t, env.r, "PMC-1", listener.Entry{Status: "In Progress", Phase: listener.PhaseClaimed})
	env.r.pipelines = &fakePipelines{mr: domain.MergeRequest{State: domain.MRStateOpened, SourceBranch: "PMC-1-core-qa"}}
	fixes = nil
	fixRecorder(env.r, &fixes, "PMC-1")
	env.processWith(t, e)
	if len(env.calls) != 0 || len(fixes) != 1 || !strings.Contains(fixes[0].req.Requirement, "The ticket PMC-1 was restarted") {
		t.Errorf("the next pick: %d new run(s), %d update(s)\n%s", len(env.calls), len(fixes), env.out.String())
	}
}

// A ticket that goes back to the queue after ai-restart's label was removed, before its write step
// ran (the tests' service busy), keeps the decision: the next pick, without the label, updates the
// tests' merge request instead of keeping the tests or starting a write run on their branch.
func TestProcess_ARequeueAfterTheLabelWentStillUpdatesTheTests(t *testing.T) {
	env := newAcceptanceEnv(t, "ai-qa", "ai-restart", "gitlab:g/pim/sku-master")
	env.r.pipelines = &fakePipelines{mr: domain.MergeRequest{State: domain.MRStateOpened, SourceBranch: "PMC-1-core-qa"}}
	var fixes []seenFix
	fixRecorder(env.r, &fixes, "PMC-1")
	sha := strings.Repeat("a", 40)
	prev := listener.Entry{Attempts: 1, Service: "sku-master", Phase: listener.PhaseFinished, Outcome: listener.ResultDone,
		Acceptance: &listener.Acceptance{Project: "g/qa/pim-qa", Service: "pim-qa", Branch: "PMC-1-core-qa", SHA: sha, Base: strings.Repeat("b", 40), MRIID: 3,
			Tests: []string{fooTests + "#createsAttribute"}, Phase: listener.AcceptanceChecking, Fixes: 2}}
	if !env.r.holdTests("PMC-9", "pim-qa") {
		t.Fatal("pim-qa is not free")
	}
	env.processWith(t, prev)
	e := env.r.entryOf("PMC-1")
	if a := e.Acceptance; len(fixes) != 0 || len(env.calls) != 0 || e.Outcome != listener.ResultRetry || slices.Contains(env.jira.labelsNow(), "ai-restart") ||
		a == nil || a.Phase != listener.AcceptanceWriting || a.MRIID != 3 || a.SHA != sha || a.Fixes != 0 {
		t.Fatalf("the busy tests' service: %d update(s), %d run(s), labels %q, entry %+v, acceptance %+v", len(fixes), len(env.calls), env.jira.labelsNow(), e, e.Acceptance)
	}

	env.r.releaseTests("PMC-9")
	claimed(t, env.r, "PMC-1", listener.Entry{Status: "In Progress", Phase: listener.PhaseClaimed})
	env.processWith(t, e)
	if len(env.calls) != 0 || len(fixes) != 1 {
		t.Fatalf("the next pick: %d new run(s), %d update(s)\n%s", len(env.calls), len(fixes), env.out.String())
	}
	if req := fixes[0].req.Requirement; strings.Contains(req, "restarted") || !strings.Contains(req, "The ticket PMC-1 is taken up again") {
		t.Errorf("the update's requirement: %q", req)
	}
}

// An update of the tests' merge request that changes nothing (ai-restart on a ticket whose tests still
// prove it) keeps the tests checked at the merge request's head and goes on to the service's run; after
// a push of somebody else's to the branch, the list the run reported is checked at its new head instead.
func TestAfterWriteRun_AnUnchangedUpdateKeepsTheTests(t *testing.T) {
	sha, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	tests := []string{fooTests + "#createsAttribute"}
	setup := func() (*listenRunner, *slotJira) {
		fake := newSlotJira(t, "In Progress")
		r := newSlotRunner(t, 1, &bytes.Buffer{})
		r.jira = fake.client()
		running(t, r, "PAY-1", &listener.Acceptance{Project: "HnBI/pim/pim-qa", Service: "pim-qa", Phase: listener.AcceptanceWriting,
			Branch: "PAY-1-core-qa", SHA: sha, Base: base, MRIID: 3, Tests: tests})
		return r, fake
	}
	unchangedUpdate := func(head string) *domain.Run {
		return &domain.Run{ID: watchRun, Status: domain.RunCompleted, MR: &domain.RunMR{Skipped: commitNothingChanged},
			Task: domain.Task{Source: &domain.TaskSource{Kind: domain.TaskSourceRevise, Revise: &domain.ReviseSource{
				Mode: domain.ReviseUpdate, Branch: "PAY-1-core-qa", BaseRef: head, MR: &domain.MergeRequest{IID: 3}}}}}
	}
	acc := acceptanceConfigForTest()
	acc.RedFirst = false

	r, fake := setup()
	ended, err := r.afterWriteRun("PAY-1", t.TempDir(), "", acc, runResult{RunID: watchRun}, unchangedUpdate(sha))
	if err != nil || ended {
		t.Fatalf("afterWriteRun = %v, %v, want the service's run to go on", ended, err)
	}
	e := r.entryOf("PAY-1")
	if a := e.Acceptance; e.Phase != listener.PhaseRunning || e.Outcome != "" || e.Attempts != 0 || a == nil ||
		a.Phase != listener.AcceptanceChecking || a.SHA != sha || a.Base != base || a.MRIID != 3 || a.Branch != "PAY-1-core-qa" ||
		len(a.Tests) != 1 || a.Tests[0] != tests[0] {
		t.Errorf("kept: entry %+v, acceptance %+v", e, e.Acceptance)
	}
	if posts := fake.posted(); len(posts) != 0 {
		t.Errorf("posts = %q, want none before the service's run", posts)
	}

	// The branch moved since: not kept, the run's own list is checked (and here, none was reported).
	r, _ = setup()
	ended, err = r.afterWriteRun("PAY-1", t.TempDir(), "", acc, runResult{RunID: watchRun}, unchangedUpdate(strings.Repeat("c", 40)))
	if e := r.entryOf("PAY-1"); err != nil || !ended || e.Outcome != listener.ResultFailed ||
		!strings.Contains(e.Reason, "the acceptance tests the write run reported cannot be used") {
		t.Errorf("a moved branch: %v, %v, entry %+v", ended, err, e)
	}
}

// The decision is kept for the ticket's life: an earlier cycle's tests apply without the label, until
// ai-restart; a service whose section was removed goes without.
func TestAcceptancePlan_TheDecisionIsKept(t *testing.T) {
	env := newAcceptanceEnv(t)
	configPath := filepath.Join(env.configs, "sku-master", "orchestrator.yaml")
	prev := listener.Entry{Service: "sku-master", Acceptance: &listener.Acceptance{Project: "g/qa/pim-qa", Service: "pim-qa",
		Branch: "PMC-1-core-qa", SHA: strings.Repeat("a", 40), Tests: []string{fooTests + "#a"}, Phase: listener.AcceptanceChecking}}
	acc, kept, prior, err := env.r.acceptancePlan("PMC-1", configPath, []string{"ai-run"}, prev, "sku-master", false)
	if err != nil || acc == nil || kept == nil || prior != nil {
		t.Errorf("without the label: %+v, %+v, %+v, %v", acc, kept, prior, err)
	}
	acc, kept, _, _ = env.r.acceptancePlan("PMC-1", configPath, []string{"ai-run"}, prev, "sku-master", true)
	if acc != nil || kept != nil {
		t.Errorf("ai-restart without the label: %+v, %+v", acc, kept)
	}
	acc, kept, _, _ = env.r.acceptancePlan("PMC-1", configPath, []string{"ai-run", "ai-qa"}, prev, "other", false)
	if acc == nil || kept != nil {
		t.Errorf("another service: %+v, %+v", acc, kept)
	}
	ckWrite(t, configPath, "version: 2\n")
	acc, kept, _, _ = env.r.acceptancePlan("PMC-1", configPath, []string{"ai-run", "ai-qa"}, prev, "sku-master", false)
	if acc != nil || kept != nil {
		t.Errorf("the section removed: %+v, %+v", acc, kept)
	}
}

// processWith takes PMC-1 through the listener's cycle as dispatch starts it, prev being its earlier
// cycle's entry: the claim carries prev's tests.
func (env *acceptanceEnv) processWith(t *testing.T, prev listener.Entry) {
	t.Helper()
	// The tests' diff is read with git from the clones the checkout made.
	env.r.osExec, env.r.servicesDir = execution.NewOSProcessExecutor(), env.r.checkout.servicesDir
	if err := env.r.update("PMC-1", func(e *listener.Entry) { carryAcceptance(e, prev) }); err != nil {
		t.Fatal(err)
	}
	h := domain.TicketHead{Key: "PMC-1", Type: "Task", Status: "In Progress", Reporter: "rep-1", Labels: env.jira.labelsNow()}
	if err := env.r.process(h, prev, "sku-master"); err != nil {
		t.Fatalf("process: %v\n%s", err, env.out.String())
	}
}

// testsHead clones the tests' repository as the write step would have, and returns its head.
func testsHead(t *testing.T, env *acceptanceEnv) string {
	t.Helper()
	res, err := env.r.checkout.prepare(context.Background(), "pim-qa", "g/qa/pim-qa")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(ckGit(t, res.Dir, "rev-parse", "HEAD"))
}

// The update of the tests' merge request carries acceptance_write only from the listener, and only as
// an update of an open merge request.
func TestResolveRevise_AcceptanceWrite(t *testing.T) {
	p := "acme/payments/billing"
	gl := &fakeGitLab{mrs: map[int]domain.MergeRequest{
		3: reviseMR(p, 3, domain.MRStateOpened, time.Now()),
		4: reviseMR(p, 4, domain.MRStateMerged, time.Now()),
	}}
	d, _, _ := reviseFixture(t, gl, nil)
	req := func(iid int, gitlab *config.GitLabConfig) reviseRequest {
		return reviseRequest{Target: fmt.Sprintf("%s/%s/-/merge_requests/%d", reviseGitLabBase, p, iid), Requirement: "Bring the tests in line.",
			gitlab: gitlab, acceptanceWrite: &domain.AcceptanceWrite{Instructions: "Tag the tests."}}
	}
	res, err := resolveRevise(context.Background(), d, req(3, d.cfg.GitLab))
	if err != nil || res.source.AcceptanceWrite == nil || res.source.AcceptanceWrite.Instructions != "Tag the tests." {
		t.Errorf("the listener's update: %+v, %v", res.source.AcceptanceWrite, err)
	}
	if _, err := resolveRevise(context.Background(), d, req(3, nil)); err == nil || !strings.Contains(err.Error(), "the listener's gitlab section") {
		t.Errorf("without the listener's gitlab section: %v", err)
	}
	if _, err := resolveRevise(context.Background(), d, req(4, d.cfg.GitLab)); err == nil || !strings.Contains(err.Error(), "is not open") {
		t.Errorf("a merged merge request: %v", err)
	}
}

// The evidence of an acceptance fix: the check's output keeps its end, the tests' diff its beginning.
func TestReviseEvidenceText_Head(t *testing.T) {
	diff := "+++ b/" + fooTests + "\n" + strings.Repeat("+ a line of the test\n", 2000)
	got := reviseEvidenceText([]reviseEvidence{{Title: "The acceptance tests' diff", Text: diff, Max: 4 << 10, Head: true}})
	if !strings.Contains(got, "+++ b/"+fooTests) || !strings.HasSuffix(got, "\n…(cut)") || len(got) > 4<<10+200 {
		t.Errorf("a diff of %d bytes: starts %q, ends %q", len(got), got[:min(len(got), 120)], got[max(0, len(got)-40):])
	}
}
