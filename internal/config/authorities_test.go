package config

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/provider/antigravity"
	"github.com/kasorse/orch/internal/provider/claude"
	"github.com/kasorse/orch/internal/provider/codex"
)

// fakeAuthorityChecker supports every authority for the listed providers and nothing for
// the rest. It records each question, so tests can see which routes were checked.
type fakeAuthorityChecker struct {
	supported map[string]bool
	asked     []string
}

func (f *fakeAuthorityChecker) Supports(providerID string, a domain.Authority) bool {
	f.asked = append(f.asked, providerID+":"+string(a))
	return f.supported[providerID]
}

func claudeOnlyConfig() Config {
	cfg := validConfig()
	cfg.Actions.Research.Provider = "claude"
	cfg.Actions.Review.Provider = "claude"
	return cfg
}

func TestValidateAuthorities_AllSupported(t *testing.T) {
	checker := &fakeAuthorityChecker{supported: map[string]bool{"claude": true}}
	if err := ValidateAuthorities(claudeOnlyConfig(), checker); err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
}

// TestValidateAuthorities_AsksEveryRoute pins the route -> authority mapping the check
// uses: the fixed action table, and AuthorityNone for the translator and an LLM decision
// provider.
func TestValidateAuthorities_AsksEveryRoute(t *testing.T) {
	cfg := claudeOnlyConfig()
	cfg.Decision.Provider = "claude"
	cfg.Decision.Model = "haiku"
	checker := &fakeAuthorityChecker{supported: map[string]bool{"claude": true}}
	if err := ValidateAuthorities(cfg, checker); err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	want := []string{
		"claude:web",  // research
		"claude:read", // investigate
		"claude:edit", // implement
		"claude:read", // review
		"claude:none", // translation
		"claude:none", // decision
	}
	if strings.Join(checker.asked, " ") != strings.Join(want, " ") {
		t.Errorf("asked %v, want %v", checker.asked, want)
	}
}

func TestValidateAuthorities_JevDecisionNeedsNoProvider(t *testing.T) {
	checker := &fakeAuthorityChecker{supported: map[string]bool{"claude": true}}
	if err := ValidateAuthorities(claudeOnlyConfig(), checker); err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	for _, q := range checker.asked {
		if strings.HasPrefix(q, "jev:") {
			t.Errorf("the Jev decision provider makes no CLI call, but was checked: %v", checker.asked)
		}
	}
}

func TestValidateAuthorities_UnsupportedRoute(t *testing.T) {
	checker := &fakeAuthorityChecker{supported: map[string]bool{"claude": true}}
	cfg := validConfig()
	cfg.Actions.Research.Provider = "codex" // research -> codex (web), review -> codex (read)
	err := ValidateAuthorities(cfg, checker)

	var authErr *apperr.AuthorityError
	if !errors.As(err, &authErr) {
		t.Fatalf("expected *apperr.AuthorityError, got %T: %v", err, err)
	}
	msg := err.Error()
	for _, want := range []string{
		`provider "codex" cannot enforce the "web" authority required by "research"`,
		`provider "codex" cannot enforce the "read" authority required by "review"`,
		"remedy: route review to a provider that supports it: claude (actions.review.provider: claude)",
		"remedy: route research to a provider that supports it: claude (actions.research.provider: claude)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected message to contain %q, got:\n%s", want, msg)
		}
	}
}

func TestValidateAuthorities_UnsupportedTranslationAndDecision(t *testing.T) {
	cfg := claudeOnlyConfig()
	cfg.Translation.Provider = "codex"
	cfg.Decision.Provider = "codex"
	cfg.Decision.Model = "gpt"
	checker := &fakeAuthorityChecker{supported: map[string]bool{"claude": true}}
	msg := ValidateAuthorities(cfg, checker).Error()
	for _, want := range []string{
		`provider "codex" cannot enforce the "none" authority required by "translation"`,
		"(translation.provider: claude)",
		`provider "codex" cannot enforce the "none" authority required by "decision"`,
		"(decision.provider: claude)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected message to contain %q, got:\n%s", want, msg)
		}
	}
}

