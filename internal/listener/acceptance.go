package listener

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

// The acceptance tests of a ticket (specs/acceptance/SPEC.md): written first by a run in the tests'
// repository, run by Go against the deployed change after the service's pipeline is green. This
// file is the pure part: the entry, the choice of a ticket, the verdict table, the test names and
// the comments. Nothing here runs anything.

// MaxAcceptanceFixes is the most acceptance fix runs one ticket gets (acceptance.max_fixes).
const MaxAcceptanceFixes = 5

// MaxAcceptanceTests bounds the test methods one write step may report.
const MaxAcceptanceTests = 64

// AcceptancePhase is where a ticket's acceptance tests are (SPEC §2).
type AcceptancePhase string

const (
	// AcceptanceWriting: the write run in the tests' repository goes, or the red-first check.
	AcceptanceWriting AcceptancePhase = "writing"
	// AcceptanceChecking: the tests are written; they are checked after each green pipeline.
	AcceptanceChecking AcceptancePhase = "checking"
)

// Acceptance is Entry.Acceptance (SPEC §5).
type Acceptance struct {
	// Project and Service are the tests' repository and its service (the path's last segment).
	Project string `json:"project"`
	Service string `json:"service"`
	// Branch, SHA and MRIID are the write run's push: its branch, the commit the check runs at and
	// the Draft merge request it opened (0 while unknown).
	Branch string `json:"branch,omitempty"`
	SHA    string `json:"sha,omitempty"`
	MRIID  int    `json:"mr_iid,omitempty"`
	// Base is the commit the write run started from: the tests' diff the service's run is given is
	// Base..SHA (SPEC §2.2). "" in an entry written before it was kept.
	Base string `json:"base,omitempty"`
	// Tests are the methods the write run reported and Go checked, each <path>#<method> (SPEC §3).
	Tests []string        `json:"tests,omitempty"`
	Phase AcceptancePhase `json:"phase"`
	// Fixes are the acceptance fix runs started for the ticket (SPEC §4): counted in
	// acceptance.max_fixes, never in listener.max_attempts nor listener.pipeline.max_fixes.
	Fixes int `json:"fixes,omitempty"`
	// Fixing is set from the red check that made an acceptance fix due (SPEC §4) until its run ends:
	// while the ticket watches, the loop is to start the fix; while it runs, what ends it is judged as
	// an acceptance fix, a restart included.
	Fixing bool `json:"fixing,omitempty"`
}

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func (a Acceptance) validate() error {
	switch {
	case len(a.Project) > 255 || !projectPattern.MatchString(a.Project) || hasDotSegment(a.Project):
		return fmt.Errorf("project %q is not <group>/<path>", a.Project)
	case !ValidService(a.Service):
		return fmt.Errorf("service %q is not a service name", a.Service)
	case a.Phase != AcceptanceWriting && a.Phase != AcceptanceChecking:
		return fmt.Errorf("phase %q is not writing or checking", a.Phase)
	case a.Branch != "" && !domain.ValidBranchName(a.Branch):
		return fmt.Errorf("branch %q is not a branch name", a.Branch)
	case a.SHA != "" && !shaPattern.MatchString(a.SHA):
		return fmt.Errorf("sha %q is not a commit id", a.SHA)
	case a.Base != "" && !shaPattern.MatchString(a.Base):
		return fmt.Errorf("base %q is not a commit id", a.Base)
	case a.MRIID < 0:
		return errors.New("mr_iid is negative")
	case a.Fixes < 0 || a.Fixes > MaxAcceptanceFixes:
		return fmt.Errorf("fixes %d outside 0..%d", a.Fixes, MaxAcceptanceFixes)
	case len(a.Tests) > MaxAcceptanceTests:
		return fmt.Errorf("%d tests, at most %d", len(a.Tests), MaxAcceptanceTests)
	case a.Phase == AcceptanceChecking && (a.Branch == "" || a.SHA == "" || len(a.Tests) == 0):
		return errors.New("checking needs the branch, the sha and the tests")
	case a.Fixing && (a.Phase != AcceptanceChecking || a.Fixes == 0):
		return errors.New("fixing goes with checking and a fix counted")
	}
	for i, t := range a.Tests {
		if !ValidTestID(t) {
			return fmt.Errorf("tests[%d] %q is not <path>#<method>", i, t)
		}
		if slices.Contains(a.Tests[:i], t) {
			return fmt.Errorf("tests[%d] %q is listed twice", i, t)
		}
	}
	return nil
}

// AcceptanceWanted reports whether a ticket with labels wants acceptance tests: any label of when
// is on it (SPEC §2, O4). No model decides it.
func AcceptanceWanted(labels, when []string) bool {
	return slices.ContainsFunc(labels, func(l string) bool { return slices.Contains(when, l) })
}

// CheckState is Go's verdict on one run of acceptance.check.command (SPEC §2.3).
type CheckState string

const (
	// CheckGreen: the tests pass against the deployed branch.
	CheckGreen CheckState = "green"
	// CheckRed: the tests failed; the service is to be fixed.
	CheckRed CheckState = "red"
	// CheckReport: the check could not judge (no environment, no results, a build error, the
	// timeout); no fix follows.
	CheckReport CheckState = "report"
)

