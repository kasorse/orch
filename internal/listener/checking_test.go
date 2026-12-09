package listener

import (
	"strings"
	"testing"
	"time"
)

// The phase of a ticket whose acceptance tests are checked after its green pipeline
// (specs/acceptance/SPEC.md §2.3).
func TestPhaseChecking(t *testing.T) {
	for _, p := range [][2]Phase{
		{PhaseWatching, PhaseChecking}, {PhaseChecking, PhaseWatching}, {PhaseChecking, PhaseFinished},
		{PhaseChecking, PhaseReviewing}, {PhaseChecking, PhaseRunning},
	} {
		if !p[0].CanAdvance(p[1]) {
			t.Errorf("%s -> %s should be allowed", p[0], p[1])
		}
	}
	for _, p := range [][2]Phase{{PhaseRunning, PhaseChecking}, {PhaseChecking, PhaseClaiming}, {PhaseFinished, PhaseChecking}} {
		if p[0].CanAdvance(p[1]) {
			t.Errorf("%s -> %s should be refused", p[0], p[1])
		}
	}

	acc := Acceptance{Project: "g/qa/pim-qa", Service: "pim-qa", Branch: "PAY-1-core-qa", SHA: strings.Repeat("a", 40),
		Base: strings.Repeat("b", 40), MRIID: 3, Tests: []string{"src/FooTests.java#createsAttribute"}, Phase: AcceptanceChecking}
	entry := func(a *Acceptance) Entry {
		return Entry{Phase: PhaseChecking, Service: "billing", Pipeline: &Watch{Project: "acme/billing", IID: 7, Since: time.Now()}, Acceptance: a}
	}
	if err := entry(&acc).validate(); err != nil {
		t.Fatalf("a checking entry: %v", err)
	}
	writing := acc
	writing.Phase = AcceptanceWriting
	badBase := acc
	badBase.Base = "main"
	for name, c := range map[string]struct {
		e    Entry
		want string
	}{
		"no acceptance":  {entry(nil), "a checking ticket needs"},
		"still writing":  {entry(&writing), "a checking ticket needs"},
		"no pipeline":    {Entry{Phase: PhaseChecking, Service: "billing", Acceptance: &acc}, "a checking ticket needs"},
		"base not a sha": {entry(&badBase), `base "main" is not a commit id`},
	} {
		if err := c.e.validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
