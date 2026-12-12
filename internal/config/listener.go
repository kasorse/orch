// This file defines and validates the optional listener and gitlab sections
// (specs/jira-listener/SPEC.md §2): which Jira tickets become runs, where their services are
// cloned from, and the variable holding the GitLab token. Validate checks the sections whenever
// they are present; ValidateDependencies checks the variables only with DependencyOptions.Listener.
package config

import (
	"fmt"
	"math"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/kasorse/orch/internal/domain"
)

// Defaults for keys absent from the listener and gitlab sections (SPEC.md §2).
const (
	defaultListenerPollInterval  = time.Minute
	defaultListenerServicesDir   = "."
	defaultListenerMaxAttempts   = 3
	defaultListenerCloneTimeout  = 10 * time.Minute
	defaultListenerLabel         = "ai-run"
	defaultListenerServicePrefix = "service:"
	defaultListenerProjectPrefix = "gitlab:"
	defaultListenerRestartLabel  = "ai-restart"
	defaultListenerRefPrefix     = "ref:"
	defaultListenerMaxParallel   = 1
	defaultGitLabUsername        = "oauth2"

	// The defaults of listener.pipeline (specs/pipeline-loop/SPEC.md §1).
	defaultListenerPipelineMaxFixes = 2
	defaultListenerPipelineTimeout  = 2 * time.Hour

	// The defaults of listener.review (specs/review-loop/SPEC.md §1).
	defaultListenerReviewSettle    = 10 * time.Minute
	defaultListenerReviewMaxRounds = 3

	// The defaults of listener.story (specs/listener-story/SPEC.md §2).
	defaultListenerStoryMaxServices   = 5
	defaultListenerStoryMaxRefs       = 3
	defaultListenerStoryMaxTasks      = 12
	defaultListenerStoryMaxPerService = 3
	defaultListenerStoryMaxCatalog    = 500
)

// Bounds on the listener's durations and counts.
const (
	minListenerPollInterval = 30 * time.Second
	maxListenerPollInterval = time.Hour
	minListenerMaxAttempts  = 1
	maxListenerMaxAttempts  = 10
	minListenerCloneTimeout = time.Minute
	maxListenerCloneTimeout = time.Hour
	minListenerMaxParallel  = 1
	// minListenerRetention is the shortest listener.retention: the pass runs once a day.
	minListenerRetention   = 24 * time.Hour
	maxListenerMaxParallel = 8

	maxListenerPipelineMaxFixes = 5
	minListenerPipelineTimeout  = 10 * time.Minute
	maxListenerPipelineTimeout  = 24 * time.Hour

	maxListenerReviewSettle    = 24 * time.Hour
	maxListenerReviewMaxRounds = 10
	maxListenerReviewDenied    = 100

	minListenerStoryMaxServices   = 1
	maxListenerStoryMaxServices   = 20
	minListenerStoryMaxRefs       = 0
	maxListenerStoryMaxRefs       = 10
	minListenerStoryMaxTasks      = 1
	maxListenerStoryMaxTasks      = 30
	minListenerStoryMaxPerService = 1
	maxListenerStoryMaxPerService = 30
	minListenerStoryMaxCatalog    = 1
	maxListenerStoryMaxCatalog    = 2000
)

// gitlabPathPattern is a project path or a group prefix of one: slash-separated segments of
// SPEC.md §5's charset. The "." and ".." segments are refused separately.
var gitlabPathPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)

// ListenerConfig is the listener section.
type ListenerConfig struct {
	PollInterval time.Duration
	// ServicesDir is relative to the working directory.
	ServicesDir string
	// DefaultConfig is the --config of a service without its own orchestrator.yaml; empty means
	// none. Its existence is checked where it is used, not here.
	DefaultConfig string
	// ConfigsDir holds the operator's configurations, one per service:
	// <ConfigsDir>/<service>/orchestrator.yaml, used when the service has no file of its own and
	// before DefaultConfig; empty means none. Relative to the working directory.
	ConfigsDir  string
	MaxAttempts int
	// Unsigned is listener.signature: false: the listener's Jira comments do not start with the
	// "[orchestrator]" line, and its own comments are told by their ids in the state instead.
	Unsigned bool
	// Progress is listener.progress: a ticket's run keeps one comment on the ticket up to date
	// while it goes (specs/listener-ticket/SPEC.md §1). False, the key absent, writes none.
	Progress     bool
	CloneTimeout time.Duration
	Query        ListenerQuery
	Labels       ListenerLabels
	Transitions  ListenerTransitions
	// MaxParallel is how many runs go at once, at most one per service
	// (specs/listener-story/SPEC.md §3).
	MaxParallel int
	// Retention is how long the listener keeps what a finished ticket left (its state entry, task
	// files, logs, old runs and their worktrees); zero, the key absent, keeps everything.
	Retention time.Duration
	// Blockers is listener.blockers; nil means a ticket's links are not read (SPEC.md §4).
	Blockers *ListenerBlockers
	// Story is listener.story; nil means an Epic is refused, as before (SPEC.md §5–§9).
	Story *ListenerStory
	// Pipeline is listener.pipeline; nil means a ticket is done when its merge request is opened,
	// as before (specs/pipeline-loop/SPEC.md).
	Pipeline *ListenerPipeline
	// Review is listener.review; nil means the threads of a merge request are not read
	// (specs/review-loop/SPEC.md).
	Review *ListenerReview
	// Slack is listener.slack; nil means the listener takes tasks from Jira only, as before
	// (specs/slack-listener/SPEC.md §1).
	Slack *ListenerSlack
}

