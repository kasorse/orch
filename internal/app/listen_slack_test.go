package app

import (
	"slices"
	"testing"

	"github.com/kasorse/orch/internal/config"
)

// The Slack tokens join the variables every run removes from its processes (specs/slack-listener/
// SPEC.md §1); without listener.slack the list is as before.
func TestListenerScrubEnv_Slack(t *testing.T) {
	j := config.JiraConfig{TokenEnv: "JIRA_API_TOKEN", EmailEnv: "JIRA_EMAIL"}
	g := config.GitLabConfig{TokenEnv: "GITLAB_TOKEN"}
	cfg := config.Config{Jira: &j, GitLab: &g, Listener: &config.ListenerConfig{}}
	before := []string{"JIRA_API_TOKEN", "JIRA_EMAIL", "GITLAB_TOKEN"}
	if got := listenerScrubEnv(cfg); !slices.Equal(got, before) {
		t.Errorf("without listener.slack: %q, want %q", got, before)
	}
	cfg.Listener.Slack = &config.ListenerSlack{BotTokenEnv: "SLACK_BOT_TOKEN", AppTokenEnv: "SLACK_APP_TOKEN"}
	want := append(slices.Clone(before), "SLACK_BOT_TOKEN", "SLACK_APP_TOKEN")
	if got := listenerScrubEnv(cfg); !slices.Equal(got, want) {
		t.Errorf("with listener.slack: %q, want %q", got, want)
	}
	for _, n := range want {
		if !scrubEnvNameRE.MatchString(n) {
			t.Errorf("%s is not a name a task file accepts", n)
		}
	}
}
