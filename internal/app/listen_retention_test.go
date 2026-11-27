package app

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/listener"
)

const month = 30 * 24 * time.Hour

// retentionRunner is a listener with a retention of a month, its directories under one temporary
// directory, and a clock the test moves.
func retentionRunner(t *testing.T, servicesDir string) (*listenRunner, *time.Time) {
	t.Helper()
	r := newSlotRunner(t, 1, io.Discard)
	r.lc.Retention = month
	home := filepath.Dir(r.stateFile)
	r.tasksDir, r.logsDir, r.servicesDir = filepath.Join(home, "tasks"), filepath.Join(home, "logs"), servicesDir
	r.osExec = execution.NewOSProcessExecutor()
	for _, d := range []string{r.tasksDir, r.logsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	clock := time.Now()
	r.now = func() time.Time { return clock }
	return r, &clock
}

func TestListenRetention_ForgetsFinishedTicketsAfterTheRetention(t *testing.T) {
	r, clock := retentionRunner(t, filepath.Join(t.TempDir(), "none"))
	r.state.Tickets["PAY-1"] = listener.Entry{Phase: listener.PhaseFinished, Outcome: listener.ResultDone}
	r.state.Tickets["PAY-10"] = listener.Entry{Phase: listener.PhaseRunning, Service: "billing"}
	r.state.Tickets["PAY-2"] = listener.Entry{Phase: listener.PhaseFinished, Kind: listener.KindPlan, Outcome: listener.ResultPlanned}
	files := map[string]string{}
	for _, f := range []string{"tasks/PAY-1.1.json", "logs/PAY-1.1.log", "tasks/PAY-10.1.json", "logs/PAY-10.1.log"} {
		files[f] = filepath.Join(filepath.Dir(r.stateFile), f)
		if err := os.WriteFile(files[f], nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(f string) bool { _, err := os.Stat(files[f]); return err == nil }

	// The first pass only stamps what it finds finished.
	r.retain()
	if e := r.state.Tickets["PAY-1"]; e.FinishedAt.IsZero() || !exists("tasks/PAY-1.1.json") {
		t.Fatalf("the first pass must stamp PAY-1 and keep its files: %+v", e)
	}
	// Within the day nothing is done, and before the retention nothing is forgotten.
	*clock = clock.Add(month - time.Hour)
	r.retain()
	if _, ok := r.state.Tickets["PAY-1"]; !ok {
		t.Fatal("PAY-1 was forgotten before the retention")
	}

	*clock = clock.Add(2 * 24 * time.Hour)
	r.retain()
	if _, ok := r.state.Tickets["PAY-1"]; ok || exists("tasks/PAY-1.1.json") || exists("logs/PAY-1.1.log") {
		t.Error("PAY-1 and its files must be gone after the retention")
	}
	if _, ok := r.state.Tickets["PAY-10"]; !ok || !exists("tasks/PAY-10.1.json") || !exists("logs/PAY-10.1.log") {
		t.Error("PAY-10 is running: it and its files must stay (and PAY-1's pattern must not match them)")
	}
	if _, ok := r.state.Tickets["PAY-2"]; !ok {
		t.Error("an Epic's plan must be kept: it guards its children")
	}
	data, err := os.ReadFile(r.stateFile)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := listener.ParseState(data); err != nil || len(st.Tickets) != 2 {
		t.Errorf("the saved state must hold the two entries left: %v %+v", err, st.Tickets)
	}
}

func TestListenRetention_OffWithoutTheKeyAndWhileARunGoes(t *testing.T) {
	r, _ := retentionRunner(t, filepath.Join(t.TempDir(), "none"))
	r.state.Tickets["PAY-1"] = listener.Entry{Phase: listener.PhaseFinished, Outcome: listener.ResultDone}
	r.lc.Retention = 0
	r.retain()
	r.lc.Retention = month
	r.runs["PAY-9"] = "billing"
	r.retain()
	if !r.state.Tickets["PAY-1"].FinishedAt.IsZero() {
		t.Error("no pass without listener.retention or while a run is in progress")
	}
}

func TestListenRetention_RemovesOldRunsAndTheirWorktrees(t *testing.T) {
	s, dir, _ := worktreeSession(t, true, implementTest)
	path := oldWorktreeRun(t, s, 2*month)
	s.run.Status = domain.RunFailed
	if err := s.store.SaveRun(s.run); err != nil {
		t.Fatal(err)
	}
	// The fixture keeps its runs apart; a service's are in its checkout.
	runDir := filepath.Join(dir, runsBaseDir, s.run.ID)
	if err := os.MkdirAll(filepath.Dir(runDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(s.store.RunDir(s.run.ID), runDir); err != nil {
		t.Fatal(err)
	}
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }

	r, _ := retentionRunner(t, filepath.Dir(dir))
	// A ticket's entry still names the run: it may be resumed, so the directory stays.
	r.state.Tickets["PAY-1"] = listener.Entry{Phase: listener.PhaseFinished, Outcome: listener.ResultFailed, Service: "billing", RunID: s.run.ID, RunDir: listener.RunDir("billing", s.run.ID)}
	r.retain()
	if exists(path) || !exists(runDir) {
		t.Fatalf("with an entry naming the run: worktree gone=%v, run directory kept=%v", !exists(path), exists(runDir))
	}

	delete(r.state.Tickets, "PAY-1")
	r.nextRetain = time.Time{}
	r.retain()
	if exists(runDir) {
		t.Error("the old run's directory must be removed once no entry names it")
	}
	if got := gitIn(t, dir, "for-each-ref"); got == "" {
		t.Error("the branches must stay")
	}
}