// ListenerReview is listener.review: the listener answers the review threads of the merge
// requests it opened with update runs, until the merge request is merged or closed.
type ListenerReview struct {
	// Denied are GitLab usernames whose notes start nothing (compared case-insensitively).
	Denied []string
	// Settle is how long the newest note must be old before a run starts.
	Settle time.Duration
	// MaxRounds is how many review runs one merge request gets.
	MaxRounds int
}

// UnmarshalYAML applies the defaults of listener.review for absent keys.
func (p *ListenerReview) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var raw struct {
		Denied    []string `yaml:"denied"`
		Settle    *string  `yaml:"settle"`
		MaxRounds *int     `yaml:"max_rounds"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	*p = ListenerReview{Denied: raw.Denied, Settle: defaultListenerReviewSettle, MaxRounds: defaultListenerReviewMaxRounds}
	if raw.Settle != nil {
		settle, err := time.ParseDuration(*raw.Settle)
		if err != nil {
			return fmt.Errorf("listener.review.settle %q: %w", *raw.Settle, err)
		}
		p.Settle = settle
	}
	if raw.MaxRounds != nil {
		p.MaxRounds = *raw.MaxRounds
	}
	return nil
}

// ListenerPipeline is listener.pipeline: the listener waits for the pipeline of the merge request
// a run opened and fixes a red one.
type ListenerPipeline struct {
	// MaxFixes is how many fix runs one merge request gets; 0 only waits and reports.
	MaxFixes int
	// Timeout is how long one pipeline is waited for.
	Timeout time.Duration
}

// UnmarshalYAML applies the defaults of listener.pipeline for absent keys.
func (p *ListenerPipeline) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var raw struct {
		MaxFixes *int   `yaml:"max_fixes"`
		Timeout  string `yaml:"timeout"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	timeout, err := parseDurationField("listener.pipeline.timeout", raw.Timeout)
	if err != nil {
		return err
	}
	if raw.Timeout == "" {
		timeout = defaultListenerPipelineTimeout
	}
	*p = ListenerPipeline{MaxFixes: defaultListenerPipelineMaxFixes, Timeout: timeout}
	if raw.MaxFixes != nil {
		p.MaxFixes = *raw.MaxFixes
	}
	return nil
}

// ListenerBlockers is listener.blockers: the link type whose inward side is "is blocked by", and
// the statuses in which a blocker is finished (compared case-insensitively).
type ListenerBlockers struct {
	LinkType     string   `yaml:"link_type"`
	DoneStatuses []string `yaml:"done_statuses"`
}

// ListenerStory is listener.story: the bounds of an Epic's plan. Absent keys take their defaults;
// an explicit 0 stays 0 so Validate can refuse it where 0 is out of bounds.
type ListenerStory struct {
	MaxServices int
	MaxRefs     int
	MaxTasks    int
	// MaxTasksPerService bounds the tasks of one service: a plan over it is specified once more, told
	// to merge, and fails when it is still over.
	MaxTasksPerService int
	MaxCatalog         int
	// MaxCostUSD bounds every planning call of one Epic; nil means no budget.
	MaxCostUSD *float64
	// QueueChildren gives the children the queue's label, so the listener runs them; false leaves
	// that to the operator, one child at a time.
	QueueChildren bool
}

