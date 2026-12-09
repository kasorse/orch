package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
)

const (
	// maxListenerTaskFileBytes bounds the task file read: a description of 1 MiB, which JSON can
	// spell in up to six times as many bytes, is cut off well before that; the acceptance tests' diff
	// (at most domain.MaxAcceptanceDiff) has room beside an ordinary ticket.
	maxListenerTaskFileBytes = 2 << 20
	// maxListenerDescriptionBytes bounds the rendered ticket in the task file.
	maxListenerDescriptionBytes = 1 << 20
	// maxListenerScrubEnv bounds the credential variable names in the task file.
	maxListenerScrubEnv = 16
	// listenerTaskVersion is the "v" of the task file.
	listenerTaskVersion = 1
)

// scrubEnvNameRE is what a name in scrub_env looks like.
var scrubEnvNameRE = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// listenerTaskGone is why parseArgs refuses --listener-task: the flag was how the listener's child
// run got its ticket, and the listener now calls the run in its own process (specs/embed/SPEC.md §2).
const listenerTaskGone = "--listener-task is gone: the Jira listener runs a ticket in its own process and passes the task as a value, there is no child run to hand a file to (specs/embed)"

// listenerTask is the ticket the listener rendered (specs/jira-listener/SPEC.md §7.2, specs/embed/
// SPEC.md §2.1), or the Slack message it took (specs/slack-listener/SPEC.md §3.4), with the
// variables the run must not pass on. The listener passes it to runTask as a value and records it as
// tasks/<KEY>.<attempt>.json (tasks/slack-<channel>-<ts>.<attempt>.json) before the run: the file is
// the record and what a restart reads back. The run makes no Jira or Slack call; everything it knows
// of the ticket and the message is here.
type listenerTask struct {
	V int `json:"v"`
	// Key, URL and FetchedAt are the ticket's; all three empty for a Slack message that named none.
	Key         string    `json:"key,omitempty"`
	URL         string    `json:"url,omitempty"`
	FetchedAt   time.Time `json:"fetched_at,omitzero"`
	Description string    `json:"description"`
	ScrubEnv    []string  `json:"scrub_env"`
	// Stages is the set a label of listener.labels.stages chose (specs/listener-ticket/SPEC.md §2.2),
	// in the workflow's order: the run is a run --stage of them. Absent when the decision chooses.
	Stages []domain.Stage `json:"stages,omitempty"`
	// Slack is the message the task came from; a task needs Key or Slack.
	Slack *domain.SlackRef `json:"slack,omitempty"`
	// ClarifyOverride is the Slack user who pressed Run anyway (specs/slack-listener/SPEC.md §7.2): a
	// clarity re-check that stays below the threshold does not stop this run, and task.clarification
	// records overridden_by: slack:<user>. Only a task file carries it: run has no flag for it and no
	// config key sets it.
	ClarifyOverride string `json:"clarify_override,omitempty"`
	// Acceptance is set on the run that writes the ticket's acceptance tests in the tests' repository
	// (specs/acceptance/SPEC.md §2.1): its task gets the operator's instructions and Go's rule after
	// the ticket (action.AcceptanceWriteRule), and its push opens a Draft merge request.
	Acceptance *listenerAcceptance `json:"acceptance,omitempty"`
	// AcceptanceTests is set on the service's run of a ticket whose acceptance tests were written
	// first (specs/acceptance/SPEC.md §2.2): the tests' project, branch and diff against their base,
	// read from the tests' clone, redacted and cut at its end to the service's limits.prompt. Its
	// stages get it after the ticket as fenced data; the description, which the decision reads,
	// does not hold it.
	AcceptanceTests *domain.AcceptanceTests `json:"acceptance_tests,omitempty"`
}

// clarifyOverride is who task.clarification names in overridden_by when this task stays unclear,
// "" when it stops as any task does.
func (in *listenerTask) clarifyOverride() string {
	if in == nil || in.ClarifyOverride == "" {
		return ""
	}
	return "slack:" + in.ClarifyOverride
}

// listenerAcceptance is a write run's part of the task file: acceptance.instructions of the
// service's configuration, as text ("" for none).
type listenerAcceptance struct {
	Instructions string `json:"instructions,omitempty"`
}

