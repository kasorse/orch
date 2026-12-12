package integration

import (
	"encoding/json"
	"testing"

	"github.com/kasorse/orch/internal/exitcode"
	"github.com/kasorse/orch/internal/testutil/fakeexec"
)

// The run of a Slack task (specs/slack-listener/SPEC.md §3.4, §7.2): the task file names the
// message instead of a ticket, task.source records it with kind slack, and clarify_override (Run
// anyway) lets a task that stays unclear be decided; the same task without it stops "task needs
// input" as before.

// slackListenerTask turns the listener's ticket task into a Slack message's, with the override
// when override is not "".
func slackListenerTask(override string) func(m map[string]any) {
	return func(m map[string]any) {
		delete(m, "key")
		delete(m, "url")
		delete(m, "fetched_at")
		m["slack"] = map[string]any{"channel": "C0123456789", "ts": "1765270000.000100", "user": "U0123456789"}
		if override != "" {
			m["clarify_override"] = override
		}
	}
}

// newUnclearSlackRun is a worktree run whose task stays unclear: the first check rates it 0.42 and
// the re-check 0.55, both below the threshold 0.80.
func newUnclearSlackRun(t *testing.T) (repoDir, cfg, invocationsLog string) {
	t.Helper()
	repoDir, invocationsLog, _, _ = clarifyEnv(t, 0.42, 0.55)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	fakeexec.AddGitLabRemote(t, repoDir)
	t.Setenv("FAKE_FIX_TARGET_FILE", "fixture.go")
	cfg = clarifyConfig(t, func(o *configOptions) { o.isolation = isolationAbsent })
	return repoDir, cfg, invocationsLog
}

// slackRunJSON is the part of run.json these scenarios read.
type slackRunJSON struct {
	Status        string `json:"status"`
	FailureReason string `json:"failure_reason"`
	Task          struct {
		Source *struct {
			Kind     string `json:"kind"`
			Key      string `json:"key"`
			Listener bool   `json:"listener"`
			Slack    *struct {
				Channel string `json:"channel"`
				TS      string `json:"ts"`
				User    string `json:"user"`
			} `json:"slack"`
		} `json:"source"`
		Clarification *struct {
			Status       string    `json:"status"`
			Checks       []float64 `json:"checks"`
			OverriddenBy string    `json:"overridden_by"`
		} `json:"clarification"`
	} `json:"task"`
	Decision *json.RawMessage `json:"decision"`
}

func loadSlackRun(t *testing.T, repoDir string) slackRunJSON {
	t.Helper()
	raw, ok := runFile(t, repoDir, "run.json")
	if !ok {
		t.Fatal("run.json was not written")
	}
	var run slackRunJSON
	if err := json.Unmarshal([]byte(raw), &run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestListenerTask_SlackRunAnywayDecidesAnUnclearTask(t *testing.T) {
	repoDir, cfg, invocationsLog := newUnclearSlackRun(t)

	stdout, stderr, err := runListenerTask(t, repoDir, cfg, writeListenerTask(t, slackListenerTask("U0AAAAAAAAA")))
	mustSucceed(t, stdout, stderr, err)

	want := []string{"decide-context", "clarify", "decide-clarity", "decide-classify", "investigate", "implement", "review"}
	if got := invocations(t, invocationsLog); !equalStrings(got, want) {
		t.Errorf("invocations = %v, want %v: the overridden task is decided and run", got, want)
	}
	run := loadSlackRun(t, repoDir)
	if run.Status != "completed" || run.Decision == nil {
		t.Errorf("status = %q, decision %v; want completed with its decision\nstderr:\n%s", run.Status, run.Decision, stderr)
	}
	c := run.Task.Clarification
	if c == nil || c.Status != "overridden" || c.OverriddenBy != "slack:U0AAAAAAAAA" || len(c.Checks) != 2 || c.Checks[1] != 0.55 {
		t.Errorf("task.clarification = %+v, want overridden by slack:U0AAAAAAAAA after the 0.55 re-check", c)
	}
	src := run.Task.Source
	if src == nil || src.Kind != "slack" || src.Key != "" || src.Listener || src.Slack == nil ||
		src.Slack.Channel != "C0123456789" || src.Slack.TS != "1765270000.000100" || src.Slack.User != "U0123456789" {
		t.Errorf("task.source = %+v, want kind slack with the message", src)
	}
	if d := readDecision(t, repoDir); d.Clarity == nil || d.Clarity.Status != "overridden" {
		t.Errorf("decision.json clarity = %+v, want overridden", d.Clarity)
	}
}

func TestListenerTask_SlackWithoutRunAnywayNeedsInput(t *testing.T) {
	repoDir, cfg, invocationsLog := newUnclearSlackRun(t)

	_, _, err := runListenerTask(t, repoDir, cfg, writeListenerTask(t, slackListenerTask("")))
	if exitcode.FromError(err) != exitcode.WorkflowOrLimit {
		t.Fatalf("exit %d (%v), want 4 for a task that needs input", exitcode.FromError(err), err)
	}
	if got, want := invocations(t, invocationsLog), []string{"decide-context", "clarify", "decide-clarity"}; !equalStrings(got, want) {
		t.Errorf("invocations = %v, want %v", got, want)
	}
	run := loadSlackRun(t, repoDir)
	if run.Status != "stopped" || run.FailureReason != "task needs input" || run.Decision != nil {
		t.Errorf("run = %q %q decision %v, want stopped, task needs input", run.Status, run.FailureReason, run.Decision)
	}
	if c := run.Task.Clarification; c == nil || c.Status != "unclear" || c.OverriddenBy != "" {
		t.Errorf("task.clarification = %+v, want unclear", c)
	}
	if src := run.Task.Source; src == nil || src.Kind != "slack" {
		t.Errorf("task.source = %+v, want kind slack", src)
	}
}