// UnmarshalYAML applies the defaults of listener.story for absent keys.
func (s *ListenerStory) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var raw struct {
		MaxServices   *int     `yaml:"max_services"`
		MaxRefs       *int     `yaml:"max_refs"`
		MaxTasks      *int     `yaml:"max_tasks"`
		MaxPerService *int     `yaml:"max_tasks_per_service"`
		MaxCatalog    *int     `yaml:"max_catalog"`
		MaxCostUSD    *float64 `yaml:"max_cost_usd"`
		QueueChildren *bool    `yaml:"queue_children"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	orInt := func(p *int, def int) int {
		if p == nil {
			return def
		}
		return *p
	}
	*s = ListenerStory{
		MaxServices:        orInt(raw.MaxServices, defaultListenerStoryMaxServices),
		MaxRefs:            orInt(raw.MaxRefs, defaultListenerStoryMaxRefs),
		MaxTasks:           orInt(raw.MaxTasks, defaultListenerStoryMaxTasks),
		MaxTasksPerService: orInt(raw.MaxPerService, defaultListenerStoryMaxPerService),
		MaxCatalog:         orInt(raw.MaxCatalog, defaultListenerStoryMaxCatalog),
		MaxCostUSD:         raw.MaxCostUSD,
		QueueChildren:      raw.QueueChildren == nil || *raw.QueueChildren,
	}
	return nil
}

// ListenerQuery is listener.query: what the search and the Go re-check accept.
type ListenerQuery struct {
	Projects  []string `yaml:"projects"`
	Label     string   `yaml:"label"`
	Statuses  []string `yaml:"statuses"`
	Reporters []string `yaml:"reporters"`
}

// ListenerLabels is listener.labels: the prefixes of the labels naming the service and the project,
// and the label that makes a ticket start a new run instead of resuming its earlier one.
type ListenerLabels struct {
	ServicePrefix string `yaml:"service_prefix"`
	ProjectPrefix string `yaml:"project_prefix"`
	Restart       string `yaml:"restart"`
	// RefPrefix marks a reference repository on an Epic: <ref_prefix><group>/<path>.
	RefPrefix string `yaml:"ref_prefix"`
	// Stages is listener.labels.stages: a label that picks the ticket's stages, as run --stage does
	// (specs/listener-ticket/SPEC.md §2), with the names as written; StageSets parses them. Nil, the
	// key absent, leaves every ticket to the decision.
	Stages map[string][]string `yaml:"stages"`
}

// maxListenerStageLabels bounds listener.labels.stages.
const maxListenerStageLabels = 16

// maxJiraLabel is the longest label Jira accepts.
const maxJiraLabel = 255

// StageSets is listener.labels.stages parsed as --stage parses its names (aliases allowed), each
// set in the workflow's order; a name that does not parse is left out, which Validate refuses.
func (l ListenerLabels) StageSets() map[string][]domain.Stage {
	if len(l.Stages) == 0 {
		return nil
	}
	out := make(map[string][]domain.Stage, len(l.Stages))
	for label, names := range l.Stages {
		var set []domain.Stage
		for _, n := range names {
			if st, err := domain.ParseStageFlag(n); err == nil && !slices.Contains(set, st) {
				set = append(set, st)
			}
		}
		var ordered []domain.Stage
		for _, st := range domain.StageOrder() {
			if slices.Contains(set, st) {
				ordered = append(ordered, st)
			}
		}
		out[label] = ordered
	}
	return out
}

// validateListenerStages checks listener.labels.stages (specs/listener-ticket/SPEC.md §2.1): a label
// Jira allows and no other listener label names; stage names as --stage reads them; a set that is
// non-empty and either has development or is a question (research, investigation only).
func validateListenerStages(l ListenerConfig) []string {
	if l.Labels.Stages == nil {
		return nil
	}
	var problems []string
	if len(l.Labels.Stages) > maxListenerStageLabels {
		problems = append(problems, fmt.Sprintf("listener.labels.stages holds at most %d labels, got %d", maxListenerStageLabels, len(l.Labels.Stages)))
	}
	labels := make([]string, 0, len(l.Labels.Stages))
	for label := range l.Labels.Stages {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	for _, label := range labels {
		key := fmt.Sprintf("listener.labels.stages %q", label)
		switch {
		case label == "" || len(label) > maxJiraLabel || strings.ContainsFunc(label, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }):
			problems = append(problems, fmt.Sprintf("%s must be a Jira label: non-empty, at most %d bytes, without whitespace", key, maxJiraLabel))
			continue
		case label == l.Query.Label:
			problems = append(problems, key+" is listener.query.label, which queues every ticket")
			continue
		case label == l.Labels.Restart:
			problems = append(problems, key+" is listener.labels.restart")
			continue
		}
		prefixed := false
		for _, p := range []struct{ key, value string }{
			{"service_prefix", l.Labels.ServicePrefix}, {"project_prefix", l.Labels.ProjectPrefix}, {"ref_prefix", l.Labels.RefPrefix},
		} {
			if p.value != "" && strings.HasPrefix(label, p.value) {
				problems = append(problems, fmt.Sprintf("%s starts with listener.labels.%s %q", key, p.key, p.value))
				prefixed = true
				break
			}
		}
		if prefixed {
			continue
		}
		names := l.Labels.Stages[label]
		if len(names) == 0 {
			problems = append(problems, key+" names no stage")
			continue
		}
		set := map[domain.Stage]bool{}
		bad := false
		for _, n := range names {
			st, err := domain.ParseStageFlag(n)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", key, err))
				bad = true
				continue
			}
			set[st] = true
		}
		if !bad && !set[domain.StageDevelopment] && (set[domain.StageTesting] || set[domain.StageReview]) {
			problems = append(problems, key+" has testing or review without development: a fresh checkout has nothing to test or review; "+
				"a set without development is a question of research and investigation")
		}
	}
	return problems
}

// ListenerTransitions is listener.transitions: each a transition's name or its target status, as
// jira.write.transition.
type ListenerTransitions struct {
	Start   string `yaml:"start"`
	Blocked string `yaml:"blocked"`
	Failed  string `yaml:"failed"`
	Done    string `yaml:"done"`
	Retry   string `yaml:"retry"`
}

// UnmarshalYAML applies the defaults for absent keys; an explicit value, even an empty or zero
// one, is kept so Validate can refuse it.
func (l *ListenerConfig) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var raw struct {
		PollInterval  string  `yaml:"poll_interval"`
		ServicesDir   *string `yaml:"services_dir"`
		DefaultConfig string  `yaml:"default_config"`
		ConfigsDir    string  `yaml:"configs_dir"`
		MaxAttempts   *int    `yaml:"max_attempts"`
		Signature     *bool   `yaml:"signature"`
		Progress      bool    `yaml:"progress"`
		CloneTimeout  string  `yaml:"clone_timeout"`
		Retention     string  `yaml:"retention"`
		Query         struct {
			Projects  []string `yaml:"projects"`
			Label     *string  `yaml:"label"`
			Statuses  []string `yaml:"statuses"`
			Reporters []string `yaml:"reporters"`
		} `yaml:"query"`
		Labels struct {
			ServicePrefix *string             `yaml:"service_prefix"`
			ProjectPrefix *string             `yaml:"project_prefix"`
			Restart       *string             `yaml:"restart"`
			RefPrefix     *string             `yaml:"ref_prefix"`
			Stages        map[string][]string `yaml:"stages"`
		} `yaml:"labels"`
		Transitions ListenerTransitions `yaml:"transitions"`
		MaxParallel *int                `yaml:"max_parallel"`
		Blockers    *ListenerBlockers   `yaml:"blockers"`
		Story       *ListenerStory      `yaml:"story"`
		Pipeline    *ListenerPipeline   `yaml:"pipeline"`
		Review      *ListenerReview     `yaml:"review"`
		Slack       *ListenerSlack      `yaml:"slack"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	if err := l.finish(raw.PollInterval, raw.ServicesDir, raw.DefaultConfig, raw.MaxAttempts, raw.CloneTimeout,
		raw.Query.Projects, raw.Query.Label, raw.Query.Statuses, raw.Query.Reporters,
		raw.Labels.ServicePrefix, raw.Labels.ProjectPrefix, raw.Labels.Restart, raw.Transitions); err != nil {
		return err
	}
	l.Labels.RefPrefix = defaultListenerRefPrefix
	if raw.Labels.RefPrefix != nil {
		l.Labels.RefPrefix = *raw.Labels.RefPrefix
	}
	if raw.Labels.Stages != nil {
		l.Labels.Stages = raw.Labels.Stages
	}
	l.MaxParallel = defaultListenerMaxParallel
	if raw.MaxParallel != nil {
		l.MaxParallel = *raw.MaxParallel
	}
	retention, err := parseDurationField("listener.retention", raw.Retention)
	if err != nil {
		return err
	}
	if raw.Retention != "" && retention == 0 {
		retention = -1 // written out as zero: kept for Validate to refuse, absent is the way to turn it off
	}
	l.Retention = retention
	l.Blockers, l.Story, l.Pipeline, l.Review, l.Slack = raw.Blockers, raw.Story, raw.Pipeline, raw.Review, raw.Slack
	l.ConfigsDir = raw.ConfigsDir
	l.Unsigned = raw.Signature != nil && !*raw.Signature
	l.Progress = raw.Progress
	return nil
}

