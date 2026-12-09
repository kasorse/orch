package listener

import (
	"strings"
	"testing"
	"time"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

// Every row of SPEC §2.3's exit table.
func TestCheckVerdict(t *testing.T) {
	tests := []struct {
		exit     int
		timedOut bool
		want     CheckState
	}{
		{0, false, CheckGreen},
		{1, false, CheckRed},
		{2, false, CheckReport},
		{-1, false, CheckReport},
		{127, false, CheckReport},
		{137, false, CheckReport},
		{0, true, CheckReport},
		{1, true, CheckReport},
		{-1, true, CheckReport},
	}
	for _, tt := range tests {
		if got := CheckVerdict(tt.exit, tt.timedOut); got != tt.want {
			t.Errorf("CheckVerdict(%d, %v) = %s, want %s", tt.exit, tt.timedOut, got, tt.want)
		}
	}
	if r := CheckReason(2, false, time.Hour); !strings.Contains(r, "exited with 2") {
		t.Errorf("reason = %q", r)
	}
	if r := CheckReason(0, true, 30*time.Minute); !strings.Contains(r, "30m0s") {
		t.Errorf("reason = %q", r)
	}
}

func TestParseTestID(t *testing.T) {
	ok := []string{
		"pmc-test-module/src/test/java/api_tests/x/FooTests.java#bar",
		"FooTests.java#_bar1",
		"a/b/c.kt#" + strings.Repeat("m", 128),
	}
	for _, s := range ok {
		id, err := ParseTestID(s)
		if err != nil {
			t.Errorf("ParseTestID(%q): %v", s, err)
			continue
		}
		if id.String() != s {
			t.Errorf("String() = %q, want %q", id.String(), s)
		}
	}
	bad := []string{
		"",
		"FooTests.java",
		"#bar",
		"FooTests.java#",
		"FooTests.java#1bar",
		"FooTests.java#bar-baz",
		"FooTests.java#bar#baz",
		"FooTests.java#" + strings.Repeat("m", 129),
		"/abs/FooTests.java#bar",
		"../FooTests.java#bar",
		"a/./FooTests.java#bar",
		"a//FooTests.java#bar",
		"a\\FooTests.java#bar",
		"a b/FooTests.java#bar",
		"a,b/FooTests.java#bar",
		"a/FooTests.java\n#bar",
		strings.Repeat("a", 513) + "#bar",
	}
	for _, s := range bad {
		if _, err := ParseTestID(s); err == nil {
			t.Errorf("ParseTestID(%q) accepted", s)
		}
		if ValidTestID(s) {
			t.Errorf("ValidTestID(%q) = true", s)
		}
	}
	if v := AcceptanceTestsValue([]string{"a/B.java#x", "a/B.java#y"}); v != "a/B.java#x,a/B.java#y" {
		t.Errorf("value = %q", v)
	}
}

func TestAcceptanceWanted(t *testing.T) {
	when := []string{"ai-qa", "ai-e2e"}
	switch {
	case !AcceptanceWanted([]string{"ai-run", "ai-qa"}, when):
		t.Error("a ticket with ai-qa wants acceptance")
	case AcceptanceWanted([]string{"ai-run", "AI-QA"}, when):
		t.Error("labels are compared as Jira keeps them")
	case AcceptanceWanted([]string{"ai-run"}, when), AcceptanceWanted(nil, when), AcceptanceWanted([]string{"ai-qa"}, nil):
		t.Error("no label of when, no acceptance")
	}
}

func validAcceptance() *Acceptance {
	return &Acceptance{
		Project: "HnBI/pim/pim-qa", Service: "pim-qa", Branch: "PMC-1522-core-qa", SHA: testSHA, MRIID: 41,
		Tests: []string{"pmc-test-module/src/test/java/api_tests/x/FooTests.java#bar"}, Phase: AcceptanceChecking, Fixes: 1,
	}
}

func TestStateAcceptanceRoundTrip(t *testing.T) {
	s := validState()
	e := s.Tickets["PAY-12"]
	e.Acceptance = validAcceptance()
	s.Tickets["PAY-12"] = e
	data, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseState(data)
	if err != nil {
		t.Fatalf("ParseState: %v\n%s", err, data)
	}
	a := got.Tickets["PAY-12"].Acceptance
	if a == nil || a.SHA != testSHA || a.MRIID != 41 || a.Phase != AcceptanceChecking || a.Fixes != 1 || len(a.Tests) != 1 || a.Branch != "PMC-1522-core-qa" {
		t.Errorf("round trip = %+v\n%s", a, data)
	}

	// A write step in progress: nothing of the push yet.
	e.Acceptance = &Acceptance{Project: "HnBI/pim/pim-qa", Service: "pim-qa", Phase: AcceptanceWriting}
	s.Tickets["PAY-12"] = e
	if _, err := s.Marshal(); err != nil {
		t.Errorf("a writing entry: %v", err)
	}

	// An older state has none, and is written back without it.
	old := `{"v":1,"tickets":{"PAY-1":{"phase":"finished","attempts":1,"outcome":"done","service":"billing"}}}`
	st, err := ParseState([]byte(old))
	if err != nil || st.Tickets["PAY-1"].Acceptance != nil {
		t.Fatalf("an old state = %+v, %v", st.Tickets["PAY-1"], err)
	}
	if data, err := st.Marshal(); err != nil || strings.Contains(string(data), "acceptance") {
		t.Errorf("an old state written back = %s, %v", data, err)
	}
}

func TestStateAcceptanceRefused(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(e *Entry)
		want   string
	}{
		{"bad project", func(e *Entry) { e.Acceptance.Project = "pim-qa" }, "project"},
		{"dot segment", func(e *Entry) { e.Acceptance.Project = "HnBI/../pim-qa" }, "project"},
		{"bad service", func(e *Entry) { e.Acceptance.Service = "pim qa" }, "service"},
		{"the ticket's own service", func(e *Entry) { e.Acceptance.Service = "billing" }, "own service"},
		{"bad phase", func(e *Entry) { e.Acceptance.Phase = "fixing" }, "phase"},
		{"bad branch", func(e *Entry) { e.Acceptance.Branch = "-x" }, "branch"},
		{"bad sha", func(e *Entry) { e.Acceptance.SHA = "HEAD" }, "sha"},
		{"negative iid", func(e *Entry) { e.Acceptance.MRIID = -1 }, "mr_iid"},
		{"too many fixes", func(e *Entry) { e.Acceptance.Fixes = MaxAcceptanceFixes + 1 }, "fixes"},
		{"bad test", func(e *Entry) { e.Acceptance.Tests = []string{"Foo.java"} }, "tests[0]"},
		{"a test twice", func(e *Entry) { e.Acceptance.Tests = append(e.Acceptance.Tests, e.Acceptance.Tests[0]) }, "twice"},
		{"checking without tests", func(e *Entry) { e.Acceptance.Tests = nil }, "checking needs"},
		{"checking without sha", func(e *Entry) { e.Acceptance.SHA = "" }, "checking needs"},
		{"fixing without a fix counted", func(e *Entry) { e.Acceptance.Fixing, e.Acceptance.Fixes = true, 0 }, "fixing goes with"},
		{"fixing while writing", func(e *Entry) {
			e.Acceptance.Fixing, e.Acceptance.Fixes, e.Acceptance.Phase = true, 1, AcceptanceWriting
		}, "fixing goes with"},
		{"a plan", func(e *Entry) {
			*e = Entry{Phase: PhaseClaimed, Kind: KindPlan, Acceptance: e.Acceptance}
		}, "a plan has no acceptance"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validState()
			e := s.Tickets["PAY-12"]
			e.Acceptance = validAcceptance()
			tt.mutate(&e)
			s.Tickets["PAY-12"] = e
			if _, err := s.Marshal(); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Marshal = %v, want an error with %q", err, tt.want)
			}
		})
	}
	// An unknown key in the entry is refused on load.
	bad := `{"v":1,"tickets":{"PAY-1":{"phase":"claimed","attempts":0,"acceptance":{"project":"a/b","service":"b","phase":"writing","log":"x"}}}}`
	if _, err := ParseState([]byte(bad)); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Errorf("an unknown key: %v", err)
	}
}

