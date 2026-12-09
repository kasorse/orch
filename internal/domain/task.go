package domain

import (
	"fmt"
	"regexp"
	"strconv"
	"time"
)

type Task struct {
	// Description is the complete task text every prompt and the decision read - for a
	// Jira task, the rendered ticket plus any operator notes.
	Description string `json:"description"`
	// Acceptance are the criteria of a story task (specs/story/SPEC.md §11.1): review
	// criteria ahead of the plan's own, kept here so a resume uses the same ones. Empty for
	// every other task.
	Acceptance []string `json:"acceptance,omitempty"`
	// Source records where the task came from; nil for a task typed on the command line.
	Source *TaskSource `json:"source,omitempty"`
	// Clarification is what was agreed about an unclear task before the decision (specs/clarify):
	// written once, never changed. Nil when the first check cleared the threshold, under
	// clarify.enabled: false, for a story task and after a failed pre-check.
	Clarification *Clarification `json:"clarification,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
}

// TaskSourceJira is TaskSource.Kind for a task rendered from a Jira issue.
const TaskSourceJira = "jira"

// TaskSourceStory is TaskSource.Kind for a task of a story (run --story-task).
const TaskSourceStory = "story"

// TaskSourceRevise is TaskSource.Kind for a revision of work that opened a merge request
// (orchestrator revise, specs/revise/SPEC.md §7).
const TaskSourceRevise = "revise"

// TaskSourceSlack is TaskSource.Kind for a task the Jira listener took from a Slack message that
// names no ticket (specs/slack-listener/SPEC.md §3.4). The run itself never calls Slack.
const TaskSourceSlack = "slack"

// SlackRef is the Slack message a listener task started from: its channel, its ts and its author
// (specs/slack-listener/SPEC.md §3.4). A record, only displayed: the run never calls Slack.
type SlackRef struct {
	Channel string `json:"channel"`
	TS      string `json:"ts"`
	User    string `json:"user"`
}

var (
	slackChannelPattern = regexp.MustCompile(`^[CDG][A-Z0-9]{1,30}$`)
	slackUserPattern    = regexp.MustCompile(`^[UW][A-Z0-9]{1,30}$`)
	slackTSPattern      = regexp.MustCompile(`^[0-9]{1,12}\.[0-9]{1,9}$`)
)

// ValidSlackUser reports whether s has the shape of a Slack user ID.
func ValidSlackUser(s string) bool { return slackUserPattern.MatchString(s) }

// ValidSlackChannel reports whether s has the shape of a Slack channel ID.
func ValidSlackChannel(s string) bool { return slackChannelPattern.MatchString(s) }

// ValidSlackTS reports whether s has the shape of a Slack message ts.
func ValidSlackTS(s string) bool { return slackTSPattern.MatchString(s) }

// String names the message, "Slack message <channel>/<ts> by <user>": IDs only, never its text.
func (r SlackRef) String() string {
	return fmt.Sprintf("Slack message %s/%s by %s", r.Channel, r.TS, r.User)
}

// Validate checks the shape of each field.
func (r SlackRef) Validate() error {
	switch {
	case !ValidSlackChannel(r.Channel):
		return fmt.Errorf("slack.channel %q is not a Slack channel ID", r.Channel)
	case !ValidSlackTS(r.TS):
		return fmt.Errorf("slack.ts %q is not a Slack message ts", r.TS)
	case !ValidSlackUser(r.User):
		return fmt.Errorf("slack.user %q is not a Slack user ID", r.User)
	}
	return nil
}

// TaskSource says where a task came from. For a Jira task (specs/jira/SPEC.md §11.1) it says
// which ticket it was rendered from; it is only displayed, never used to make a request:
// resume never re-fetches (J3). For a story task (specs/story/SPEC.md §11.1) it names the
// story and the task, and records the branch and base the run was asked for, so that a
// resume needs no story file.
type TaskSource struct {
	Kind string `json:"kind"`
	// Key and URL are the Jira issue's; empty for a story task.
	Key string `json:"key,omitempty"`
	// RequestedKey is set only when the issue has moved and answered under Key.
	RequestedKey string    `json:"requested_key,omitempty"`
	URL          string    `json:"url,omitempty"`
	FetchedAt    time.Time `json:"fetched_at"`
	// Notes reports whether operator notes were appended to the rendered ticket.
	Notes bool `json:"notes"`
	// Listener is set on a Jira task the Jira listener rendered and handed over to the run as a value
	// (specs/jira-listener/SPEC.md §7.2, specs/embed/SPEC.md §2.1): the run itself never called Jira,
	// and writes nothing back to it.
	Listener bool `json:"listener,omitempty"`

	// Story, Task, Attempt and Jira identify a story task: the story's slug, the task's ID,
	// the attempt (1 for the first, n for the retry on <ID>.<n>) and the task's Jira key,
	// "" when it has none.
	Story   string `json:"story,omitempty"`
	Task    string `json:"task,omitempty"`
	Attempt int    `json:"attempt,omitempty"`
	Jira    string `json:"jira,omitempty"`
	// Title is the story task's heading, one line: what {slug} of its branch name and the naming
	// call's task line are made of (specs/delivery/SPEC.md §9.1). Empty in a run recorded before it.
	Title string `json:"title,omitempty"`
	// Branch is the fallback name of a story task's branch, story/<slug>/<ID>[.<n>], used when its
	// repository's rules give none; the branch the worktree is on is worktree.branch. BaseRef and
	// BaseBranch are what the worktree is created from, and the branch the change finally goes to
	// (the conflict check's, and the merge request's target).
	Branch     string `json:"branch,omitempty"`
	BaseRef    string `json:"base_ref,omitempty"`
	BaseBranch string `json:"base_branch,omitempty"`

	// Revise is set on a revise task (Kind TaskSourceRevise), whose Key is its Jira issue, if any.
	Revise *ReviseSource `json:"revise,omitempty"`

	// Slack is the message a listener task came from: always set on Kind TaskSourceSlack, and on a
	// listener's Jira task when a Slack message named the ticket (specs/slack-listener/SPEC.md §3.4).
	Slack *SlackRef `json:"slack,omitempty"`

	// AcceptanceWrite is set on the listener's run that writes a ticket's acceptance tests in the
	// tests' repository (specs/acceptance/SPEC.md §2.1): its stages get the operator's instructions
	// and Go's rule after the ticket, implement reports acceptance_tests, and its push opens the
	// merge request as a Draft. Recorded in run.json, so a resume does the same.
	AcceptanceWrite *AcceptanceWrite `json:"acceptance_write,omitempty"`

	// AcceptanceTests is set on the listener's run of a ticket whose acceptance tests were written
	// first (specs/acceptance/SPEC.md §2.2): the stages that take the task get the tests' diff after
	// it, as fenced data. Recorded in run.json, so a resume gives the same; never part of the task's
	// description, so the decision never sees it.
	AcceptanceTests *AcceptanceTests `json:"acceptance_tests,omitempty"`
}

// MaxAcceptanceDiff bounds AcceptanceTests.Diff in bytes, the cut's note included: the bound the
// listener cuts the tests' diff to when limits.prompt.max_diff_bytes is larger.
const MaxAcceptanceDiff = 256 << 10

// AcceptanceTests are the ticket's acceptance tests as the service's run sees them: where they are,
// and their diff against their base as text (no checkout of the other repository, SPEC A5), cut at
// its end to fit limits.prompt.max_diff_bytes.
type AcceptanceTests struct {
	Project string `json:"project"`
	Branch  string `json:"branch"`
	Diff    string `json:"diff"`
}

// AcceptanceTestsOf is the task's AcceptanceTests, nil for any other task and a nil source.
func (s *TaskSource) AcceptanceTestsOf() *AcceptanceTests {
	if s == nil {
		return nil
	}
	return s.AcceptanceTests
}

// MaxAcceptanceInstructions bounds the operator's acceptance.instructions in bytes: the file the
// configuration names, the listener's task file and task.source.acceptance_write in run.json.
const MaxAcceptanceInstructions = 16 << 10

// AcceptanceWrite is what a write run of acceptance tests knows beyond its ticket: the operator's
// acceptance.instructions (configuration, not ticket text), "" when there are none.
type AcceptanceWrite struct {
	Instructions string `json:"instructions,omitempty"`
}

// WritesAcceptance reports whether the task is a listener's acceptance write run.
func (s *TaskSource) WritesAcceptance() bool { return s != nil && s.AcceptanceWrite != nil }

// AcceptanceWriteOf is the task's AcceptanceWrite, nil for any other task and a nil source.
func (s *TaskSource) AcceptanceWriteOf() *AcceptanceWrite {
	if s == nil {
		return nil
	}
	return s.AcceptanceWrite
}

// Disputable reports whether the task is a listener review run's, whose investigation may object
// to a thread instead of planning it (specs/review-loop/SPEC.md §6.1).
func (s *TaskSource) Disputable() bool {
	return s != nil && s.Revise != nil && s.Revise.Review
}

// JiraKey is the key of the Jira issue the task stands for: the issue a run --jira task was
// rendered from, or a story task's child issue. It is empty for a typed task, for a story task
// without an issue and for a nil source.
func (s *TaskSource) JiraKey() string {
	switch {
	case s == nil:
		return ""
	case s.Kind == TaskSourceStory:
		return s.Jira
	}
	return s.Key
}

// StoryRef is <story>/<task>, how a story task is named in a commit trailer and on screen.
func (s TaskSource) StoryRef() string { return s.Story + "/" + s.Task }

// StoryDetail is "attempt n" for a story task, with its Jira key after a comma when it has one.
func (s TaskSource) StoryDetail() string {
	detail := "attempt " + strconv.Itoa(s.Attempt)
	if s.Jira != "" {
		detail += ", " + s.Jira
	}
	return detail
}
