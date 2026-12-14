package jira

import (
	"encoding/json"
	"testing"
)

// A child can join only an active or a future sprint: active wins, closed ones are skipped.
func TestToSprint(t *testing.T) {
	for raw, want := range map[string]int{
		`null`:                        0,
		`[{"id":1,"state":"closed"}]`: 0,
		`[{"id":1,"state":"closed"},{"id":2,"state":"future"}]`:                           2,
		`[{"id":2,"state":"future"},{"id":3,"state":"active"}]`:                           3,
		`[{"id":1,"state":"closed"},{"id":3,"state":"ACTIVE"},{"id":4,"state":"future"}]`: 3,
	} {
		if got, detail := toSprint(json.RawMessage(raw), "customfield_1"); got != want || detail != "" {
			t.Errorf("toSprint(%s) = %d, %q; want %d", raw, got, detail, want)
		}
	}
	if _, detail := toSprint(json.RawMessage(`["com.atlassian.greenhopper.service.sprint.Sprint@1[id=1]"]`), "customfield_1"); detail == "" {
		t.Error("a Data Center sprint string was accepted")
	}
}