// finish builds the section from the decoded keys, defaulting the absent ones.
func (l *ListenerConfig) finish(poll string, dir *string, defaultConfig string, attempts *int, clone string,
	projects []string, label *string, statuses, reporters []string,
	servicePrefix, projectPrefix, restart *string, transitions ListenerTransitions) error {
	pollInterval, err := parseDurationField("listener.poll_interval", poll)
	if err != nil {
		return err
	}
	if poll == "" {
		pollInterval = defaultListenerPollInterval
	}
	cloneTimeout, err := parseDurationField("listener.clone_timeout", clone)
	if err != nil {
		return err
	}
	if clone == "" {
		cloneTimeout = defaultListenerCloneTimeout
	}
	or := func(p *string, def string) string {
		if p == nil {
			return def
		}
		return *p
	}
	maxAttempts := defaultListenerMaxAttempts
	if attempts != nil {
		maxAttempts = *attempts
	}
	*l = ListenerConfig{
		PollInterval:  pollInterval,
		ServicesDir:   or(dir, defaultListenerServicesDir),
		DefaultConfig: defaultConfig,
		MaxAttempts:   maxAttempts,
		CloneTimeout:  cloneTimeout,
		Query: ListenerQuery{
			Projects: projects, Label: or(label, defaultListenerLabel),
			Statuses: statuses, Reporters: reporters,
		},
		Labels: ListenerLabels{
			ServicePrefix: or(servicePrefix, defaultListenerServicePrefix),
			ProjectPrefix: or(projectPrefix, defaultListenerProjectPrefix),
			Restart:       or(restart, defaultListenerRestartLabel),
		},
		Transitions: transitions,
	}
	return nil
}

