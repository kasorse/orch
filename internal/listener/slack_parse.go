package listener

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/kasorse/orch/internal/domain"
)

// The parsing of a Slack message into a task (specs/slack-listener/SPEC.md §3.1), moved from
// feat/slackbridge's cmd/slackbridge/parse.go (866d272). It reads only the text: who wrote it, and
// whether that person may, is the caller's.

// MaxSlackText bounds the parsed text of a message, and of an entry with its answers (SPEC §3.2).
const MaxSlackText = 16 << 10

// What a message gets wrong. Each is refused with one reply (SlackRefusal).
var (
	// ErrSlackEmpty is a message with no text and no ticket.
	ErrSlackEmpty = errors.New("the message has no task")
	// ErrSlackNoService is a message that names no service, in a channel mapped to none, and no
	// ticket to take one from.
	ErrSlackNoService = errors.New("the message names no service")
	// ErrSlackForeignTicket is a /browse/ link the caller's check refused: another Jira instance.
	ErrSlackForeignTicket = errors.New("the ticket link is not to this listener's Jira")
	// ErrSlackTooLong is a text over MaxSlackText.
	ErrSlackTooLong = errors.New("the message is too long")
)

// SlackParse is what ParseSlack needs of the listener's configuration.
type SlackParse struct {
	// Bot is the bot's own user ID (auth.test): its mention is removed.
	Bot string
	// Services are the known services: the directories under listener.services_dir and the keys of
	// listener.slack.services.
	Services []string
	// Channels is listener.slack.channels: a channel's service.
	Channels map[string]string
	// Ticket checks a /browse/ URL against jira.base_url and returns its key: jira.ParseRef, which
	// this package cannot import. Nil refuses every link.
	Ticket func(ref string) (string, error)
}

// SlackMessage is a parsed message: the service it names ("" when the ticket's labels must name
// it), the ticket it names, and the text.
type SlackMessage struct {
	Service string
	Ticket  string
	Text    string
}

var (
	// slackMention is a user mention, with an optional label.
	slackMention = regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|[^>]*)?>`)
	// slackLink is a link Slack formatted: <url> or <url|label>.
	slackLink = regexp.MustCompile(`<((?:https?|mailto):[^|>\s]+)(?:\|[^>]*)?>`)
	// slackPrefix is a leading "<service>:".
	slackPrefix = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*):(\s|$)`)
	// slackBrowse is a link to an issue.
	slackBrowse = regexp.MustCompile(`https?://[^\s<>|]+/browse/[^\s<>|]+`)
	// slackKey is an issue key in prose.
	slackKey = regexp.MustCompile(`\b[A-Z][A-Z0-9_]+-[1-9][0-9]*\b`)
)

// slackUnescape undoes Slack's escaping of a message's text, in one pass.
var slackUnescape = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")

// ParseSlack reads a message written in channel: it removes the bot's mention, turns Slack's links
// into their URLs, undoes Slack's escaping, then takes the service (a leading "<service>:" naming a
// known one, else the channel's), the ticket (the first issue key or /browse/ link, the link checked
// by cfg.Ticket) and the text, the rest. A text that is only the ticket's reference is empty.
func ParseSlack(text, channel string, cfg SlackParse) (SlackMessage, error) {
	text = SlackPlainText(text, cfg.Bot)

	var msg SlackMessage
	if m := slackPrefix.FindStringSubmatch(text); m != nil {
		if i := slices.IndexFunc(cfg.Services, func(s string) bool { return strings.EqualFold(s, m[1]) }); i >= 0 {
			msg.Service = cfg.Services[i]
			text = strings.TrimSpace(text[len(m[1])+1:])
		}
	}
	if msg.Service == "" {
		msg.Service = cfg.Channels[channel]
	}

	ticket, ref, err := slackTicket(text, cfg.Ticket)
	if err != nil {
		return SlackMessage{}, err
	}
	msg.Ticket = ticket
	if ref != "" && strings.TrimFunc(strings.Replace(text, ref, "", 1), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r)
	}) == "" {
		text = ""
	}
	msg.Text = text

	switch {
	case len(msg.Text) > MaxSlackText:
		return SlackMessage{}, fmt.Errorf("%w: %d bytes, at most %d", ErrSlackTooLong, len(msg.Text), MaxSlackText)
	case msg.Text == "" && msg.Ticket == "":
		return SlackMessage{}, ErrSlackEmpty
	case msg.Service == "" && msg.Ticket == "":
		return SlackMessage{}, ErrSlackNoService
	}
	return msg, nil
}

// SlackPlainText is a message's text as a person wrote it: the mention of the bot (bot, its user ID)
// removed, Slack's links turned into their URLs and its escaping undone, trimmed. Without the bot's
// ID, the mention that addressed it is the leading one. A reply in a task's thread is read this way
// before it is added to the task (SPEC §7.1).
func SlackPlainText(text, bot string) string {
	text = strings.TrimSpace(text)
	if bot != "" {
		text = slackMention.ReplaceAllStringFunc(text, func(m string) string {
			if slackMention.FindStringSubmatch(m)[1] == bot {
				return ""
			}
			return m
		})
	} else if loc := slackMention.FindStringIndex(text); loc != nil && loc[0] == 0 {
		text = text[loc[1]:]
	}
	text = slackLink.ReplaceAllString(text, "$1")
	return strings.TrimSpace(slackUnescape.Replace(text))
}

// slackTicket is the first reference to an issue in text, a key or a /browse/ link, whichever comes
// first: the key and the reference as written. A link check refuses is an error, never the same key
// read on this instance.
func slackTicket(text string, check func(string) (string, error)) (key, ref string, err error) {
	link := slackBrowse.FindStringIndex(text)
	bare := slackKey.FindStringIndex(text)
	switch {
	case link != nil && (bare == nil || link[0] <= bare[0]):
		ref = strings.TrimRight(text[link[0]:link[1]], ".,;:!?)")
		if check == nil {
			return "", "", ErrSlackForeignTicket
		}
		key, err := check(ref)
		if err != nil || !domain.ValidTicketKey(key) {
			return "", "", ErrSlackForeignTicket
		}
		return key, ref, nil
	case bare != nil:
		ref = text[bare[0]:bare[1]]
		if domain.ValidTicketKey(ref) {
			return ref, ref, nil
		}
	}
	return "", "", nil
}