// RunListenerTask makes the call the listener makes for one ticket, without the listener around it:
// the run of the task in taskFile (a file as the listener records it, validated as it validates
// it), in dir, under the configuration at configPath, --mode auto. It writes the result line to
// stdout as `run --output json` did, and returns what the run returned. It exists for the
// integration tests, which live in another package and drive the run itself (specs/embed/SPEC.md
// §7); the process's working directory plays no part.
func RunListenerTask(ctx context.Context, dir, configPath, taskFile string, stdout, stderr io.Writer) error {
	ctx, rec := withResultRecorder(ctx)
	task, err := readListenerTask(taskFile)
	if err == nil {
		err = runTask(ctx, dir, configPath, "", "", "", &task, nil, task.Stages, false, "", domain.ModeAuto, "", "", false,
			strings.NewReader(""), plainWriter{stderr}, stderr)
	}
	writeResult(stdout, rec, err)
	return err
}

// readListenerTask reads and validates a task file the listener wrote. It reads at most
// maxListenerTaskFileBytes, so a wrong path to a large file costs nothing.
func readListenerTask(path string) (listenerTask, error) {
	f, err := os.Open(path)
	if err != nil {
		return listenerTask{}, &apperr.ConfigError{Msg: "cannot read the listener task file", Err: err}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxListenerTaskFileBytes+1))
	if err != nil {
		return listenerTask{}, &apperr.ConfigError{Msg: "cannot read the listener task file " + path, Err: err}
	}
	if len(data) > maxListenerTaskFileBytes {
		return listenerTask{}, &apperr.ConfigError{Msg: fmt.Sprintf("the listener task file %s is over %d bytes", path, maxListenerTaskFileBytes)}
	}
	in, err := parseListenerTask(data)
	if err != nil {
		return listenerTask{}, &apperr.ConfigError{Msg: fmt.Sprintf("%s: %v", path, err)}
	}
	return in, nil
}

