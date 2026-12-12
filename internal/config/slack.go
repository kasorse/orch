// This file defines and validates listener.slack (specs/slack-listener/SPEC.md §1): Slack as the
// listener's second source of tasks. Validate checks the section whenever it is present;
// ValidateDependencies checks its two variables only with DependencyOptions.Listener.
package config

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/listener"
)

// listener.slack.mode values (SPEC.md D2, A3): no default.
const (
	SlackModeAuto    = "auto"
	SlackModeApprove = "approve"
)

// Bounds of listener.slack.
const (
	defaultListenerSlackExpire = 24 * time.Hour
	minListenerSlackExpire     = time.Hour
	maxListenerSlackExpire     = 7 * 24 * time.Hour
	maxListenerSlackUsers      = 200
)

var (
	// slackEnvName is an upper-case variable name: the listener hands the names to its runs, which
	// refuse any other (the task file's scrub list).
	slackEnvName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	slackUserID  = regexp.MustCompile(`^[UW][A-Z0-9]+$`)
	// slackChannelID is a channel (C), a direct conversation (D) or a private group (G).
	slackChannelID = regexp.MustCompile(`^[CDG][A-Z0-9]+$`)
)

// slackSecretKeys are keys that would put a Slack token into the file.
var slackSecretKeys = []string{"bot_token", "app_token"}

// ListenerSlack is listener.slack. The tokens themselves are never part of it: only the names of
// the variables holding them.
type ListenerSlack struct {
	// BotTokenEnv names the bot token (xoxb-…), the Web API's.
	BotTokenEnv string
	// AppTokenEnv names the app-level token (xapp-…, connections:write), Socket Mode's.
	AppTokenEnv string
	// Users are the Slack user IDs that may start a run and press a button.
	Users []string
	// Mode is auto (a message runs at once) or approve (the plan is posted with Run and Cancel).
	Mode string
	// Channels maps a channel ID to the service its messages go to.
	Channels map[string]string
	// Services maps a service not cloned yet to its GitLab project path.
	Services map[string]string
	// Expire is how long a plan or a question waits for an answer.
	Expire time.Duration

	// literalSecrets lists the slackSecretKeys the YAML set, without their values, which
	// validateListenerSlack rejects.
	literalSecrets []string
}

// UnmarshalYAML defaults expire and records which literal token keys were present without keeping
// their values.
func (s *ListenerSlack) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var raw struct {
		BotTokenEnv string            `yaml:"bot_token_env"`
		AppTokenEnv string            `yaml:"app_token_env"`
		Users       []string          `yaml:"users"`
		Mode        string            `yaml:"mode"`
		Channels    map[string]string `yaml:"channels"`
		Services    map[string]string `yaml:"services"`
		Expire      string            `yaml:"expire"`

		// The slackSecretKeys, declared only so a strict decode accepts them and
		// validateListenerSlack can reject them with its own message; their values are discarded.
		BotToken any `yaml:"bot_token"`
		AppToken any `yaml:"app_token"`
	}
	if err := unmarshal(&raw); err != nil {
		return err
	}
	var keys map[string]interface{}
	if err := unmarshal(&keys); err != nil {
		return err
	}
	var literal []string
	for _, k := range slackSecretKeys {
		if _, ok := keys[k]; ok {
			literal = append(literal, k)
		}
	}
	expire, err := parseDurationField("listener.slack.expire", raw.Expire)
	if err != nil {
		return err
	}
	if raw.Expire == "" {
		expire = defaultListenerSlackExpire
	}
	*s = ListenerSlack{
		BotTokenEnv: raw.BotTokenEnv, AppTokenEnv: raw.AppTokenEnv, Users: raw.Users, Mode: raw.Mode,
		Channels: raw.Channels, Services: raw.Services, Expire: expire, literalSecrets: literal,
	}
	return nil
}