// validateListener checks the listener section's shape (SPEC.md §2). It is part of Validate
// whenever the section is present; jira and gitlab are the caller's to require.
func validateListener(l ListenerConfig) []string {
	var problems []string

	if l.PollInterval < minListenerPollInterval || l.PollInterval > maxListenerPollInterval {
		problems = append(problems, fmt.Sprintf("listener.poll_interval must be between %s and %s, got %s",
			minListenerPollInterval, maxListenerPollInterval, l.PollInterval))
	}
	if l.CloneTimeout < minListenerCloneTimeout || l.CloneTimeout > maxListenerCloneTimeout {
		problems = append(problems, fmt.Sprintf("listener.clone_timeout must be between %s and %s, got %s",
			minListenerCloneTimeout, maxListenerCloneTimeout, l.CloneTimeout))
	}
	if l.Retention != 0 && l.Retention < minListenerRetention {
		problems = append(problems, fmt.Sprintf("listener.retention must be at least %s (leave the key out to keep everything)", minListenerRetention))
	}
	if l.MaxAttempts < minListenerMaxAttempts || l.MaxAttempts > maxListenerMaxAttempts {
		problems = append(problems, fmt.Sprintf("listener.max_attempts must be between %d and %d, got %d",
			minListenerMaxAttempts, maxListenerMaxAttempts, l.MaxAttempts))
	}
	if strings.TrimSpace(l.ServicesDir) == "" || hasControl(l.ServicesDir) {
		problems = append(problems, "listener.services_dir must be a path on one line")
	}
	if l.DefaultConfig != "" && (strings.TrimSpace(l.DefaultConfig) != l.DefaultConfig || hasControl(l.DefaultConfig)) {
		problems = append(problems, "listener.default_config must be a relative or absolute path on one line")
	}
	if l.ConfigsDir != "" && (strings.TrimSpace(l.ConfigsDir) != l.ConfigsDir || hasControl(l.ConfigsDir)) {
		problems = append(problems, "listener.configs_dir must be a relative or absolute path on one line")
	}

	problems = append(problems, jqlListProblems("listener.query.projects", l.Query.Projects)...)
	problems = append(problems, jqlListProblems("listener.query.statuses", l.Query.Statuses)...)
	problems = append(problems, jqlListProblems("listener.query.reporters", l.Query.Reporters)...)
	if p := jqlValueProblem(l.Query.Label); p != "" {
		problems = append(problems, fmt.Sprintf("listener.query.label %q %s", l.Query.Label, p))
	} else if strings.ContainsAny(l.Query.Label, " \t") {
		problems = append(problems, fmt.Sprintf("listener.query.label %q must be a label without whitespace", l.Query.Label))
	}

	for _, p := range []struct{ key, value string }{
		{"listener.labels.service_prefix", l.Labels.ServicePrefix},
		{"listener.labels.project_prefix", l.Labels.ProjectPrefix},
		{"listener.labels.restart", l.Labels.Restart},
		{"listener.labels.ref_prefix", l.Labels.RefPrefix},
	} {
		if p.value == "" || strings.ContainsFunc(p.value, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
			problems = append(problems, fmt.Sprintf("%s %q must be a non-empty label or label prefix without whitespace", p.key, p.value))
		}
	}
	if l.Labels.ServicePrefix == l.Labels.ProjectPrefix && l.Labels.ServicePrefix != "" {
		problems = append(problems, "listener.labels.service_prefix and listener.labels.project_prefix must differ")
	}
	if l.Labels.RefPrefix != "" && (l.Labels.RefPrefix == l.Labels.ServicePrefix || l.Labels.RefPrefix == l.Labels.ProjectPrefix) {
		problems = append(problems, "listener.labels.ref_prefix must differ from listener.labels.service_prefix and listener.labels.project_prefix")
	}
	problems = append(problems, validateListenerStages(l)...)

	if l.MaxParallel < minListenerMaxParallel || l.MaxParallel > maxListenerMaxParallel {
		problems = append(problems, fmt.Sprintf("listener.max_parallel must be between %d and %d, got %d",
			minListenerMaxParallel, maxListenerMaxParallel, l.MaxParallel))
	}
	if l.Blockers != nil {
		problems = append(problems, validateListenerBlockers(*l.Blockers)...)
	}
	if l.Story != nil {
		problems = append(problems, validateListenerStory(*l.Story)...)
	}
	if p := l.Pipeline; p != nil {
		if p.MaxFixes < 0 || p.MaxFixes > maxListenerPipelineMaxFixes {
			problems = append(problems, fmt.Sprintf("listener.pipeline.max_fixes must be between 0 and %d, got %d", maxListenerPipelineMaxFixes, p.MaxFixes))
		}
		if p.Timeout < minListenerPipelineTimeout || p.Timeout > maxListenerPipelineTimeout {
			problems = append(problems, fmt.Sprintf("listener.pipeline.timeout must be between %s and %s, got %s",
				minListenerPipelineTimeout, maxListenerPipelineTimeout, p.Timeout))
		}
	}

	for _, t := range []struct{ key, value string }{
		{"start", l.Transitions.Start}, {"blocked", l.Transitions.Blocked}, {"failed", l.Transitions.Failed},
		{"done", l.Transitions.Done}, {"retry", l.Transitions.Retry},
	} {
		key := "listener.transitions." + t.key
		switch {
		case t.value == "":
			problems = append(problems, key+" is required")
		case t.value != strings.TrimSpace(t.value):
			problems = append(problems, fmt.Sprintf("%s %q must not start or end with whitespace", key, t.value))
		case len(t.value) > maxJiraTransition:
			problems = append(problems, fmt.Sprintf("%s is longer than %d bytes", key, maxJiraTransition))
		case hasControl(t.value):
			problems = append(problems, key+" must be a single line without control characters")
		}
	}
	return problems
}

