package listener

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kasorse/orch/internal/domain"
)

// ErrStageLabels is a ticket whose labels of listener.labels.stages choose different stage sets
// (specs/listener-ticket/SPEC.md §0 D4): it is not run, and ends blocked with a comment naming them.
var ErrStageLabels = errors.New("the labels choose different stages")

// Stages is the stage set the ticket's labels choose from the table of listener.labels.stages
// (specs/listener-ticket/SPEC.md §2.2), in the workflow's order: nil when no label is in the table
// (the decided run, as before); the label's set for one; the same set for several that agree; and
// ErrStageLabels, naming every such label with its set, for several that do not. Labels are
// compared as Jira gives them, case and all.
func Stages(labels []string, table map[string][]domain.Stage) ([]domain.Stage, error) {
	var named []string
	for _, l := range labels {
		if _, ok := table[l]; ok && !slices.Contains(named, l) {
			named = append(named, l)
		}
	}
	if len(named) == 0 {
		return nil, nil
	}
	slices.Sort(named)
	set := OrderedStages(table[named[0]])
	conflict := false
	for _, l := range named[1:] {
		if !slices.Equal(set, OrderedStages(table[l])) {
			conflict = true
		}
	}
	if !conflict {
		return set, nil
	}
	parts := make([]string, 0, len(named))
	for _, l := range named {
		parts = append(parts, fmt.Sprintf("%s (%s)", l, stageNames(OrderedStages(table[l]))))
	}
	return nil, fmt.Errorf("%w: %s; keep one of them, or labels with the same stages", ErrStageLabels, strings.Join(parts, ", "))
}

// OrderedStages is the set of stages in the workflow's order, each once; an unknown stage is left out.
func OrderedStages(stages []domain.Stage) []domain.Stage {
	var out []domain.Stage
	for _, st := range domain.StageOrder() {
		if slices.Contains(stages, st) {
			out = append(out, st)
		}
	}
	return out
}

func stageNames(stages []domain.Stage) string {
	names := make([]string, len(stages))
	for i, st := range stages {
		names[i] = string(st)
	}
	return strings.Join(names, ", ")
}