// The fix run's requirement and the notes of a review round's check (SPEC §4, Q2): Go's words, the
// tests by name, a run's text quoted so that no line of it is a quick action.
func TestAcceptanceFixAndReviewTexts(t *testing.T) {
	tests := []string{"src/test/FooTests.java#bar", "src/test/FooTests.java#qux"}
	if got := AcceptanceFixRequirement(tests); !strings.Contains(got, "deployed branch: src/test/FooTests.java#bar, src/test/FooTests.java#qux. ") ||
		!strings.Contains(got, "The tests are not yours to change.") {
		t.Errorf("requirement = %q", got)
	}
	// The update of the tests' merge request says it was restarted only after ai-restart.
	if got := AcceptanceRewriteRequirement("PAY-1", true); !strings.HasPrefix(got, "The ticket PAY-1 was restarted. Bring") {
		t.Errorf("rewrite after ai-restart = %q", got)
	}
	if got := AcceptanceRewriteRequirement("PAY-1", false); strings.Contains(got, "restarted") ||
		!strings.HasPrefix(got, "The ticket PAY-1 is taken up again; an earlier write step left") || !strings.Contains(got, "in acceptance_tests.") {
		t.Errorf("rewrite after a write step that did not finish = %q", got)
	}
	if got := ReviewAcceptance(CheckGreen, "PAY-1-x", "", 0, tests); !strings.HasPrefix(got, "The acceptance tests pass against the deployed branch PAY-1-x") {
		t.Errorf("green note = %q", got)
	}
	if got := ReviewAcceptance(CheckRed, "PAY-1-x", "", 1, tests); !strings.Contains(got, "after 1 fix attempt(s):") || !strings.Contains(got, "\n- `src/test/FooTests.java#qux`") {
		t.Errorf("red note = %q", got)
	}
	if got := ReviewAcceptance(CheckReport, "", "the check command exited with 2\n/close", 0, nil); !strings.Contains(got, "\n> the check command exited with 2\n> /close") {
		t.Errorf("report note = %q", got)
	}
	if got := ReviewAcceptanceUnchanged("the test contradicts the ticket\n/merge", tests); strings.Contains(got, "\n/merge") || !strings.Contains(got, "> the test contradicts the ticket /merge") {
		t.Errorf("unchanged note = %q", got)
	}
	body := AcceptanceUnchanged(func(s string) string { return s }, "expects 201", tests)
	if len(body) != 5 || !strings.Contains(body[1], "The run says: expects 201") || body[3] != "# src/test/FooTests.java#bar" {
		t.Errorf("unchanged comment = %q", body)
	}
}