// validateListenerBlockers checks listener.blockers (specs/listener-story/SPEC.md §2, §4).
func validateListenerBlockers(b ListenerBlockers) []string {
	var problems []string
	switch {
	case strings.TrimSpace(b.LinkType) == "":
		problems = append(problems, "listener.blockers.link_type is required")
	case b.LinkType != strings.TrimSpace(b.LinkType) || hasControl(b.LinkType):
		problems = append(problems, fmt.Sprintf("listener.blockers.link_type %q must be one line without leading or trailing whitespace", b.LinkType))
	}
	if len(b.DoneStatuses) == 0 {
		problems = append(problems, "listener.blockers.done_statuses is required (at least one)")
	}
	for i, s := range b.DoneStatuses {
		if strings.TrimSpace(s) == "" || hasControl(s) {
			problems = append(problems, fmt.Sprintf("listener.blockers.done_statuses[%d] %q must be a non-empty status on one line", i, s))
		}
	}
	return problems
}

// validateListenerStory checks the bounds of listener.story (specs/listener-story/SPEC.md §2).
func validateListenerStory(s ListenerStory) []string {
	var problems []string
	for _, b := range []struct {
		key           string
		value, lo, hi int
	}{
		{"listener.story.max_services", s.MaxServices, minListenerStoryMaxServices, maxListenerStoryMaxServices},
		{"listener.story.max_refs", s.MaxRefs, minListenerStoryMaxRefs, maxListenerStoryMaxRefs},
		{"listener.story.max_tasks", s.MaxTasks, minListenerStoryMaxTasks, maxListenerStoryMaxTasks},
		{"listener.story.max_tasks_per_service", s.MaxTasksPerService, minListenerStoryMaxPerService, maxListenerStoryMaxPerService},
		{"listener.story.max_catalog", s.MaxCatalog, minListenerStoryMaxCatalog, maxListenerStoryMaxCatalog},
	} {
		if b.value < b.lo || b.value > b.hi {
			problems = append(problems, fmt.Sprintf("%s must be between %d and %d, got %d", b.key, b.lo, b.hi, b.value))
		}
	}
	if v := s.MaxCostUSD; v != nil && (*v <= 0 || math.IsNaN(*v) || math.IsInf(*v, 0)) {
		problems = append(problems, fmt.Sprintf("listener.story.max_cost_usd must be positive and finite, got %v", *v))
	}
	return problems
}

// listenerStoryProblems are listener.story's cross-checks: a plan creates children (jira.create),
// lists the groups' projects (gitlab.api_token_env) and links the children of one service, which
// only listener.blockers reads.
func listenerStoryProblems(cfg Config) []string {
	if cfg.Listener == nil || cfg.Listener.Story == nil {
		return nil
	}
	var problems []string
	if cfg.Jira == nil || cfg.Jira.Create == nil {
		problems = append(problems, "listener.story needs jira.create: the plan creates the Epic's child tickets")
	}
	if cfg.GitLab == nil || cfg.GitLab.APITokenEnv == "" {
		problems = append(problems, "listener.story needs gitlab.api_token_env: the plan lists the allowed groups' projects")
	}
	if cfg.Listener.Blockers == nil {
		problems = append(problems, "listener.story needs listener.blockers: the plan links the tasks of one service, and only listener.blockers reads the links")
	}
	return problems
}

