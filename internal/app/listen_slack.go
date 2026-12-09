package app

import (
	"context"
	"fmt"
	"os"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/slack"
)

// newListenerSlack builds the Slack client of listener.slack (specs/slack-listener/SPEC.md §2). With
// newListenerJiraClient it is a place the credential values are read from the environment; it calls
// nothing. logf may be nil.
func newListenerSlack(cfg config.Config, logf func(format string, args ...any)) *slack.Client {
	s := cfg.Listener.Slack
	return slack.New(slack.Options{
		BotToken: os.Getenv(s.BotTokenEnv), AppToken: os.Getenv(s.AppTokenEnv),
		BotTokenEnv: s.BotTokenEnv, AppTokenEnv: s.AppTokenEnv,
		Logf: logf,
	})
}

// checkSlackNetwork is doctor --network's Slack check: auth.test with the bot token, reporting the
// bot's user and team (MVP.md §55.1).
func checkSlackNetwork(ctx context.Context, cfg config.Config) (checkOutcome, error) {
	id, err := newListenerSlack(cfg, nil).Me(ctx)
	if err != nil {
		return checkOutcome{}, err
	}
	return checkOutcome{text: fmt.Sprintf("Slack answers listener.slack.bot_token_env (%s) as %s (%s) in %s (%s)",
		cfg.Listener.Slack.BotTokenEnv, id.User, id.UserID, id.Team, id.TeamID)}, nil
}
