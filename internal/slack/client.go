// Package slack is the Jira listener's Slack client (specs/slack-listener/SPEC.md §2): the Web API
// calls (auth.test, chat.postMessage, chat.update, reactions.add) and the Socket Mode loop, moved
// from feat/slackbridge's cmd/slackbridge (866d272: slackPoster, the event loop, the action IDs).
//
// It is the only package that imports slack-go, and it imports nothing of the core but domain and
// apperr (boundary_test.go). Its API is values: no slack-go type leaves it. Every error is an
// *apperr.SlackError with the tokens redacted.
package slack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	slackgo "github.com/slack-go/slack"
)

// The action IDs of the buttons (feat/slackbridge's, as they were).
const (
	ActionRun    = "orch_run"
	ActionCancel = "orch_cancel"
	ActionForce  = "orch_force"
)

// Button styles.
const (
	StyleDefault = ""
	StylePrimary = "primary"
	StyleDanger  = "danger"
)

const (
	defaultAPIURL        = "https://slack.com/api/"
	defaultTimeout       = 30 * time.Second
	defaultMaxRetries    = 3
	defaultMaxRetryAfter = time.Minute
	maxReconnectWait     = time.Minute
	// resetAfter is how long a Socket Mode session must have lasted for the next reconnection to
	// start again from the shortest wait.
	resetAfter = time.Minute
	redacted   = "[REDACTED]"
)

// authCodes are the error codes of a token Slack refuses (SPEC.md §2.2).
var authCodes = map[string]bool{"invalid_auth": true, "token_revoked": true, "account_inactive": true, "not_authed": true}

// slackCode is the shape of Slack's error codes; anything else is not quoted as a code.
var slackCode = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// tokenShape catches a Slack token even when it is not one of the client's own.
var tokenShape = regexp.MustCompile(`x(ox[a-z]|app)-[A-Za-z0-9-]+`)

// Options configure a Client. The tokens are the values app read from the variables
// listener.slack names; the names are for messages only.
type Options struct {
	BotToken, AppToken       string
	BotTokenEnv, AppTokenEnv string
	// APIURL is the Web API's base, ending in "/"; empty is Slack's. Tests point it at httptest.
	APIURL string
	// Timeout bounds one Web API request; zero is 30s.
	Timeout time.Duration
	// MaxRetries bounds the retries of a call Slack answered 429; zero is 3, negative none.
	MaxRetries int
	// MaxRetryAfter caps the wait a 429's Retry-After asks for; zero is a minute.
	MaxRetryAfter time.Duration
	// Reconnect is the wait before the n-th consecutive reconnection of Socket Mode (n from 1); nil
	// doubles from a second up to a minute.
	Reconnect func(n int) time.Duration
	// Logf receives the client's log lines, tokens redacted; nil discards them.
	Logf func(format string, args ...any)
}

// Client calls Slack for the listener. It is safe for concurrent use.
type Client struct {
	opts Options
	api  *slackgo.Client

	mu   sync.Mutex
	self string
}

// Identity is what auth.test answers: the bot's user and its workspace.
type Identity struct {
	UserID, User string
	TeamID, Team string
}

// Button is one button of PostButtons. Value comes back in the action's Event.
type Button struct {
	ActionID string
	Text     string
	Value    string
	Style    string
}

// RunButton, CancelButton and ForceButton are the listener's three buttons, carrying key.
func RunButton(key string) Button {
	return Button{ActionID: ActionRun, Text: "Run", Value: key, Style: StylePrimary}
}

func CancelButton(key string) Button {
	return Button{ActionID: ActionCancel, Text: "Cancel", Value: key, Style: StyleDanger}
}

func ForceButton(key string) Button {
	return Button{ActionID: ActionForce, Text: "Run anyway", Value: key}
}

