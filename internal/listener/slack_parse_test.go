package listener

import (
	"errors"
	"strings"
	"testing"
)

// testRef stands in for jira.ParseRef against https://jira.example.com.
func testRef(ref string) (string, error) {
	rest, ok := strings.CutPrefix(ref, "https://jira.example.com/browse/")
	if !ok {
		return "", errors.New("host does not match jira.base_url")
	}
	return strings.ToUpper(rest), nil
}

func testSlackParse() SlackParse {
	return SlackParse{
		Bot:      "UBOT1",
		Services: []string{"web", "Payments"},
		Channels: map[string]string{"CWEB1": "web"},
		Ticket:   testRef,
	}
}

// The cases of feat/slackbridge's TestParse: the mention, the prefix, the channel, Slack's escaping
// and its links.
func TestParseSlack(t *testing.T) {
	for _, tt := range []struct {
		name, text, channel string
		want                SlackMessage
	}{
		{"prefix", "<@UBOT1> web: fix the login page", "CX1", SlackMessage{Service: "web", Text: "fix the login page"}},
		{"prefix folded", "<@UBOT1> payments: add a refund", "CX1", SlackMessage{Service: "Payments", Text: "add a refund"}},
		{"channel", "<@UBOT1> fix the login page", "CWEB1", SlackMessage{Service: "web", Text: "fix the login page"}},
		{"prefix over channel", "<@UBOT1> payments: add a refund", "CWEB1", SlackMessage{Service: "Payments", Text: "add a refund"}},
		{"unknown prefix is text", "<@UBOT1> note: keep it short", "CWEB1", SlackMessage{Service: "web", Text: "note: keep it short"}},
		{"direct message, no mention", "web: fix it", "DX1", SlackMessage{Service: "web", Text: "fix it"}},
		{"escaping undone", "<@UBOT1> web: make a &lt;b&gt; &amp;amp; tag", "CX1", SlackMessage{Service: "web", Text: "make a <b> &amp; tag"}},
		{"link to its URL", "<@UBOT1> web: see <https://example.com/a?b=1&amp;c=2|the doc>", "CX1", SlackMessage{Service: "web", Text: "see https://example.com/a?b=1&c=2"}},
		{"other mention kept", "<@UBOT1> web: ask <@U0OTHER>", "CX1", SlackMessage{Service: "web", Text: "ask <@U0OTHER>"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseSlack(tt.text, tt.channel, testSlackParse())
			if err != nil || got != tt.want {
				t.Errorf("ParseSlack(%q) = %+v, %v; want %+v", tt.text, got, err, tt.want)
			}
		})
	}
}

// Without the bot's ID, the leading mention is the bot's.
func TestParseSlackWithoutTheBotID(t *testing.T) {
	cfg := testSlackParse()
	cfg.Bot = ""
	got, err := ParseSlack("<@UANY> web: go", "CX1", cfg)
	if err != nil || got != (SlackMessage{Service: "web", Text: "go"}) {
		t.Errorf("got %+v, %v", got, err)
	}
}

// A reply in a task's thread is read as a person wrote it: no bot mention, links as URLs, Slack's
// escaping undone; a service prefix or an issue key in it is text (SPEC §7.1).
func TestSlackPlainText(t *testing.T) {
	for _, tt := range []struct{ text, bot, want string }{
		{"<@UBOT1> Chrome only &amp; Firefox", "UBOT1", "Chrome only & Firefox"},
		{"  web: see <https://example.com/a|the doc>, PAY-12 \n", "UBOT1", "web: see https://example.com/a, PAY-12"},
		{"<@UANY> ISO 8601", "", "ISO 8601"},
		{"ask <@U0OTHER> &lt;b&gt;", "UBOT1", "ask <@U0OTHER> <b>"},
		{"<@UBOT1>", "UBOT1", ""},
	} {
		if got := SlackPlainText(tt.text, tt.bot); got != tt.want {
			t.Errorf("SlackPlainText(%q, %q) = %q, want %q", tt.text, tt.bot, got, tt.want)
		}
	}
}

// The cases of feat/slackbridge's TestParseJira: a key, a link to this Jira, a link to another one.
func TestParseSlackTicket(t *testing.T) {
	for _, tt := range []struct {
		name, text, channel string
		want                SlackMessage
	}{
		{"key alone", "<@UBOT1> PAY-12", "CX1", SlackMessage{Ticket: "PAY-12"}},
		{"key in prose", "<@UBOT1> web: PAY-12 but keep the API", "CX1", SlackMessage{Service: "web", Ticket: "PAY-12", Text: "PAY-12 but keep the API"}},
		{"link alone", "<@UBOT1> <https://jira.example.com/browse/PAY-7>", "CX1", SlackMessage{Ticket: "PAY-7"}},
		{"link with a label", "<@UBOT1> <https://jira.example.com/browse/PAY-7|PAY-7>, hurry", "CWEB1", SlackMessage{Service: "web", Ticket: "PAY-7", Text: "https://jira.example.com/browse/PAY-7, hurry"}},
		{"first wins", "<@UBOT1> AB-1 then <https://jira.example.com/browse/PAY-7>", "CX1", SlackMessage{Ticket: "AB-1", Text: "AB-1 then https://jira.example.com/browse/PAY-7"}},
		{"leading zero is no key", "<@UBOT1> web: PAY-01", "CX1", SlackMessage{Service: "web", Text: "PAY-01"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseSlack(tt.text, tt.channel, testSlackParse())
			if err != nil || got != tt.want {
				t.Errorf("ParseSlack(%q) = %+v, %v; want %+v", tt.text, got, err, tt.want)
			}
		})
	}
}

func TestParseSlackRefusals(t *testing.T) {
	noCheck := testSlackParse()
	noCheck.Ticket = nil
	for _, tt := range []struct {
		name, text string
		cfg        SlackParse
		want       error
	}{
		{"empty", "<@UBOT1>   ", testSlackParse(), ErrSlackEmpty},
		{"prefix only", "<@UBOT1> web:", testSlackParse(), ErrSlackEmpty},
		{"no service", "<@UBOT1> fix the login page", testSlackParse(), ErrSlackNoService},
		{"unknown service", "<@UBOT1> mobile: fix the login page", testSlackParse(), ErrSlackNoService},
		{"foreign host", "<@UBOT1> web: <https://jira.other.com/browse/PAY-7>", testSlackParse(), ErrSlackForeignTicket},
		{"no check", "<@UBOT1> web: https://jira.example.com/browse/PAY-7", noCheck, ErrSlackForeignTicket},
		{"too long", "<@UBOT1> web: " + strings.Repeat("a", MaxSlackText+1), testSlackParse(), ErrSlackTooLong},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseSlack(tt.text, "CX1", tt.cfg)
			if !errors.Is(err, tt.want) {
				t.Errorf("ParseSlack = %+v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestSlackEscape(t *testing.T) {
	for in, want := range map[string]string{
		"<!channel>":   "&lt;!channel&gt;",
		"<http://x|y>": "&lt;http://x|y&gt;",
		"a & b":        "a &amp; b",
		"&lt;":         "&amp;lt;",
		"plain":        "plain",
	} {
		if got := SlackEscape(in); got != want {
			t.Errorf("SlackEscape(%q) = %q, want %q", in, got, want)
		}
	}
}
