package app

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestWalkChecks(t *testing.T) {
	var ran []string
	step := func(name string, fail bool, needs ...string) check {
		return check{name: name, needs: needs, run: func(context.Context, *chain) (checkOutcome, error) {
			ran = append(ran, name)
			if fail {
				return checkOutcome{}, errors.New(name + " failed")
			}
			return checkOutcome{text: name}, nil
		}}
	}
	checks := []check{
		step("a", false),
		step("b", true, "a"),
		step("c", false, "b"),
		step("d", true, "a"),
		step("e", false, "c"),
		// A step that does not apply is hidden, not skipped, even when what it needs failed.
		{name: "f", needs: []string{"b"}, applies: func(*chain) bool { return false }, run: func(context.Context, *chain) (checkOutcome, error) {
			ran = append(ran, "f")
			return checkOutcome{}, nil
		}},
	}

	// A run's chain stops at the first failure and calls nothing after it (MVP.md §7).
	results, err := walkChecks(context.Background(), &chain{}, checks, true)
	if err == nil || err.Error() != "b failed" || !slices.Equal(ran, []string{"a", "b"}) || len(results) != 2 {
		t.Fatalf("stop at first: err %v, ran %v, %d results", err, ran, len(results))
	}

	// The doctor goes on: what needs a failure is skipped, naming the failure at its root.
	ran = nil
	results, err = walkChecks(context.Background(), &chain{}, checks, false)
	if err == nil || err.Error() != "b failed" || !slices.Equal(ran, []string{"a", "b", "d"}) {
		t.Fatalf("doctor: err %v, ran %v", err, ran)
	}
	var skipped []string
	for _, r := range results {
		if r.skippedBy != "" {
			skipped = append(skipped, r.name+"<"+r.skippedBy)
		}
		if r.name == "f" && (!r.outcome.hidden || r.skippedBy != "") {
			t.Errorf("f does not apply: want hidden, got %+v", r)
		}
	}
	if !slices.Equal(skipped, []string{"c<b", "e<b"}) {
		t.Errorf("skipped %v, want [c<b e<b]", skipped)
	}
}