// validateListenerSlack checks listener.slack's shape (SPEC.md §1). The services' projects must be
// under gitlab.allowed_groups; without a gitlab section (itself refused for a listener) that check
// is left out.
func validateListenerSlack(s ListenerSlack, gl *GitLabConfig) []string {
	var problems []string
	for _, k := range s.literalSecrets {
		problems = append(problems, fmt.Sprintf("listener.slack.%s must not be set in the configuration file; "+
			"name an environment variable via listener.slack.%s_env instead", k, k))
	}
	for _, v := range []struct{ key, value string }{
		{"listener.slack.bot_token_env", s.BotTokenEnv}, {"listener.slack.app_token_env", s.AppTokenEnv},
	} {
		switch {
		case v.value == "":
			problems = append(problems, v.key+" is required")
		case !slackEnvName.MatchString(v.value):
			problems = append(problems, fmt.Sprintf("%s %q must be an upper-case environment variable name", v.key, v.value))
		}
	}
	if s.BotTokenEnv != "" && s.BotTokenEnv == s.AppTokenEnv {
		problems = append(problems, "listener.slack.bot_token_env and listener.slack.app_token_env must differ: the bot token and the app-level token are two tokens")
	}

	switch {
	case len(s.Users) == 0:
		problems = append(problems, "listener.slack.users is required (at least one user ID): only they start a run or press a button")
	case len(s.Users) > maxListenerSlackUsers:
		problems = append(problems, fmt.Sprintf("listener.slack.users holds at most %d user IDs, got %d", maxListenerSlackUsers, len(s.Users)))
	}
	for i, u := range s.Users {
		if !slackUserID.MatchString(u) {
			problems = append(problems, fmt.Sprintf("listener.slack.users[%d] %q is not a Slack user ID (U… or W…)", i, u))
		}
	}

	switch s.Mode {
	case SlackModeAuto, SlackModeApprove:
	case "":
		problems = append(problems, "listener.slack.mode is required: auto (a message runs at once) or approve (the plan is posted with Run and Cancel)")
	default:
		problems = append(problems, fmt.Sprintf("listener.slack.mode must be auto or approve, got %q", s.Mode))
	}

	for _, ch := range sortedKeys(s.Channels) {
		if !slackChannelID.MatchString(ch) {
			problems = append(problems, fmt.Sprintf("listener.slack.channels: %q is not a Slack channel ID (C…, D… or G…)", ch))
		}
		if svc := s.Channels[ch]; !listener.ValidService(svc) {
			problems = append(problems, fmt.Sprintf("listener.slack.channels.%s: %q is not a service name (letters, digits, . _ -, at most 64)", ch, svc))
		}
	}
	for _, svc := range sortedKeys(s.Services) {
		key := "listener.slack.services." + svc
		if !listener.ValidService(svc) {
			problems = append(problems, fmt.Sprintf("listener.slack.services: %q is not a service name (letters, digits, . _ -, at most 64)", svc))
			key = "listener.slack.services"
		}
		project := s.Services[svc]
		switch {
		case !gitlabPathPattern.MatchString(project) || hasDotSegment(project) || !strings.Contains(project, "/"):
			problems = append(problems, fmt.Sprintf("%s %q must be a GitLab project path <group>/<project> of letters, digits, _ . - (no . or .. segment)", key, project))
		case gl != nil && !listener.Allowed(project, gl.AllowedGroups):
			problems = append(problems, fmt.Sprintf("%s %q is not under gitlab.allowed_groups (%s)", key, project, strings.Join(gl.AllowedGroups, ", ")))
		}
	}

	if s.Expire < minListenerSlackExpire || s.Expire > maxListenerSlackExpire {
		problems = append(problems, fmt.Sprintf("listener.slack.expire must be between %s and %s, got %s", minListenerSlackExpire, maxListenerSlackExpire, s.Expire))
	}
	return problems
}

// listenerSlackProblems is listener.slack's validation when the section is present.
func listenerSlackProblems(cfg Config) []string {
	if cfg.Listener == nil || cfg.Listener.Slack == nil {
		return nil
	}
	return validateListenerSlack(*cfg.Listener.Slack, cfg.GitLab)
}

// slackCredentialProblems reports a Slack token variable that is unset or blank, with
// DependencyOptions.Listener. It names the variable, never its value.
func slackCredentialProblems(l *ListenerConfig, getenv func(string) string) []string {
	if l == nil || l.Slack == nil {
		return nil
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	var problems []string
	for _, v := range []struct{ key, name string }{
		{"listener.slack.bot_token_env", l.Slack.BotTokenEnv}, {"listener.slack.app_token_env", l.Slack.AppTokenEnv},
	} {
		if v.name != "" && strings.TrimSpace(getenv(v.name)) == "" {
			problems = append(problems, fmt.Sprintf("%s names %s, which is not set", v.key, v.name))
		}
	}
	return problems
}

// SlackEnvNames are the two variables of listener.slack, nil without the section.
func (l *ListenerConfig) SlackEnvNames() []string {
	if l == nil || l.Slack == nil {
		return nil
	}
	return slices.DeleteFunc([]string{l.Slack.BotTokenEnv, l.Slack.AppTokenEnv}, func(n string) bool { return n == "" })
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
