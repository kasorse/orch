package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kasorse/orch/internal/testutil/fakeexec"
)

// Acceptance (specs/acceptance/tasks/TASK-AC05-scenarios-docs.md): SPEC's PMC-1522 cycle end to end.
// The listener against the fake Jira, the fake CLIs and two GitLab projects: the service billing,
// the bare repository the pipeline scenarios use, and the tests' project pim-qa, a second bare
// repository the listener clones and pushes to over https (git http-backend behind a CONNECT proxy,
// since the listener accepts only an https origin for a project it names); the fake GitLab API
// serves the service's merge request and its pipelines. The check is a script that records what
// it got and exits with the number a file holds.

// The tests the write run reports: fixture.go is the file it changes, Add a method in it.
const acceptanceTest = "fixture.go#Add"

const acceptanceImplement = `{
  "summary": "wrote the end-to-end test of Add",
  "summary_short": "Test that Add adds",
  "changed_files": ["fixture.go"],
  "tests_added": [],
  "acceptance_tests": ["` + acceptanceTest + `"]
}`

// acceptanceEnv is a listener whose service billing has the acceptance section, with the ticket
// PAY-12 labelled ai-qa in its queue.
type acceptanceEnv struct {
	*listenEnv
	gl *fakeGitLabAPI
	// qaBare and qaProject are the tests' bare repository and its project path.
	qaBare, qaProject string
	// project is the service's project; target its default branch; branch the run's, once pushed.
	project, target, branch string
	// checkDir holds the check's script, the file its exit code is read from, and check.log.
	checkDir string
}