// CheckVerdict is the table of SPEC §2.3: exit 0 is green, exit 1 is red, anything else - or a
// check that ran past acceptance.check.timeout, whatever it exited with - is report. Only the exit
// code decides, never the output.
func CheckVerdict(exit int, timedOut bool) CheckState {
	switch {
	case timedOut:
		return CheckReport
	case exit == 0:
		return CheckGreen
	case exit == 1:
		return CheckRed
	}
	return CheckReport
}

// CheckReason is the Go-written reason of a check that is report: what the comment says instead of
// any of its output.
func CheckReason(exit int, timedOut bool, timeout time.Duration) string {
	if timedOut {
		return "the check ran longer than acceptance.check.timeout (" + timeout.String() + ")"
	}
	return fmt.Sprintf("the check command exited with %d, which is neither passed (0) nor failed tests (1)", exit)
}

// Bounds of a test's name (SPEC §3).
const (
	maxTestPath = 512
	// testMethodPattern is the method's pattern of SPEC §3.
	testMethodSource = `^[A-Za-z_][A-Za-z0-9_]{0,127}$`
)

var (
	testMethodPattern = regexp.MustCompile(testMethodSource)
	// testPathPattern is a repository-relative path of plain segments: no "#", ",", space or
	// backslash, so the joined list is a plain value.
	testPathPattern = regexp.MustCompile(`^[A-Za-z0-9_.+@-]+(/[A-Za-z0-9_.+@-]+)*$`)
)

// TestID is one test method the write step reported: a file of the tests' repository and a
// method in it.
type TestID struct {
	Path, Method string
}

// String is the test as the entry, the comments and ORCH_ACCEPTANCE_TESTS write it.
func (t TestID) String() string { return t.Path + "#" + t.Method }

// ParseTestID reads <path>#<method> (SPEC §3): path relative to the repository, with forward
// slashes, no "." or ".." segment, at most 512 bytes; method as testMethodSource. Whether the file
// is one the run changed and holds the method is checked against the run's diff, not here.
func ParseTestID(s string) (TestID, error) {
	path, method, ok := strings.Cut(s, "#")
	switch {
	case !ok:
		return TestID{}, fmt.Errorf("%q is not <path>#<method>", s)
	case path == "" || len(path) > maxTestPath || !testPathPattern.MatchString(path) || hasDotSegment(path):
		return TestID{}, fmt.Errorf("%q: the path must be relative to the repository, with / between plain segments (no . or ..), at most %d bytes", s, maxTestPath)
	case !testMethodPattern.MatchString(method):
		return TestID{}, fmt.Errorf("%q: the method must match %s", s, testMethodSource)
	}
	return TestID{Path: path, Method: method}, nil
}

// ValidTestID reports whether s parses as a TestID.
func ValidTestID(s string) bool {
	_, err := ParseTestID(s)
	return err == nil
}

// AcceptanceTestsValue is the value of ORCH_ACCEPTANCE_TESTS: the tests joined by ",".
func AcceptanceTestsValue(tests []string) string { return strings.Join(tests, ",") }

// testLines are the tests as a numbered list, escaped.
func testLines(esc Escape, tests []string) []string {
	out := make([]string, len(tests))
	for i, t := range tests {
		out[i] = "# " + esc(oneLine(t))
	}
	return out
}

// AcceptanceWritten is the comment at the write step's end (SPEC §6): how many methods, where, the
// tests' Draft merge request (link, "" while unknown) and the tests by name.
func AcceptanceWritten(esc Escape, project, branch, link string, tests []string) []string {
	head := fmt.Sprintf("Acceptance tests written: %d method(s) in %s, branch %s", len(tests), esc(oneLine(project)), esc(oneLine(branch)))
	if link != "" {
		head += ", draft merge request " + link
	}
	return append([]string{head + "."}, testLines(esc, tests)...)
}

// AcceptanceRedFirst is the comment of a ticket blocked because the new tests pass without the
// change (SPEC §2.1, Q1): they do not test it, and the service's run does not start.
func AcceptanceRedFirst(esc Escape, branch string, tests []string) []string {
	body := []string{
		"The acceptance tests pass without the change, so they do not test it; the service's run did not start.",
		"Correct the tests on branch " + esc(oneLine(branch)) + ", then move the ticket back to the queue. The tests:",
	}
	return append(body, testLines(esc, tests)...)
}

// AcceptanceRed is the comment of a ticket whose acceptance tests stay red against the deployed
// branch after fixes fix runs (SPEC §2.3): the tests by name, never a line of the check's output.
func AcceptanceRed(esc Escape, branch string, fixes int, tests []string) []string {
	head := "The acceptance tests failed against the deployed branch " + esc(oneLine(branch))
	if fixes > 0 {
		head += fmt.Sprintf(" after %d fix attempt(s)", fixes)
	}
	return append([]string{head + ":"}, testLines(esc, tests)...)
}