// The clarify step runs with AuthorityNone, like the translator, and only while it is enabled.
func TestValidateAuthorities_ClarifyRoute(t *testing.T) {
	cfg := claudeOnlyConfig()
	cfg.Clarify = clarifyRoute()
	checker := &fakeAuthorityChecker{supported: map[string]bool{"claude": true}}
	if err := ValidateAuthorities(cfg, checker); err != nil {
		t.Fatalf("expected no error, got: %v", err)
	}
	want := []string{"claude:web", "claude:read", "claude:edit", "claude:read", "claude:none", "claude:none"}
	if strings.Join(checker.asked, " ") != strings.Join(want, " ") {
		t.Errorf("asked %v, want %v (translation, then clarify, both none)", checker.asked, want)
	}

	cfg.Clarify.Provider = "codex"
	msg := ValidateAuthorities(cfg, checker).Error()
	for _, want := range []string{
		`provider "codex" cannot enforce the "none" authority required by "clarify"`,
		"(clarify.provider: claude)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("expected message to contain %q, got:\n%s", want, msg)
		}
	}

	cfg.Clarify.Enabled = boolPtr(false)
	if err := ValidateAuthorities(cfg, checker); err != nil {
		t.Errorf("a disabled clarify step is not checked: %v", err)
	}
	if got := ProvidersInUse(cfg); !slices.Equal(got, []string{"claude"}) {
		t.Errorf("a disabled clarify step routes no provider: %v", got)
	}
	cfg.Clarify.Enabled = nil
	if got := ProvidersInUse(cfg); !slices.Equal(got, []string{"claude", "codex"}) {
		t.Errorf("an enabled clarify step counts: %v", got)
	}
}

// TestValidateAuthorities_AntigravityEveryRoute asks the real adapter: antigravity enforces every
// authority (specs/antigravity/SPEC.md §1.4), so every route to it passes - the four actions, the
// translator, the clarify step and the decision provider.
func TestValidateAuthorities_AntigravityEveryRoute(t *testing.T) {
	cfg := validConfig()
	for _, a := range []*ActionConfig{&cfg.Actions.Research, &cfg.Actions.Investigate, &cfg.Actions.Implement, &cfg.Actions.Review} {
		a.Provider = "antigravity"
	}
	cfg.Translation.Provider = "antigravity"
	cfg.Clarify = clarifyRoute()
	cfg.Clarify.Provider = "antigravity"
	cfg.Decision.Provider, cfg.Decision.Model = "antigravity", "flash"
	registry := provider.NewRegistry()
	registry.Register(provider.Antigravity, antigravity.New(&execution.FakeProcessExecutor{}))
	if err := ValidateAuthorities(cfg, registry); err != nil {
		t.Errorf("every route to antigravity must pass: %v", err)
	}
}

func TestValidateAuthorities_NoProviderCanEnforce(t *testing.T) {
	checker := &fakeAuthorityChecker{supported: map[string]bool{}}
	msg := ValidateAuthorities(claudeOnlyConfig(), checker).Error()
	if !strings.Contains(msg, `no supported provider can enforce "edit" yet`) {
		t.Errorf("unexpected message:\n%s", msg)
	}
}

// TestValidateAuthorities_ExampleConfig runs the example config against the real adapters'
// declarations: it is the config most likely to be copied, so it must pass the check.
func TestValidateAuthorities_ExampleConfig(t *testing.T) {
	cfg, err := Load("../../orchestrator.example.yaml")
	if err != nil {
		t.Fatalf("load example: %v", err)
	}
	exec := &execution.FakeProcessExecutor{}
	registry := provider.NewRegistry()
	registry.Register(provider.Claude, claude.New(exec))
	registry.Register(provider.Codex, codex.New(exec))
	registry.Register(provider.Antigravity, antigravity.New(exec))
	if err := ValidateAuthorities(cfg, registry); err != nil {
		t.Errorf("orchestrator.example.yaml must pass ValidateAuthorities: %v", err)
	}
}

func TestProvidersInUse(t *testing.T) {
	cfg := validConfig()
	cfg.Actions.Investigate.Provider, cfg.Actions.Implement.Provider = "antigravity", "antigravity"
	cfg.Translation.Provider = "claude"
	got := ProvidersInUse(cfg)
	if want := []string{"antigravity", "claude", "codex"}; !slices.Equal(got, want) {
		t.Errorf("ProvidersInUse = %v, want %v", got, want)
	}
	// A provider routed only for translation still counts.
	only := validConfig()
	only.Actions = ActionsConfig{}
	only.Translation.Provider = "claude"
	if got := ProvidersInUse(only); !slices.Equal(got, []string{"claude"}) {
		t.Errorf("translation only: %v", got)
	}
}