// newAcceptanceEnv makes the environment; maxFixes is acceptance.max_fixes.
func newAcceptanceEnv(t *testing.T, maxFixes int) *acceptanceEnv {
	t.Helper()
	gl := startGitLabAPI(t)
	qaBare, qaProject := startTestsProject(t)

	checkDir := t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s|%%s|%%s\n' "$ORCH_ACCEPTANCE_TESTS" "$ORCH_ACCEPTANCE_ENV" "$ORCH_TICKET" >> '%[1]s/check.log'
echo "FAILED fixture.go#Add: expected 5, got -1"
printf '%%s' "$QA_DB_PASSWORD" > '%[1]s/secret'
echo "connecting with $QA_DB_PASSWORD"
read -r code < '%[1]s/exit'
exit "$code"
`, checkDir)
	if err := os.WriteFile(filepath.Join(checkDir, "check.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	section := fmt.Sprintf(`
acceptance:
  when:
    labels: [ai-qa]
  project: %s
  check:
    command: "sh %s/check.sh"
    timeout: 1m
    env_pass: [QA_DB_PASSWORD]
  red_first: true
  max_fixes: %d
`, qaProject, checkDir, maxFixes)

	t.Setenv("QA_DB_PASSWORD", acceptanceSecret)
	env := newListenEnv(t, listenOptions{pPre: 0.85, pipeline: true,
		childOpts: []func(*configOptions){func(c *configOptions) { c.extraYAML += section }}})
	project := strings.TrimSuffix(strings.Trim(filepath.ToSlash(env.bare), "/"), ".git")
	if err := os.WriteFile(filepath.Join(env.bare, "merge-requests.project"), []byte(project+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeResponse(t, os.Getenv("FAKE_RESPONSES_DIR"), "implement", acceptanceImplement)
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing", "ai-qa")
	a := &acceptanceEnv{listenEnv: env, gl: gl, qaBare: qaBare, qaProject: qaProject, project: project,
		target: currentBranch(t, env.svc), checkDir: checkDir}
	return a
}

// acceptanceSecret is the value of the check's acceptance.check.env_pass variable.
const acceptanceSecret = "s3cr3t-db-value"

// exits sets the exit code of the next checks.
func (a *acceptanceEnv) exits(code int) {
	a.t.Helper()
	if err := os.WriteFile(filepath.Join(a.checkDir, "exit"), []byte(fmt.Sprintf("%d\n", code)), 0o644); err != nil {
		a.t.Fatal(err)
	}
}

// checks are the checks that ran, "tests|env|ticket" each.
func (a *acceptanceEnv) checks() []string {
	data, err := os.ReadFile(filepath.Join(a.checkDir, "check.log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		a.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// serviceBranch finds the branch the service's run pushed.
func (a *acceptanceEnv) serviceBranch() string {
	a.t.Helper()
	for _, b := range strings.Fields(remoteBranches(a.t, a.bare)) {
		if b != a.target {
			return b
		}
	}
	a.t.Fatalf("the service's remote has no branch of the run: %q", remoteBranches(a.t, a.bare))
	return ""
}

// publish makes the service's !1 in the fake API what its remote has, with the head pipeline id in
// status.
func (a *acceptanceEnv) publish(id int, status string) {
	a.t.Helper()
	if a.branch == "" {
		a.branch = a.serviceBranch()
	}
	sha, err := gitOutput(a.bare, "rev-parse", "refs/heads/"+a.branch)
	if err != nil {
		a.t.Fatal(err)
	}
	a.gl.addMR(a.project, 1, "opened", a.branch, a.target, sha, time.Now())
	a.gl.setPipeline(1, fmt.Sprintf(`{"id":%d,"status":%q}`, id, status))
}

// acceptanceItem is the part of the ticket's state entry these scenarios read.
type acceptanceItem struct {
	Phase      string `json:"phase"`
	Outcome    string `json:"outcome"`
	Attempts   int    `json:"attempts"`
	Acceptance *struct {
		Project string   `json:"project"`
		Service string   `json:"service"`
		Branch  string   `json:"branch"`
		SHA     string   `json:"sha"`
		MRIID   int      `json:"mr_iid"`
		Tests   []string `json:"tests"`
		Phase   string   `json:"phase"`
		Fixes   int      `json:"fixes"`
	} `json:"acceptance"`
}

func (a *acceptanceEnv) entry() acceptanceItem {
	a.t.Helper()
	data, err := os.ReadFile(filepath.Join(a.wd, ".orchestrator", "listener", "state.json"))
	if err != nil {
		a.t.Fatal(err)
	}
	var st struct {
		Tickets map[string]acceptanceItem `json:"tickets"`
	}
	if err := json.Unmarshal(data, &st); err != nil {
		a.t.Fatalf("state.json: %v\n%s", err, data)
	}
	return st.Tickets["PAY-12"]
}

// qaRuns are the runs in the tests' clone.
func (a *acceptanceEnv) qaRuns() []listenerRun { return a.runsIn(filepath.Join(a.wd, "pim-qa")) }

// listenUntil polls up to n times until done holds, and returns the last stderr.
func (a *acceptanceEnv) listenUntil(n int, done func() bool) string {
	a.t.Helper()
	stderr := ""
	for i := 0; i < n && !done(); i++ {
		stderr = mustListen(a.t, a.listenEnv)
	}
	return stderr
}

// written is the first poll: the write step in pim-qa, red first, then the service's run up to its
// merge request, which the fake API then knows with a green pipeline.
func (a *acceptanceEnv) written() {
	a.t.Helper()
	a.exits(1)
	stderr := mustListen(a.t, a.listenEnv)
	qa := a.qaRuns()
	if len(qa) != 1 || qa[0].MR == nil || qa[0].MR.State != "created" {
		a.t.Fatalf("tests' runs = %+v, want one that opened the tests' merge request\nstderr:\n%s", qa, stderr)
	}
	runs := a.runs()
	if len(runs) != 1 || runs[0].MR == nil || runs[0].MR.State != "created" {
		a.t.Fatalf("service runs = %+v, want one with its merge request\nstderr:\n%s", runs, stderr)
	}
	if got := a.checks(); len(got) != 1 || got[0] != acceptanceTest+"||PAY-12" {
		a.t.Fatalf("checks = %q, want the red-first one against the shared environment", got)
	}
	e := a.entry()
	if e.Phase != "watching" || e.Acceptance == nil || e.Acceptance.Phase != "checking" || e.Acceptance.Service != "pim-qa" ||
		e.Acceptance.Project != a.qaProject || e.Acceptance.MRIID != 1 || len(e.Acceptance.Tests) != 1 || e.Acceptance.Tests[0] != acceptanceTest {
		a.t.Fatalf("state after the write step = %+v (acceptance %+v)", e, e.Acceptance)
	}
	a.publish(61, "success")
}

// 1: green the first time. The tests are written first in pim-qa (a Draft merge request), red
// without the change; the service's run is given their diff as data; after its green pipeline the
// check runs against its branch and passes, and the ticket is done with both merge requests named.
func TestListenAcceptance_GreenFirstTime(t *testing.T) {
	a := newAcceptanceEnv(t, 2)
	a.written()

	// The tests' push opened a Draft: the one push option more than any listener merge request's.
	options := fakeexec.GitLabPushOptions(t, a.qaBare)
	if !containsString(options, "merge_request.create") || !containsString(options, "merge_request.draft") {
		t.Errorf("the tests' push options = %q, want a merge request opened as a Draft", options)
	}
	if options := fakeexec.GitLabPushOptions(t, a.bare); containsString(options, "merge_request.draft") {
		t.Errorf("the service's merge request was opened as a Draft: %q", options)
	}
	// The service's run never saw the tests' repository, only their diff as fenced text.
	service := a.runs()[0]
	assertContains(t, "the service's task", service.Task.Description, "Add() subtracts")
	if _, err := os.Stat(filepath.Join(a.wd, "billing", "pim-qa")); err == nil {
		t.Error("the tests' repository is inside the service's checkout")
	}
	if qa := a.qaRuns()[0]; strings.Contains(qa.Task.Description, "acceptance tests (in ") {
		t.Errorf("the write run was given a tests' diff:\n%s", qa.Task.Description)
	}

	a.exits(0)
	stderr := a.listenUntil(3, func() bool { return a.entry().Phase == "finished" })
	if got := a.jira.statusOf("PAY-12"); got != "Ready to Review" {
		t.Fatalf("PAY-12 is in %q, want Ready to Review\nstderr:\n%s", got, stderr)
	}
	checks := a.checks()
	if len(checks) != 2 || checks[1] != acceptanceTest+"|"+a.branch+"|PAY-12" {
		t.Fatalf("checks = %q, want the second against the service's branch %s", checks, a.branch)
	}
	// The check, and only the check, gets acceptance.check.env_pass.
	if got, _ := os.ReadFile(filepath.Join(a.checkDir, "secret")); string(got) != acceptanceSecret {
		t.Errorf("the check got QA_DB_PASSWORD = %q, want %q", got, acceptanceSecret)
	}
	comments := a.jira.botComments("PAY-12")
	if !slices.ContainsFunc(comments, func(c string) bool { return strings.Contains(c, "Acceptance tests written: 1 method(s)") }) {
		t.Errorf("no comment at the write step's end: %q", comments)
	}
	last := comments[len(comments)-1]
	assertContains(t, "the final comment", last, "the acceptance tests pass against its deployed branch", "stays a Draft",
		a.project+"/-/merge_requests/1", a.qaProject+"/-/merge_requests/1", acceptanceTest)
	for _, c := range comments {
		assertNotContains(t, "a comment", c, "expected 5, got -1")
	}
	if e := a.entry(); e.Outcome != "done" || e.Attempts != 1 || len(a.runs()) != 1 || len(a.qaRuns()) != 1 {
		t.Errorf("state = %+v with %d service and %d tests' runs, want done, one attempt, one of each", e, len(a.runs()), len(a.qaRuns()))
	}
}

// 2: red, then fixed. The red check makes an acceptance fix due: a revise update of the service's
// merge request with Go's requirement and the check's output as data; it pushes, the next pipeline
// deploys it, the check runs again and passes. The tests are not touched by the fix.
func TestListenAcceptance_RedThenFixed(t *testing.T) {
	a := newAcceptanceEnv(t, 2)
	a.written()
	testsHead, _ := gitOutput(a.qaBare, "rev-parse", "refs/heads/"+a.entry().Acceptance.Branch)
	first, _ := gitOutput(a.bare, "rev-parse", "refs/heads/"+a.branch)

	// The fix run's review has Go's two criteria; its implement changes the service again.
	writeResponse(t, os.Getenv("FAKE_RESPONSES_DIR"), "review",
		reviewJSON("pass", "[]", `[{"index": 1, "met": true, "evidence": "fixture.go:4"}, {"index": 2, "met": true, "evidence": "no test changed"}]`))
	t.Setenv("FAKE_IMPLEMENT_APPEND_FILE", "fixture.go")
	stderr := a.listenUntil(4, func() bool { return len(a.runs()) >= 2 })
	runs := a.runs()
	if len(runs) != 2 || runs[1].Status != "completed" || runs[1].MR == nil || runs[1].MR.State != "updated" {
		t.Fatalf("runs = %+v, want a fix run that updated the merge request\nstderr:\n%s", runs, stderr)
	}
	text := runs[1].Task.Description
	assertContains(t, "the fix run's task", text,
		"The acceptance tests of this ticket failed against the deployed branch: "+acceptanceTest+".",
		"The tests are not yours to change.", "expected 5, got -1")
	// The check's output reaches the fix run with the env_pass values redacted.
	assertContains(t, "the fix run's evidence", text, "connecting with [REDACTED:QA_DB_PASSWORD]")
	assertNotContains(t, "the fix run's evidence", text, acceptanceSecret)
	if second, _ := gitOutput(a.bare, "rev-parse", "refs/heads/"+a.branch); second == first {
		t.Fatalf("the fix was not pushed\nstderr:\n%s", stderr)
	}
	if head, _ := gitOutput(a.qaBare, "rev-parse", "refs/heads/"+a.entry().Acceptance.Branch); head != testsHead {
		t.Errorf("the tests' branch moved from %s to %s: a fix changed the tests", testsHead, head)
	}
	if e := a.entry(); e.Phase != "watching" || e.Acceptance == nil || e.Acceptance.Fixes != 1 || e.Attempts != 1 {
		t.Fatalf("state after the fix = %+v (acceptance %+v), want watching, one fix, one attempt", e, e.Acceptance)
	}

	a.exits(0)
	a.publish(62, "success")
	stderr = a.listenUntil(3, func() bool { return a.entry().Phase == "finished" })
	if got := a.jira.statusOf("PAY-12"); got != "Ready to Review" {
		t.Fatalf("PAY-12 is in %q, want Ready to Review\nstderr:\n%s", got, stderr)
	}
	if checks := a.checks(); len(checks) != 3 {
		t.Errorf("checks = %q, want red first, red, green", checks)
	}
	if e := a.entry(); e.Outcome != "done" || e.Attempts != 1 {
		t.Errorf("state = %+v, want done with one attempt: a fix is not an attempt", e)
	}
}

// 3: red past acceptance.max_fixes. With none allowed the first red check blocks the ticket with
// the tests named, and no fix run starts.
func TestListenAcceptance_RedPastMaxFixesBlocks(t *testing.T) {
	a := newAcceptanceEnv(t, 0)
	a.written()

	stderr := a.listenUntil(3, func() bool { return a.entry().Phase == "finished" })
	if got := a.jira.statusOf("PAY-12"); got != "Blocked" {
		t.Fatalf("PAY-12 is in %q, want Blocked\nstderr:\n%s", got, stderr)
	}
	comments := a.jira.botComments("PAY-12")
	last := comments[len(comments)-1]
	assertContains(t, "the blocked comment", last, "The acceptance tests failed against the deployed branch", acceptanceTest)
	assertNotContains(t, "the blocked comment", last, "expected 5, got -1")
	if e := a.entry(); e.Outcome != "blocked" || len(a.runs()) != 1 {
		t.Errorf("state = %+v with %d service runs, want blocked and no fix run", e, len(a.runs()))
	}
}

// 4: red first refused. Tests that pass without the change do not test it: the ticket is blocked
// before the service's run, which never starts.
func TestListenAcceptance_RedFirstRefused(t *testing.T) {
	a := newAcceptanceEnv(t, 2)
	a.exits(0)
	stderr := mustListen(t, a.listenEnv)

	if got := a.jira.statusOf("PAY-12"); got != "Blocked" {
		t.Fatalf("PAY-12 is in %q, want Blocked\nstderr:\n%s", got, stderr)
	}
	if runs := a.runs(); len(runs) != 0 {
		t.Errorf("the service ran %d time(s), want never", len(runs))
	}
	if got := a.checks(); len(got) != 1 || got[0] != acceptanceTest+"||PAY-12" {
		t.Errorf("checks = %q, want the red-first one", got)
	}
	comments := a.jira.botComments("PAY-12")
	assertContains(t, "the comment", comments[len(comments)-1], "The acceptance tests pass without the change", acceptanceTest)
	if e := a.entry(); e.Phase != "finished" || e.Outcome != "blocked" {
		t.Errorf("state = %+v, want finished, blocked", e)
	}
}

// 5: the fix run's objection. A fix run that changes nothing - a failing test contradicts the
// ticket - leaves the decision to a person: blocked, with the run's own summary.
func TestListenAcceptance_AFixThatChangesNothingBlocks(t *testing.T) {
	a := newAcceptanceEnv(t, 2)
	a.written()

	writeResponse(t, os.Getenv("FAKE_RESPONSES_DIR"), "review",
		reviewJSON("pass", "[]", `[{"index": 1, "met": true, "evidence": "no test is changed"},{"index": 2, "met": true, "evidence": "the test contradicts the ticket"}]`))
	writeResponse(t, os.Getenv("FAKE_RESPONSES_DIR"), "implement", `{
  "summary": "The test expects Add to subtract, which the ticket does not ask; nothing was changed.",
  "summary_short": "Change nothing",
  "changed_files": [],
  "tests_added": []
}`)
	stderr := a.listenUntil(4, func() bool { return a.entry().Phase == "finished" })
	if got := a.jira.statusOf("PAY-12"); got != "Blocked" {
		t.Fatalf("PAY-12 is in %q, want Blocked\nstderr:\n%s", got, stderr)
	}
	if runs := a.runs(); len(runs) != 2 || runs[1].MR == nil || runs[1].MR.State == "updated" {
		t.Fatalf("runs = %+v, want the fix run, which updated nothing", runs)
	}
	comments := a.jira.botComments("PAY-12")
	assertContains(t, "the comment", comments[len(comments)-1], "The acceptance fix run changed nothing", "which the ticket does not ask")
	if e := a.entry(); e.Outcome != "blocked" {
		t.Errorf("state = %+v, want blocked", e)
	}
}

// 6: report from the check. An exit other than 0 and 1 is a check that could not judge: failed,
// Go's reason in the comment, no fix and no line of its output.
func TestListenAcceptance_ACheckThatCannotJudgeFails(t *testing.T) {
	a := newAcceptanceEnv(t, 2)
	a.written()

	a.exits(2)
	stderr := a.listenUntil(3, func() bool { return a.entry().Phase == "finished" })
	if got := a.jira.statusOf("PAY-12"); got != "Failed" {
		t.Fatalf("PAY-12 is in %q, want Failed\nstderr:\n%s", got, stderr)
	}
	comments := a.jira.botComments("PAY-12")
	last := comments[len(comments)-1]
	assertContains(t, "the comment", last, "The acceptance check could not judge the change", "No fix was tried")
	assertNotContains(t, "the comment", last, "expected 5, got -1")
	if e := a.entry(); e.Outcome != "failed" || len(a.runs()) != 1 {
		t.Errorf("state = %+v with %d service runs, want failed and no fix run", e, len(a.runs()))
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// startTestsProject makes the tests' project: a fixture pushed to a bare repository named
// pim-qa.git that answers like GitLab, served over https by git http-backend. The listener reaches
// https://gitlab.test through a CONNECT proxy that git's global configuration names (with the
// identity its commits need); its own GitLab API client is routed by startGitLabAPI. It returns the
// bare repository and its project path.
func startTestsProject(t *testing.T) (bare, project string) {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	execPath, err := exec.Command(gitPath, "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")); err != nil {
		t.Skipf("git http-backend is not installed: %v", err)
	}

	dir := fakeexec.InitGitFixture(t)
	gitlabBare := fakeexec.AddGitLabRemote(t, dir)
	bare = filepath.Join(filepath.Dir(gitlabBare), "pim-qa.git")
	if err := os.Rename(gitlabBare, bare); err != nil {
		t.Fatal(err)
	}
	branch := currentBranch(t, dir)
	gitRun(t, dir, "push", "-q", bare, branch)
	gitRun(t, bare, "symbolic-ref", "HEAD", "refs/heads/"+branch)
	gitRun(t, bare, "config", "http.receivepack", "true")
	project = strings.TrimSuffix(strings.Trim(filepath.ToSlash(bare), "/"), ".git")
	if err := os.WriteFile(filepath.Join(bare, "merge-requests.project"), []byte(project+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=/", "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=listener"}}
	server := httptest.NewTLSServer(backend)
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.URL.Host != fakeexec.GitLabHost+":443" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		upstream, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
		go func() {
			_, _ = io.Copy(upstream, buf)
			_ = upstream.(*net.TCPConn).CloseWrite()
		}()
		_, _ = io.Copy(conn, upstream)
		conn.Close()
		upstream.Close()
	}))
	t.Cleanup(proxy.Close)

	global := filepath.Join(t.TempDir(), "gitconfig")
	content := fmt.Sprintf("[http]\n\tproxy = %s\n\tsslVerify = false\n[user]\n\tname = Fixture\n\temail = fixture@example.com\n", proxy.URL)
	if err := os.WriteFile(global, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(name, "")
	}
	return bare, project
}
