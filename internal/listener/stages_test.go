package listener

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kasorse/orch/internal/domain"
)

func TestStages(t *testing.T) {
	table := map[string][]domain.Stage{
		"ai-explain":  {domain.StageInvestigation},
		"ai-research": {domain.StageInvestigation, domain.StageResearch},
		"ai-quick":    {domain.StageTesting, domain.StageDevelopment},
		"ai-quick2":   {domain.StageDevelopment, domain.StageTesting},
	}
	tests := []struct {
		name    string
		labels  []string
		want    []domain.Stage
		errHas  []string
		wantErr bool
	}{
		{name: "none", labels: []string{"ai-run", "service:web"}},
		{name: "no labels", labels: nil},
		{name: "one", labels: []string{"ai-run", "ai-research"}, want: []domain.Stage{domain.StageResearch, domain.StageInvestigation}},
		{name: "one twice", labels: []string{"ai-explain", "ai-explain"}, want: []domain.Stage{domain.StageInvestigation}},
		{name: "same set", labels: []string{"ai-quick2", "ai-quick"}, want: []domain.Stage{domain.StageDevelopment, domain.StageTesting}},
		{name: "case differs", labels: []string{"AI-EXPLAIN"}},
		{name: "conflict", labels: []string{"ai-quick", "ai-explain", "ai-run"}, wantErr: true,
			errHas: []string{"ai-explain (investigation)", "ai-quick (development, testing)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Stages(tt.labels, table)
			if tt.wantErr {
				if !errors.Is(err, ErrStageLabels) || got != nil {
					t.Fatalf("Stages = %v, %v, want ErrStageLabels", got, err)
				}
				for _, s := range tt.errHas {
					if !strings.Contains(err.Error(), s) {
						t.Errorf("error %q does not name %q", err, s)
					}
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("Stages = %v, %v, want %v", got, err, tt.want)
			}
		})
	}
	if got, err := Stages([]string{"ai-explain"}, nil); got != nil || err != nil {
		t.Errorf("without a table: %v, %v", got, err)
	}
}
