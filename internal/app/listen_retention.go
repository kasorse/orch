package app

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/repository"
)

// retainEvery is how often the retention pass runs.
const retainEvery = 24 * time.Hour

// retain is the retention pass (listener.retention, MVP.md §51.9): at the start and once a day, and
// only while no run is in progress - the loop's goroutine calls it, and only that goroutine starts a
// run, so none starts meanwhile. It forgets the finished tickets older than the retention and removes
// what they left, then the old runs of every service. Nothing here stops the listener: a failure is
// a log line and the next pass tries again.
func (r *listenRunner) retain() {
	if r.lc.Retention <= 0 || !r.noRuns() || r.now().Before(r.nextRetain) {
		return
	}
	r.nextRetain = r.now().Add(retainEvery)
	forgotten := r.forgetOld()
	slackForgotten := r.forgetOldSlack()
	stems := slices.Clone(forgotten)
	for _, key := range slackForgotten {
		channel, ts, _ := strings.Cut(key, "/")
		stems = append(stems, slackFileName(channel, ts))
	}
	for _, stem := range stems {
		for _, pattern := range []string{filepath.Join(r.tasksDir, stem+".*.json"), filepath.Join(r.logsDir, stem+".*.log")} {
			files, _ := filepath.Glob(pattern)
			for _, f := range files {
				if err := os.Remove(f); err != nil {
					r.logf("retention: %s", firstLineOf(err.Error()))
				}
			}
		}
	}
	runs := r.removeOldRuns()
	switch {
	case len(slackForgotten) > 0:
		r.logf("retention: %d ticket(s) and %d Slack task(s) forgotten, %d run(s) removed (older than %s)",
			len(forgotten), len(slackForgotten), runs, r.lc.Retention)
	case len(forgotten) > 0 || runs > 0:
		r.logf("retention: %d ticket(s) forgotten, %d run(s) removed (older than %s)", len(forgotten), runs, r.lc.Retention)
	}
}

// forgetOldSlack is forgetOld for the Slack tasks (specs/slack-listener/SPEC.md §3.2): a finished
// task's finished_at is set when it ends, so it is dropped once that is longer ago than the retention.
// It returns the keys it dropped.
func (r *listenRunner) forgetOldSlack() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var forgotten []string
	changed := false
	for key, e := range r.state.Slack {
		switch {
		case e.Phase != listener.SlackFinished:
		case e.FinishedAt.IsZero():
			e.FinishedAt = now
			r.state.Slack[key] = e
			changed = true
		case now.Sub(e.FinishedAt) >= r.lc.Retention:
			r.state.DropSlack(key)
			forgotten = append(forgotten, key)
			changed = true
		}
	}
	if changed {
		if err := r.saveLocked(); err != nil {
			r.logf("retention: %s", firstLineOf(err.Error()))
		}
	}
	sort.Strings(forgotten)
	return forgotten
}

// forgetOld stamps the finished entries the pass sees for the first time and drops those stamped
// longer ago than the retention, returning their keys. An Epic's plan is kept: its entry is what
// keeps its children from being created twice.
func (r *listenRunner) forgetOld() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var forgotten []string
	changed := false
	for key, e := range r.state.Tickets {
		switch {
		case e.Phase != listener.PhaseFinished || e.Kind == listener.KindPlan:
		case e.FinishedAt.IsZero():
			e.FinishedAt = now
			r.state.Tickets[key] = e
			changed = true
		case now.Sub(e.FinishedAt) >= r.lc.Retention:
			r.state.Drop(key)
			forgotten = append(forgotten, key)
			changed = true
		}
	}
	if changed {
		if err := r.saveLocked(); err != nil {
			r.logf("retention: %s", firstLineOf(err.Error()))
		}
	}
	sort.Strings(forgotten)
	return forgotten
}

// removeOldRuns removes, in every service's checkout, the worktrees of the runs older than the
// retention (cleanWorktrees: never --force, the branch stays) and then the run directories of the
// ended ones whose worktree is gone, but for a run a ticket's entry still names (it may be resumed).
// It returns how many run directories it removed.
func (r *listenRunner) removeOldRuns() int {
	services, err := os.ReadDir(r.servicesDir)
	if err != nil {
		return 0 // no checkout yet
	}
	r.mu.Lock()
	named := map[string]bool{}
	for _, e := range r.state.Tickets {
		named[e.RunID] = true
	}
	for _, e := range r.state.Slack {
		named[e.RunID] = true
	}
	r.mu.Unlock()

	now, removed := r.now(), 0
	for _, svc := range services {
		if !svc.IsDir() || strings.HasPrefix(svc.Name(), ".") {
			continue
		}
		dir := filepath.Join(r.servicesDir, svc.Name())
		store := persistence.NewStore(filepath.Join(dir, runsBaseDir))
		ids, err := store.RunIDs()
		if err != nil || len(ids) == 0 {
			continue
		}
		repo, err := repository.Open(r.bg, dir, r.osExec)
		if err != nil {
			r.logf("retention: %s: %s", svc.Name(), firstLineOf(err.Error()))
			continue
		}
		var out bytes.Buffer
		if err := cleanWorktrees(r.bg, &out, store, repo, cleanArgs{olderThan: r.lc.Retention}, now); err != nil {
			r.logf("retention: %s: %s", svc.Name(), firstLineOf(err.Error()))
		}
		for _, line := range strings.Split(out.String(), "\n") {
			if strings.HasPrefix(line, "kept ") { // git refused: say why, once a day
				r.logf("retention: %s: %s", svc.Name(), line)
			}
		}
		for _, id := range ids {
			run, err := store.LoadRun(id)
			if err != nil || named[id] || now.Sub(run.CreatedAt) < r.lc.Retention {
				continue
			}
			if run.Status == domain.RunPending || run.Status == domain.RunRunning {
				continue
			}
			if run.Worktree != nil && !run.Worktree.Removed {
				continue
			}
			unlock, err := store.Lock(id)
			if err != nil {
				continue // in use
			}
			err = os.RemoveAll(store.RunDir(id))
			unlock()
			if err != nil {
				r.logf("retention: %s: %s", svc.Name(), firstLineOf(err.Error()))
				continue
			}
			removed++
		}
	}
	return removed
}
