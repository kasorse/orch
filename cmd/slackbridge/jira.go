package main

import (
	"context"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/jira"
)

// Ticket is the issue as internal/jira reads it for run --jira.
type Ticket = domain.Ticket

// TicketReader reads a ticket; a fake in tests.
type TicketReader func(ctx context.Context, key string) (Ticket, error)

// jiraReader reads tickets with the core's client: no redirects, retries, a strictly validated
// answer, and credentials that never print.
func jiraReader(j *JiraConfig) TicketReader {
	return func(ctx context.Context, key string) (Ticket, error) {
		env := os.Environ()
		if j.EnvCommand != "" {
			extra, err := envFromCommand(ctx, j.EnvCommand)
			if err != nil {
				return Ticket{}, err
			}
			env = mergeEnv(env, extra)
		}
		get := func(name string) string {
			for i := len(env) - 1; i >= 0; i-- {
				if k, v, _ := strings.Cut(env[i], "="); k == name {
					return v
				}
			}
			return ""
		}
		c := jira.NewHTTPClient(jira.Options{
			BaseURL: j.BaseURL, Auth: jira.AuthBasic, EmailEnv: j.EmailEnv, TokenEnv: j.TokenEnv,
			Timeout: 15 * time.Second, MaxRetries: 1, UserAgent: "slackbridge",
		}, jira.NewCredentials(jira.AuthBasic, get(j.EmailEnv), get(j.TokenEnv)))
		return c.Fetch(ctx, key)
	}
}

var summaryTagRE = regexp.MustCompile(`\[([^\]]+)\]`)

// ProjectFor picks the project whose jira_match names one of the ticket's components, labels
// or [tags] in the summary. Components win over labels, labels over tags; "" when nothing
// matches or two projects tie.
func (c *Config) ProjectFor(t Ticket) string {
	var tags []string
	for _, m := range summaryTagRE.FindAllStringSubmatch(t.Summary, -1) {
		tags = append(tags, m[1])
	}
	for _, values := range [][]string{t.Components, t.Labels, tags} {
		found := ""
		for _, name := range c.ProjectNames() {
			if matchesAny(c.Projects[name].JiraMatch, values) {
				if found != "" {
					return ""
				}
				found = name
			}
		}
		if found != "" {
			return found
		}
	}
	return ""
}

func matchesAny(want, values []string) bool {
	for _, w := range want {
		for _, v := range values {
			if strings.EqualFold(strings.TrimSpace(v), w) {
				return true
			}
		}
	}
	return false
}