// gitlabUsername is a GitLab username as listener.review.denied holds it.
var gitlabUsername = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)

// listenerReviewProblems is listener.review's bounds and its cross-check: the threads are read with
// the read-only API token (the notes are written with gitlab.token_env, which the listener has).
func listenerReviewProblems(cfg Config) []string {
	if cfg.Listener == nil || cfg.Listener.Review == nil {
		return nil
	}
	p := cfg.Listener.Review
	var problems []string
	if cfg.GitLab == nil || cfg.GitLab.APITokenEnv == "" {
		problems = append(problems, "listener.review needs gitlab.api_token_env: the merge request's threads are read with the read-only API token")
	}
	if p.Settle < 0 || p.Settle > maxListenerReviewSettle {
		problems = append(problems, fmt.Sprintf("listener.review.settle must be between 0s and %s, got %s", maxListenerReviewSettle, p.Settle))
	}
	if p.MaxRounds < 1 || p.MaxRounds > maxListenerReviewMaxRounds {
		problems = append(problems, fmt.Sprintf("listener.review.max_rounds must be between 1 and %d, got %d", maxListenerReviewMaxRounds, p.MaxRounds))
	}
	if len(p.Denied) > maxListenerReviewDenied {
		problems = append(problems, fmt.Sprintf("listener.review.denied holds at most %d usernames", maxListenerReviewDenied))
	}
	for _, u := range p.Denied {
		if !gitlabUsername.MatchString(u) {
			problems = append(problems, fmt.Sprintf("listener.review.denied: %q is not a GitLab username", u))
		}
	}
	return problems
}

// listenerPipelineProblems is listener.pipeline's cross-check: the pipeline is read with the
// read-only API token.
func listenerPipelineProblems(cfg Config) []string {
	if cfg.Listener == nil || cfg.Listener.Pipeline == nil || (cfg.GitLab != nil && cfg.GitLab.APITokenEnv != "") {
		return nil
	}
	return []string{"listener.pipeline needs gitlab.api_token_env: the merge request's pipeline is read with the read-only API token"}
}

// hasControl reports whether s holds a control character, a newline included.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// jqlListProblems requires a non-empty list of values the listener can put in a JQL string.
func jqlListProblems(key string, values []string) []string {
	if len(values) == 0 {
		return []string{key + " is required (at least one)"}
	}
	var problems []string
	for i, v := range values {
		if p := jqlValueProblem(v); p != "" {
			problems = append(problems, fmt.Sprintf("%s[%d] %q %s", key, i, v, p))
		}
	}
	return problems
}

// jqlValueProblem is why s cannot be a JQL value, or "": one printable, non-empty line without
// a double quote or a backslash, so quoting it is total.
func jqlValueProblem(s string) string {
	if strings.TrimSpace(s) == "" {
		return "must not be empty"
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r == '"' || r == '\\' || !unicode.IsPrint(r) }) {
		return `must be one printable line without " or \`
	}
	return ""
}

// GitLabConfig is the gitlab section: where services are cloned from and the token variable.
// The token itself is never part of it.
type GitLabConfig struct {
	// BaseURL is stored without a trailing "/"; it may carry a context path.
	BaseURL  string
	TokenEnv string
	// APITokenEnv names the read-only API token of orchestrator revise (specs/revise/SPEC.md §2),
	// never the listener's git token.
	APITokenEnv string
	Username    string
	// AllowedGroups are project-path prefixes: a clone is allowed only from under one.
	AllowedGroups []string

	// literalSecrets lists the gitlabSecretKeys the YAML set, without their values, which
	// validateGitLab rejects.
	literalSecrets []string
}

// gitlabSecretKeys are keys that would put a credential into the file.
var gitlabSecretKeys = []string{"token", "api_token", "password", "pat"}

// UnmarshalYAML defaults the username and records which literal secret keys were present
// without keeping their values.
func (g *GitLabConfig) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var raw struct {
		BaseURL       string   `yaml:"base_url"`
		TokenEnv      string   `yaml:"token_env"`
		APITokenEnv   string   `yaml:"api_token_env"`
		Username      *string  `yaml:"username"`
		AllowedGroups []string `yaml:"allowed_groups"`

		// The gitlabSecretKeys, declared only so a strict decode accepts them and validateGitLab
		// can reject them with its own message; their values are discarded.
		Token    any `yaml:"token"`
		APIToken any `yaml:"api_token"`
		Password any `yaml:"password"`
		PAT      any `yaml:"pat"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	var keys map[string]interface{}
	if err := unmarshal(&keys); err != nil {
		return err
	}
	var literal []string
	for _, k := range gitlabSecretKeys {
		if _, ok := keys[k]; ok {
			literal = append(literal, k)
		}
	}
	username := defaultGitLabUsername
	if raw.Username != nil {
		username = *raw.Username
	}
	*g = GitLabConfig{
		BaseURL:        strings.TrimRight(raw.BaseURL, "/"),
		TokenEnv:       raw.TokenEnv,
		APITokenEnv:    raw.APITokenEnv,
		Username:       username,
		AllowedGroups:  raw.AllowedGroups,
		literalSecrets: literal,
	}
	return nil
}

