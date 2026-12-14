package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const listenerSlackYAML = `  slack:
    bot_token_env: SLACK_BOT_TOKEN
    app_token_env: SLACK_APP_TOKEN
    users: [U0123456789, W0123456789]
    mode: approve
    channels:
      C0123456789: web
    services:
      web: backend/web
`

// withSlackYAML puts the lines under listener, before the gitlab section of listenerYAML.
func withSlackYAML(lines string) string {
	return strings.Replace(listenerYAML, "gitlab:\n", lines+"gitlab:\n", 1)
}

func validListenerSlack() ListenerSlack {
	return ListenerSlack{
		BotTokenEnv: "SLACK_BOT_TOKEN", AppTokenEnv: "SLACK_APP_TOKEN", Users: []string{"U0123456789"}, Mode: SlackModeAuto,
		Channels: map[string]string{"C0123456789": "web"}, Services: map[string]string{"web": "backend/web"}, Expire: 24 * time.Hour,
	}
}

func TestLoad_ListenerSlack(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, withSlackYAML(listenerSlackYAML)))
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Listener.Slack
	if s == nil {
		t.Fatal("listener.slack not loaded")
	}
	if s.BotTokenEnv != "SLACK_BOT_TOKEN" || s.AppTokenEnv != "SLACK_APP_TOKEN" || s.Mode != SlackModeApprove ||
		!slices.Equal(s.Users, []string{"U0123456789", "W0123456789"}) || s.Channels["C0123456789"] != "web" ||
		s.Services["web"] != "backend/web" || s.Expire != 24*time.Hour {
		t.Errorf("listener.slack = %+v", s)
	}
	if err := Validate(withListenerSections(cfg)); err != nil {
		t.Errorf("valid listener.slack: %v", err)
	}
}

// Without the section nothing changes: no Slack, no Slack variable.
func TestLoad_ListenerWithoutSlack(t *testing.T) {
	cfg, err := Load(writeTempConfig(t, listenerYAML))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listener.Slack != nil || cfg.Listener.SlackEnvNames() != nil {
		t.Errorf("listener.slack = %+v, want nil", cfg.Listener.Slack)
	}
	for _, n := range cfg.CredentialEnvNames() {
		if strings.HasPrefix(n, "SLACK") {
			t.Errorf("CredentialEnvNames() names %s without listener.slack", n)
		}
	}
}

func TestLoad_ListenerSlackLiteralTokensRefused(t *testing.T) {
	yaml := listenerSlackYAML + "    bot_token: not-a-token\n    app_token: not-either\n"
	cfg, err := Load(writeTempConfig(t, withSlackYAML(yaml)))
	if err != nil {
		t.Fatalf("the literal keys are in the schema, so Load accepts them for Validate to refuse: %v", err)
	}
	err = Validate(withListenerSections(cfg))
	if err == nil {
		t.Fatal("literal tokens accepted")
	}
	for _, want := range []string{"listener.slack.bot_token must not be set", "listener.slack.app_token must not be set"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err lacks %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "not-a-token") || strings.Contains(err.Error(), "not-either") {
		t.Errorf("err quotes the literal value: %v", err)
	}
}

func TestLoad_ListenerSlackUnknownKeyRefused(t *testing.T) {
	if _, err := Load(writeTempConfig(t, withSlackYAML(listenerSlackYAML+"    workspace: T1\n"))); err == nil {
		t.Fatal("an unknown key under listener.slack was accepted")
	}
}

