package provider_test

import (
	"testing"

	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/provider/antigravity"
	"github.com/kasorse/orch/internal/provider/claude"
	"github.com/kasorse/orch/internal/provider/codex"
)

func TestRegistry_ReportsCost(t *testing.T) {
	registry := provider.NewRegistry()
	registry.Register(provider.Claude, claude.New(nil))
	registry.Register(provider.Codex, codex.New(nil))
	registry.Register(provider.Antigravity, antigravity.New(nil))

	for id, want := range map[string]bool{"claude": true, "codex": false, "antigravity": false, "unregistered": false} {
		if got := registry.ReportsCost(id, "any-model"); got != want {
			t.Errorf("ReportsCost(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestCostReporter_OnlyClaudeImplementsIt(t *testing.T) {
	if _, ok := provider.Client(claude.New(nil)).(provider.CostReporter); !ok {
		t.Error("claude.Client is not a provider.CostReporter")
	}
	if _, ok := provider.Client(codex.New(nil)).(provider.CostReporter); ok {
		t.Error("codex.Client must not be a provider.CostReporter")
	}
	if _, ok := provider.Client(antigravity.New(nil)).(provider.CostReporter); ok {
		t.Error("antigravity.Client must not be a provider.CostReporter")
	}
}
