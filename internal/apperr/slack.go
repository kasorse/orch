package apperr

import (
	"fmt"
	"strings"
)

// SlackFailureKind classifies a failed Slack call (specs/slack-listener/SPEC.md §2.2). It drives
// the exit code (exitcode.FromError): a refused token stops the listener with exit 2, the rest is a
// log line.
type SlackFailureKind string

const (
	// SlackAuth is a token Slack refuses: invalid_auth, token_revoked, account_inactive, not_authed.
	SlackAuth SlackFailureKind = "auth"
	// SlackRate is HTTP 429, still there after the retries its Retry-After allowed.
	SlackRate SlackFailureKind = "rate"
	// SlackOther is any other failure: an error code, an HTTP status, the connection.
	SlackOther SlackFailureKind = "other"
)

// SlackError is a failed call of Slack's Web API or Socket Mode. Code and Detail are already
// redacted by the client (internal/slack): this type never sees a token.
type SlackError struct {
	// What names the call: "auth.test", "chat.postMessage", "Socket Mode".
	What string
	Kind SlackFailureKind
	// Code is Slack's error code (invalid_auth, channel_not_found), "" when it gave none.
	Code string
	// TokenEnv names the variable of the token the call used, for an auth failure.
	TokenEnv string
	// Detail completes the message: the HTTP status, the connection's error.
	Detail   string
	Attempts int
	// Err is a cancellation or deadline of the caller's context, for errors.Is; nil otherwise.
	Err error
}

func (e *SlackError) Error() string {
	what := e.What
	if what == "" {
		what = "the call"
	}
	var b strings.Builder
	switch e.Kind {
	case SlackAuth:
		b.WriteString("Slack refused the token")
		if e.TokenEnv != "" {
			fmt.Fprintf(&b, " in %s", e.TokenEnv)
		}
		fmt.Fprintf(&b, " calling %s", what)
	case SlackRate:
		fmt.Fprintf(&b, "Slack is rate limiting %s", what)
	default:
		fmt.Fprintf(&b, "Slack call %s failed", what)
	}
	var meta []string
	if e.Code != "" {
		meta = append(meta, e.Code)
	}
	if e.Attempts > 1 {
		meta = append(meta, fmt.Sprintf("after %d attempts", e.Attempts))
	}
	if len(meta) > 0 {
		fmt.Fprintf(&b, " (%s)", strings.Join(meta, ", "))
	}
	if e.Detail != "" {
		fmt.Fprintf(&b, ": %s", e.Detail)
	}
	return b.String()
}

func (e *SlackError) Unwrap() error { return e.Err }