// AcceptanceReport is the comment of a check that could not judge (SPEC §2.3): Go's reason, no fix,
// and no output of the check (§7).
func AcceptanceReport(esc Escape, reason string) []string {
	return []string{
		"The acceptance check could not judge the change: " + text(esc, reason) + ".",
		"No fix was tried; the check's output stays with the listener.",
	}
}

// AcceptanceFixRequirement is the requirement of an acceptance fix run (SPEC §4), written by Go: the
// failed tests by name, which passed ValidTestID.
func AcceptanceFixRequirement(tests []string) string {
	return "The acceptance tests of this ticket failed against the deployed branch: " + strings.Join(tests, ", ") + ". " +
		"Change the service so that they pass. The tests are not yours to change. " +
		"If a failing test contradicts the ticket, change nothing and explain why."
}

// AcceptanceFixCriteria are the review criteria of an acceptance fix run: Go's, not the tests' list.
func AcceptanceFixCriteria() []string {
	return []string{
		"The service is changed so that the acceptance tests of the ticket pass against the deployed branch; no test is changed.",
		"If a failing test contradicts the ticket, nothing is changed and the reason is given.",
	}
}

// AcceptanceUnchanged is the comment of a ticket whose acceptance fix run changed nothing (SPEC §4,
// O3): the run judged a test, a person decides. summary is the run's own, made safe here.
func AcceptanceUnchanged(esc Escape, summary string, tests []string) []string {
	body := []string{"The acceptance fix run changed nothing, so a person decides: a failing test may contradict the ticket."}
	if strings.TrimSpace(summary) != "" {
		body = append(body, "The run says: "+text(esc, summary))
	}
	return append(append(body, "The tests:"), testLines(esc, tests)...)
}

// AcceptanceRewriteRequirement is the requirement of the write step while the tests' Draft merge
// request is open (SPEC Q4): a revise update of it, the ticket as it is now after it. restarted says
// it follows ai-restart; else the ticket is taken up again after a write step that pushed and did not
// finish, and nothing was restarted.
func AcceptanceRewriteRequirement(key string, restarted bool) string {
	head := "The ticket " + key + " is taken up again; an earlier write step left its end-to-end tests on this merge request's branch."
	if restarted {
		head = "The ticket " + key + " was restarted."
	}
	return head + " Bring the end-to-end tests on this merge request's branch in line with the ticket as it is now (below): " +
		"keep the earlier tests where they still hold, change or add what the ticket asks. Report every test method of this merge request " +
		"that proves the ticket in acceptance_tests."
}

// AcceptanceRewriteCriteria are the review criteria of that run.
func AcceptanceRewriteCriteria() []string {
	return []string{
		"The end-to-end tests on the branch prove the ticket as it is now.",
		"No existing test is weakened: no assertion removed, no matcher widened, no wait or retry added.",
		"acceptance_tests lists every test method of the merge request that proves the ticket.",
	}
}

// ReviewAcceptance is the note a review round's check leaves in the service's merge request (SPEC
// Q2): its verdict against the deployed branch, the tests by name, and for report Go's reason. Never
// a line of the check's output.
func ReviewAcceptance(state CheckState, branch, reason string, fixes int, tests []string) string {
	var b strings.Builder
	switch state {
	case CheckGreen:
		b.WriteString("The acceptance tests pass against the deployed branch " + oneLine(branch) + " after the change for the review comments.")
		return cutNote(b.String())
	case CheckRed:
		b.WriteString("The acceptance tests fail against the deployed branch " + oneLine(branch) + " after the change for the review comments")
		if fixes > 0 {
			fmt.Fprintf(&b, ", after %d fix attempt(s)", fixes)
		}
		b.WriteString(":\n")
	default:
		b.WriteString("The acceptance check could not judge the change for the review comments:\n\n" + quoteNote(reason) + "\n")
		return cutNote(b.String())
	}
	for _, t := range tests {
		b.WriteString("\n- `" + oneLine(t) + "`")
	}
	return cutNote(b.String())
}

// ReviewAcceptanceUnchanged is the note of a review round whose acceptance fix run changed nothing:
// the run's summary, quoted, and the tests by name.
func ReviewAcceptanceUnchanged(summary string, tests []string) string {
	var b strings.Builder
	b.WriteString("The acceptance tests fail after the change for the review comments, and the fix run changed nothing: a person decides.")
	if strings.TrimSpace(summary) != "" {
		b.WriteString("\n\n" + quoteNote(oneLine(summary)))
	}
	b.WriteString("\n")
	for _, t := range tests {
		b.WriteString("\n- `" + oneLine(t) + "`")
	}
	return cutNote(b.String())
}

// AcceptanceDone is the final comment of a ticket whose acceptance tests pass (SPEC §2.3, §6): both
// merge requests (links built by Go), and the tests by name. The tests' merge request stays a
// Draft for a person to mark ready.
func AcceptanceDone(esc Escape, serviceLink, testsLink string, tests []string) []string {
	body := []string{
		"Merge request " + serviceLink + ": the acceptance tests pass against its deployed branch.",
		"The tests' merge request " + testsLink + " stays a Draft: mark it ready when it is reviewed. The tests:",
	}
	return append(body, testLines(esc, tests)...)
}