// New builds a client; it calls nothing.
func New(opts Options) *Client {
	if opts.APIURL == "" {
		opts.APIURL = defaultAPIURL
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.MaxRetries == 0 {
		opts.MaxRetries = defaultMaxRetries
	}
	if opts.MaxRetryAfter <= 0 {
		opts.MaxRetryAfter = defaultMaxRetryAfter
	}
	if opts.Reconnect == nil {
		opts.Reconnect = defaultReconnect
	}
	c := &Client{opts: opts}
	httpClient := &http.Client{
		Timeout: opts.Timeout,
		// A redirect is answered as it is: the token never follows it anywhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	c.api = slackgo.New(opts.BotToken,
		slackgo.OptionHTTPClient(httpClient),
		slackgo.OptionAPIURL(opts.APIURL),
		slackgo.OptionAppLevelToken(opts.AppToken),
		slackgo.OptionLog(logSink{c}),
	)
	return c
}

func defaultReconnect(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	if n > 7 {
		return maxReconnectWait
	}
	return min(time.Second<<(n-1), maxReconnectWait)
}

// Me is auth.test: the bot's own user, whose messages Listen ignores.
func (c *Client) Me(ctx context.Context) (Identity, error) {
	var res *slackgo.AuthTestResponse
	err := c.call(ctx, "auth.test", func(ctx context.Context) error {
		r, err := c.api.AuthTestContext(ctx)
		res = r
		return err
	})
	if err != nil {
		return Identity{}, err
	}
	if res == nil || res.UserID == "" {
		return Identity{}, &apperr.SlackError{What: "auth.test", Kind: apperr.SlackOther, Detail: "the answer names no user"}
	}
	c.mu.Lock()
	c.self = res.UserID
	c.mu.Unlock()
	return Identity{UserID: res.UserID, User: res.User, TeamID: res.TeamID, Team: res.Team}, nil
}

// Post is chat.postMessage: text in the thread of threadTS ("" posts at the channel's top), with
// no link preview. It returns the new message's ts.
func (c *Client) Post(ctx context.Context, channel, threadTS, text string) (string, error) {
	return c.post(ctx, channel, threadTS, slackgo.MsgOptionText(text, false))
}

// PostButtons is chat.postMessage of text with buttons under it (the plan's Run and Cancel, the
// questions' Run anyway). It returns the new message's ts.
func (c *Client) PostButtons(ctx context.Context, channel, threadTS, text string, buttons ...Button) (string, error) {
	section := slackgo.NewSectionBlock(slackgo.NewTextBlockObject(slackgo.MarkdownType, text, false, false), nil, nil)
	elems := make([]slackgo.BlockElement, 0, len(buttons))
	for _, b := range buttons {
		btn := slackgo.NewButtonBlockElement(b.ActionID, b.Value, slackgo.NewTextBlockObject(slackgo.PlainTextType, b.Text, false, false))
		btn.Style = slackgo.Style(b.Style)
		elems = append(elems, btn)
	}
	return c.post(ctx, channel, threadTS, slackgo.MsgOptionText(text, false),
		slackgo.MsgOptionBlocks(section, slackgo.NewActionBlock("orch", elems...)))
}

func (c *Client) post(ctx context.Context, channel, threadTS string, opts ...slackgo.MsgOption) (string, error) {
	opts = append(opts, slackgo.MsgOptionDisableLinkUnfurl())
	if threadTS != "" {
		opts = append(opts, slackgo.MsgOptionTS(threadTS))
	}
	var ts string
	err := c.call(ctx, "chat.postMessage", func(ctx context.Context) error {
		_, t, err := c.api.PostMessageContext(ctx, channel, opts...)
		ts = t
		return err
	})
	return ts, err
}

// Update is chat.update: the message's text replaced and its buttons removed.
func (c *Client) Update(ctx context.Context, channel, ts, text string) error {
	return c.call(ctx, "chat.update", func(ctx context.Context) error {
		_, _, _, err := c.api.UpdateMessageContext(ctx, channel, ts, slackgo.MsgOptionText(text, false), slackgo.MsgOptionBlocks())
		return err
	})
}

// React is reactions.add of emoji (a name without colons) on the message; a reaction already
// there is no failure.
func (c *Client) React(ctx context.Context, channel, ts, emoji string) error {
	err := c.call(ctx, "reactions.add", func(ctx context.Context) error {
		return c.api.AddReactionContext(ctx, emoji, slackgo.NewRefToMessage(channel, ts))
	})
	var se *apperr.SlackError
	if errors.As(err, &se) && se.Code == "already_reacted" {
		return nil
	}
	return err
}

// call runs one Web API call. A 429 is answered before the call is processed, so it alone is
// retried, after its Retry-After; any other failure may have reached Slack and is returned as it
// is (SPEC.md §2.2: a post is never repeated).
func (c *Client) call(ctx context.Context, what string, do func(context.Context) error) error {
	for attempt := 1; ; attempt++ {
		err := do(ctx)
		if err == nil {
			return nil
		}
		var rl *slackgo.RateLimitedError
		if errors.As(err, &rl) && attempt <= c.opts.MaxRetries && ctx.Err() == nil {
			wait := min(max(rl.RetryAfter, 0), c.opts.MaxRetryAfter)
			if sleep(ctx, wait) != nil {
				return c.fail(what, c.opts.BotTokenEnv, attempt, ctx.Err())
			}
			continue
		}
		return c.fail(what, c.opts.BotTokenEnv, attempt, err)
	}
}

// fail turns a slack-go error into an *apperr.SlackError with its kind, the tokens redacted from
// whatever it says.
func (c *Client) fail(what, tokenEnv string, attempts int, err error) *apperr.SlackError {
	e := &apperr.SlackError{What: what, Kind: apperr.SlackOther, Attempts: attempts}
	var rl *slackgo.RateLimitedError
	var se slackgo.SlackErrorResponse
	code := ""
	switch {
	case errors.Is(err, context.Canceled):
		e.Err, e.Detail = context.Canceled, "cancelled"
		return e
	case errors.Is(err, context.DeadlineExceeded):
		e.Err, e.Detail = context.DeadlineExceeded, "no answer in time"
		return e
	case errors.As(err, &rl):
		e.Kind = apperr.SlackRate
		e.Detail = fmt.Sprintf("Retry-After %s", rl.RetryAfter)
		return e
	case errors.As(err, &se):
		code = se.Err
	default:
		code = err.Error()
	}
	if slackCode.MatchString(code) {
		e.Code = code
		if authCodes[code] {
			e.Kind, e.TokenEnv = apperr.SlackAuth, tokenEnv
		}
		return e
	}
	e.Detail = c.redact(firstLine(code))
	return e
}

// redact removes both tokens, and anything shaped like a Slack token, from s.
func (c *Client) redact(s string) string {
	for _, t := range []string{c.opts.BotToken, c.opts.AppToken} {
		if strings.TrimSpace(t) != "" {
			s = strings.ReplaceAll(s, t, redacted)
		}
	}
	return tokenShape.ReplaceAllString(s, redacted)
}

func (c *Client) logf(format string, args ...any) {
	if c.opts.Logf != nil {
		c.opts.Logf("%s", c.redact(fmt.Sprintf(format, args...)))
	}
}

func (c *Client) selfID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.self
}

// logSink is slack-go's logger, sent to Options.Logf with the tokens redacted.
type logSink struct{ c *Client }

func (l logSink) Output(_ int, s string) error {
	l.c.logf("slack: %s", strings.TrimSpace(s))
	return nil
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	const maxLen = 300
	if len(s) > maxLen {
		s = s[:maxLen] + "…"
	}
	return s
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