func TestValidateListenerSlack(t *testing.T) {
	gl := validGitLab()
	if p := validateListenerSlack(validListenerSlack(), &gl); len(p) != 0 {
		t.Fatalf("valid section: %v", p)
	}
	many := make([]string, maxListenerSlackUsers+1)
	for i := range many {
		many[i] = "U1"
	}
	cases := []struct {
		name   string
		mutate func(*ListenerSlack)
		want   string
	}{
		{"no bot token env", func(s *ListenerSlack) { s.BotTokenEnv = "" }, "listener.slack.bot_token_env is required"},
		{"no app token env", func(s *ListenerSlack) { s.AppTokenEnv = "" }, "listener.slack.app_token_env is required"},
		{"lower-case env", func(s *ListenerSlack) { s.BotTokenEnv = "slack_bot" }, "must be an upper-case environment variable name"},
		{"one variable for both", func(s *ListenerSlack) { s.AppTokenEnv = s.BotTokenEnv }, "must differ"},
		{"no users", func(s *ListenerSlack) { s.Users = nil }, "listener.slack.users is required"},
		{"too many users", func(s *ListenerSlack) { s.Users = many }, "at most 200"},
		{"not a user ID", func(s *ListenerSlack) { s.Users = []string{"@alice"} }, `listener.slack.users[0] "@alice" is not a Slack user ID`},
		{"lower-case user ID", func(s *ListenerSlack) { s.Users = []string{"u0123"} }, "is not a Slack user ID"},
		{"no mode", func(s *ListenerSlack) { s.Mode = "" }, "listener.slack.mode is required"},
		{"unknown mode", func(s *ListenerSlack) { s.Mode = "manual" }, `must be auto or approve, got "manual"`},
		{"channel name, not ID", func(s *ListenerSlack) { s.Channels = map[string]string{"#general": "web"} }, `"#general" is not a Slack channel ID`},
		{"channel's bad service", func(s *ListenerSlack) { s.Channels = map[string]string{"C1": "../web"} }, `listener.slack.channels.C1: "../web" is not a service name`},
		{"bad service name", func(s *ListenerSlack) { s.Services = map[string]string{"-web": "backend/web"} }, `"-web" is not a service name`},
		{"project without group", func(s *ListenerSlack) { s.Services = map[string]string{"web": "web"} }, "must be a GitLab project path"},
		{"project with ..", func(s *ListenerSlack) { s.Services = map[string]string{"web": "backend/../web"} }, "must be a GitLab project path"},
		{"project outside the groups", func(s *ListenerSlack) { s.Services = map[string]string{"web": "frontend/web"} }, "is not under gitlab.allowed_groups"},
		{"expire too short", func(s *ListenerSlack) { s.Expire = 30 * time.Minute }, "listener.slack.expire must be between 1h0m0s and 168h0m0s"},
		{"expire too long", func(s *ListenerSlack) { s.Expire = 8 * 24 * time.Hour }, "listener.slack.expire must be between"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := validListenerSlack()
			tc.mutate(&s)
			p := validateListenerSlack(s, &gl)
			if !strings.Contains(strings.Join(p, "\n"), tc.want) {
				t.Errorf("problems = %q, want one with %q", p, tc.want)
			}
		})
	}
}

func TestValidateDependencies_ListenerSlackVariables(t *testing.T) {
	cfg := validConfig()
	j, g, l, s := validJira(), validGitLab(), validListener(), validListenerSlack()
	l.Slack = &s
	cfg.Jira, cfg.GitLab, cfg.Listener = &j, &g, &l
	env := map[string]string{"JEV_API_KEY": "k", "JIRA_EMAIL": "e", "JIRA_API_TOKEN": "t", "GITLAB_TOKEN": "g"}
	opts := DependencyOptions{Listener: true, getenv: func(n string) string { return env[n] }}
	err := ValidateDependencies(cfg, FakeDependencyChecker{}, opts)
	for _, want := range []string{"listener.slack.bot_token_env names SLACK_BOT_TOKEN, which is not set", "listener.slack.app_token_env names SLACK_APP_TOKEN, which is not set"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	env["SLACK_BOT_TOKEN"], env["SLACK_APP_TOKEN"] = "b", "a"
	if err := ValidateDependencies(cfg, FakeDependencyChecker{}, opts); err != nil && strings.Contains(err.Error(), "listener.slack") {
		t.Errorf("both set: %v", err)
	}
	// Without Listener the variables are not needed: a run never reads them.
	delete(env, "SLACK_BOT_TOKEN")
	if err := ValidateDependencies(cfg, FakeDependencyChecker{}, DependencyOptions{getenv: opts.getenv}); err != nil && strings.Contains(err.Error(), "listener.slack") {
		t.Errorf("without Listener: %v", err)
	}
}

func TestConfig_CredentialEnvNames_Slack(t *testing.T) {
	cfg := validConfig()
	l, s := validListener(), validListenerSlack()
	l.Slack = &s
	cfg.Listener = &l
	got := cfg.CredentialEnvNames()
	if !slices.Contains(got, "SLACK_BOT_TOKEN") || !slices.Contains(got, "SLACK_APP_TOKEN") {
		t.Errorf("CredentialEnvNames() = %q, lacks the Slack variables", got)
	}
}