// parseListenerTask decodes a task file strictly: one JSON object, no other key, and every field
// as SPEC §7.2 says.
func parseListenerTask(data []byte) (listenerTask, error) {
	var in listenerTask
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return listenerTask{}, errors.New("the listener task is not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return listenerTask{}, fmt.Errorf("the listener task: %s has the wrong type (a JSON %s)", typeErr.Field, typeErr.Value)
		}
		if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			if unquoted, uerr := strconv.Unquote(name); uerr == nil {
				name = unquoted
			}
			return listenerTask{}, fmt.Errorf("the listener task: %q is not a field of it", name)
		}
		return listenerTask{}, fmt.Errorf("the listener task is not valid JSON: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return listenerTask{}, errors.New("the listener task has data after its JSON object")
	}

	if in.V != listenerTaskVersion {
		return listenerTask{}, fmt.Errorf("the listener task: v is %d, want %d", in.V, listenerTaskVersion)
	}
	if in.Key == "" {
		// A Slack message that named no ticket (specs/slack-listener/SPEC.md §3.4).
		switch {
		case in.Slack == nil:
			return listenerTask{}, errors.New(`the listener task: key "" is not an issue key like PAY-12, and there is no slack: it needs key or slack`)
		case in.URL != "" || !in.FetchedAt.IsZero():
			return listenerTask{}, errors.New("the listener task: url and fetched_at are a ticket's, and it has no key")
		}
	} else {
		switch {
		case !domain.ValidTicketKey(in.Key):
			return listenerTask{}, fmt.Errorf("the listener task: key %q is not an issue key like PAY-12", in.Key)
		case !absoluteHTTPS(in.URL):
			return listenerTask{}, fmt.Errorf("the listener task: url %q is not an absolute https URL", in.URL)
		case in.FetchedAt.IsZero():
			return listenerTask{}, errors.New("the listener task: fetched_at is not set")
		}
	}
	if in.Slack != nil {
		if err := in.Slack.Validate(); err != nil {
			return listenerTask{}, fmt.Errorf("the listener task: %v", err)
		}
	}
	if in.ClarifyOverride != "" {
		switch {
		case in.Slack == nil:
			return listenerTask{}, errors.New("the listener task: clarify_override comes from Slack, and it has no slack")
		case !domain.ValidSlackUser(in.ClarifyOverride):
			return listenerTask{}, fmt.Errorf("the listener task: clarify_override %q is not a Slack user ID", in.ClarifyOverride)
		}
	}
	switch {
	case strings.TrimSpace(in.Description) == "":
		return listenerTask{}, errors.New("the listener task: description is empty")
	case len(in.Description) > maxListenerDescriptionBytes:
		return listenerTask{}, fmt.Errorf("the listener task: description is %d bytes, over the %d-byte limit", len(in.Description), maxListenerDescriptionBytes)
	case len(in.ScrubEnv) > maxListenerScrubEnv:
		return listenerTask{}, fmt.Errorf("the listener task: scrub_env has %d names, more than %d", len(in.ScrubEnv), maxListenerScrubEnv)
	}
	for i, name := range in.ScrubEnv {
		if !scrubEnvNameRE.MatchString(name) {
			return listenerTask{}, fmt.Errorf("the listener task: scrub_env[%d] %q is not a variable name (^[A-Z_][A-Z0-9_]*$)", i, name)
		}
	}
	if in.Stages != nil && len(in.Stages) == 0 {
		return listenerTask{}, errors.New("the listener task: stages is empty (leave it out for a decided run)")
	}
	for i, st := range in.Stages {
		if _, err := domain.ParseStage(string(st)); err != nil {
			return listenerTask{}, fmt.Errorf("the listener task: stages[%d]: %v", i, err)
		}
		if slices.Contains(in.Stages[:i], st) {
			return listenerTask{}, fmt.Errorf("the listener task: stages[%d] %q is there twice", i, st)
		}
	}
	if in.Key == "" && (in.Acceptance != nil || in.AcceptanceTests != nil) {
		// listenerTaskSource records acceptance only on a ticket's task.
		return listenerTask{}, errors.New("the listener task: acceptance and acceptance_tests are a ticket's, and it has no key")
	}
	if a := in.Acceptance; a != nil {
		if len(a.Instructions) > config.MaxAcceptanceInstructions || !utf8.ValidString(a.Instructions) || strings.ContainsRune(a.Instructions, 0) {
			return listenerTask{}, fmt.Errorf("the listener task: acceptance.instructions is not UTF-8 text of at most %d bytes", config.MaxAcceptanceInstructions)
		}
	}
	if a := in.AcceptanceTests; a != nil {
		switch {
		case in.Acceptance != nil:
			return listenerTask{}, errors.New("the listener task: acceptance and acceptance_tests do not go together (the write run does not see its own tests as data)")
		case a.Project == "" || len(a.Project) > 255 || strings.ContainsFunc(a.Project, func(r rune) bool { return r <= ' ' || r == 0x7f }):
			return listenerTask{}, fmt.Errorf("the listener task: acceptance_tests.project %q is not a project path", a.Project)
		case !domain.ValidBranchName(a.Branch):
			return listenerTask{}, fmt.Errorf("the listener task: acceptance_tests.branch %q is not a branch name", a.Branch)
		case len(a.Diff) > domain.MaxAcceptanceDiff || !utf8.ValidString(a.Diff) || strings.ContainsRune(a.Diff, 0):
			return listenerTask{}, fmt.Errorf("the listener task: acceptance_tests.diff is not UTF-8 text of at most %d bytes", domain.MaxAcceptanceDiff)
		}
	}
	return in, nil
}

// absoluteHTTPS reports whether s is an https URL with a host and no credentials.
func absoluteHTTPS(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// listenerTaskSource is the task.source a listener task records: the ticket it was rendered from,
// marked as handed over by the listener, with the Slack message that named it, if one did; or,
// without a ticket, the Slack message alone (kind slack, specs/slack-listener/SPEC.md §3.4).
func listenerTaskSource(in listenerTask) *domain.TaskSource {
	var slack *domain.SlackRef
	if in.Slack != nil {
		ref := *in.Slack
		slack = &ref
	}
	if in.Key == "" {
		return &domain.TaskSource{Kind: domain.TaskSourceSlack, Slack: slack}
	}
	src := &domain.TaskSource{Kind: domain.TaskSourceJira, Key: in.Key, URL: in.URL, FetchedAt: in.FetchedAt, Listener: true, Slack: slack}
	if a := in.Acceptance; a != nil {
		src.AcceptanceWrite = &domain.AcceptanceWrite{Instructions: a.Instructions}
	}
	if a := in.AcceptanceTests; a != nil {
		t := *a
		src.AcceptanceTests = &t
	}
	return src
}
