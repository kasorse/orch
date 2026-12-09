package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// Run anyway (specs/slack-listener/SPEC.md §7.2): an overridden clarification names who let it go
// on, and only an overridden one does.
func TestClarification_Overridden(t *testing.T) {
	base := func() *Clarification {
		return &Clarification{
			Threshold: 0.8, Checks: []float64{0.42, 0.55}, Status: ClarityOverridden, OverriddenBy: "slack:U0123456789",
			Rounds: []ClarifyRound{{Kind: ClarifyRoundClarify, Mode: ClarifyAuto,
				Points: []ClarifyPoint{{Unclear: "locale", Question: "Which locale?"}}}},
		}
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("a valid overridden clarification is refused: %v", err)
	}
	data, _ := json.Marshal(base())
	if !strings.Contains(string(data), `"status":"overridden"`) || !strings.Contains(string(data), `"overridden_by":"slack:U0123456789"`) {
		t.Errorf("JSON = %s", data)
	}
	// A clarification that was not overridden has no key for it.
	plain := base()
	plain.Status, plain.OverriddenBy = ClarityUnclear, ""
	if data, _ := json.Marshal(plain); strings.Contains(string(data), "overridden_by") {
		t.Errorf("JSON of an unclear clarification = %s", data)
	}

	for name, mutate := range map[string]func(c *Clarification){
		"no overridden_by":          func(c *Clarification) { c.OverriddenBy = "" },
		"overridden_by not a ref":   func(c *Clarification) { c.OverriddenBy = "U0123456789" },
		"overridden_by with spaces": func(c *Clarification) { c.OverriddenBy = "slack:U01 x" },
		"overridden_by too long":    func(c *Clarification) { c.OverriddenBy = "slack:" + strings.Repeat("U", MaxOverriddenByBytes) },
		"overridden_by on clear":    func(c *Clarification) { c.Status, c.Checks[1] = ClarityClear, 0.9 },
		"overridden_by on unclear":  func(c *Clarification) { c.Status = ClarityUnclear },
		"overridden though clear":   func(c *Clarification) { c.Checks[1] = 0.8 },
		"disabled is decision-only": func(c *Clarification) { c.Status, c.OverriddenBy = ClarityDisabled, "" },
	} {
		c := base()
		mutate(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	if !ClarityOverridden.Valid() {
		t.Error("decision.json's clarity may record overridden")
	}
}

func TestSlackRef(t *testing.T) {
	ref := SlackRef{Channel: "C0123456789", TS: "1765270000.000100", User: "U0123456789"}
	if err := ref.Validate(); err != nil {
		t.Fatalf("a valid reference is refused: %v", err)
	}
	if got := ref.String(); got != "Slack message C0123456789/1765270000.000100 by U0123456789" {
		t.Errorf("String() = %q", got)
	}
	for _, bad := range []SlackRef{
		{Channel: "general", TS: ref.TS, User: ref.User},
		{Channel: ref.Channel, TS: "1765270000", User: ref.User},
		{Channel: ref.Channel, TS: ref.TS, User: "B0123"},
		{},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	// A Slack task has no Jira key.
	if key := (&TaskSource{Kind: TaskSourceSlack, Slack: &ref}).JiraKey(); key != "" {
		t.Errorf("JiraKey() = %q", key)
	}
}