// validateGitLab checks the gitlab section's shape (SPEC.md §2).
func validateGitLab(g GitLabConfig) []string {
	problems := gitlabBaseURLProblems(g.BaseURL)

	// One of the two tokens: the listener's git token, or revise's read-only API token.
	if g.TokenEnv == "" && g.APITokenEnv == "" {
		problems = append(problems, "gitlab.token_env is required")
	} else if g.TokenEnv != "" && !envNamePattern.MatchString(g.TokenEnv) {
		problems = append(problems, fmt.Sprintf("gitlab.token_env %q is not a valid environment variable name", g.TokenEnv))
	}
	if g.APITokenEnv != "" && !envNamePattern.MatchString(g.APITokenEnv) {
		problems = append(problems, fmt.Sprintf("gitlab.api_token_env %q is not a valid environment variable name", g.APITokenEnv))
	} else if g.APITokenEnv != "" && g.APITokenEnv == g.TokenEnv {
		problems = append(problems, "gitlab.api_token_env must not be gitlab.token_env: the API token is read-only, the git token is not")
	}
	for _, k := range g.literalSecrets {
		problems = append(problems, fmt.Sprintf("gitlab.%s must not be set in the configuration file; "+
			"name an environment variable via gitlab.token_env instead", k))
	}
	if g.Username == "" || strings.ContainsFunc(g.Username, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) {
		problems = append(problems, fmt.Sprintf("gitlab.username %q must be a non-empty name without whitespace", g.Username))
	}

	if len(g.AllowedGroups) == 0 {
		problems = append(problems, "gitlab.allowed_groups is required (at least one group)")
	}
	for i, grp := range g.AllowedGroups {
		if !gitlabPathPattern.MatchString(grp) || hasDotSegment(grp) {
			problems = append(problems, fmt.Sprintf(
				"gitlab.allowed_groups[%d] %q must be a project-path prefix of letters, digits, _ . - separated by / (no . or .. segment)",
				i, grp))
		}
	}
	return problems
}

// hasDotSegment reports whether a slash-separated path has a "." or ".." segment.
func hasDotSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// gitlabBaseURLProblems accepts an absolute https URL with no userinfo, query or fragment; plain
// http only for a loopback host.
func gitlabBaseURLProblems(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{"gitlab.base_url is required"}
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" {
		return []string{fmt.Sprintf("gitlab.base_url %q must be an absolute https URL", raw)}
	}
	var problems []string
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && jiraLoopbackHosts[strings.ToLower(u.Hostname())]:
	default:
		problems = append(problems, fmt.Sprintf(
			"gitlab.base_url %q must use https (http is allowed only for localhost, 127.0.0.1 and ::1)", raw))
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		problems = append(problems, fmt.Sprintf("gitlab.base_url %q must not have a query or fragment", raw))
	}
	if u.User != nil {
		problems = append(problems, "gitlab.base_url must not contain credentials; name an environment variable via gitlab.token_env instead")
	}
	return problems
}

// gitlabAPIProblems reports what would stop revise from reading the GitLab API (specs/revise/
// SPEC.md §2): the section, api_token_env and its variable. It names the variable, never its value.
func gitlabAPIProblems(g *GitLabConfig, getenv func(string) string) []string {
	if g == nil {
		return []string{"orchestrator revise needs a gitlab section with base_url, allowed_groups and api_token_env"}
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	switch {
	case g.APITokenEnv == "":
		return []string{"orchestrator revise needs gitlab.api_token_env: the variable holding a read-only GitLab API token (scope read_api)"}
	case strings.TrimSpace(getenv(g.APITokenEnv)) == "":
		return []string{fmt.Sprintf("gitlab.api_token_env names %s, which is not set", g.APITokenEnv)}
	}
	return nil
}

// listenerCredentialProblems reports what would stop the listener from authenticating to GitLab:
// a missing section, or a token variable that is unset or blank. It names the variable, never its
// value.
func listenerCredentialProblems(g *GitLabConfig, getenv func(string) string) []string {
	if g == nil {
		return []string{"the listener needs a gitlab section in the configuration"}
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if g.TokenEnv != "" && strings.TrimSpace(getenv(g.TokenEnv)) == "" {
		return []string{fmt.Sprintf("gitlab.token_env names %s, which is not set", g.TokenEnv)}
	}
	return nil
}
