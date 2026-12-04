package app

import (
	"path/filepath"
	"strings"

	"github.com/kasorse/orch/internal/action"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/secretscan"
)

// The answer of a run without development as its ticket's outcome (specs/listener-ticket/SPEC.md
// §2.3, MVP.md §51.18): read from the run as it is on disk, so the outcome written after a restart
// is the one written right after the run.

// runAnswer is the final answer of the completed run in the service directory dir whose workflow
// has no implement, as the run prints it at its end (action.Dispatcher.FinalAnswer over the
// artifacts it saved), with what looks like a secret redacted. It is "" for any other run, for one
// that left no answer and for one whose artifacts cannot be read.
func (r *listenRunner) runAnswer(key, dir string, run *domain.Run) string {
	if run == nil || run.Status != domain.RunCompleted || run.Workflow == nil || run.Workflow.Contains(domain.ActionImplement) {
		return ""
	}
	d := &action.Dispatcher{}
	if err := d.Restore(run, persistence.NewStore(filepath.Join(dir, runsBaseDir))); err != nil {
		r.logf("%s: cannot read the answer of run %s: %s", key, run.ID, firstLineOf(err.Error()))
		return ""
	}
	answer := d.FinalAnswer(run)
	if strings.TrimSpace(answer) == "" {
		return ""
	}
	return secretscan.Redact(answer)
}

// workflowStages are the stages run's workflow runs, in its order.
func workflowStages(run *domain.Run) []domain.Stage {
	if run == nil || run.Workflow == nil {
		return nil
	}
	var stages []domain.Stage
	for _, st := range domain.StageOrder() {
		if a, ok := st.Action(); ok && run.Workflow.Contains(a) {
			stages = append(stages, st)
		}
	}
	return stages
}