func TestAcceptanceComments(t *testing.T) {
	esc := func(s string) string { return strings.ReplaceAll(s, "_", `\_`) }
	tests := []string{"src/test/api_tests/FooTests.java#bar_baz", "src/test/api_tests/FooTests.java#qux"}

	written := strings.Join(AcceptanceWritten(esc, "HnBI/pim/pim-qa", "PMC-1522-core_qa", "[!41|https://gitlab.corp/HnBI/pim/pim-qa/-/merge_requests/41]", tests), "\n")
	for _, want := range []string{"2 method(s)", "HnBI/pim/pim-qa", `PMC-1522-core\_qa`, "draft merge request [!41|", `# src/test/api\_tests/FooTests.java#bar\_baz`} {
		if !strings.Contains(written, want) {
			t.Errorf("written comment lacks %q:\n%s", want, written)
		}
	}
	if w := AcceptanceWritten(esc, "a/b", "x", "", tests[:1]); strings.Contains(w[0], "merge request") {
		t.Errorf("no link, no merge request: %q", w[0])
	}

	red := strings.Join(AcceptanceRedFirst(esc, "PMC-1522-core-qa", tests), "\n")
	if !strings.Contains(red, "pass without the change") || !strings.Contains(red, "#qux") {
		t.Errorf("red-first comment:\n%s", red)
	}

	failed := strings.Join(AcceptanceRed(esc, "PMC-1522-srp", 2, tests), "\n")
	if !strings.Contains(failed, "after 2 fix attempt(s)") || !strings.Contains(failed, "PMC-1522-srp") || !strings.Contains(failed, "#qux") {
		t.Errorf("red comment:\n%s", failed)
	}
	if f := AcceptanceRed(esc, "b", 0, tests); strings.Contains(f[0], "attempt") {
		t.Errorf("no fix, no attempts: %q", f[0])
	}

	report := strings.Join(AcceptanceReport(esc, CheckReason(2, false, 0)), "\n")
	if !strings.Contains(report, "could not judge") || !strings.Contains(report, "exited with 2") || !strings.Contains(report, "No fix") {
		t.Errorf("report comment:\n%s", report)
	}

	done := strings.Join(AcceptanceDone(esc, "[!7|https://gitlab.corp/s/-/merge_requests/7]", "[!41|https://gitlab.corp/q/-/merge_requests/41]", tests), "\n")
	for _, want := range []string{"[!7|", "[!41|", "Draft", "#qux"} {
		if !strings.Contains(done, want) {
			t.Errorf("done comment lacks %q:\n%s", want, done)
		}
	}
}
