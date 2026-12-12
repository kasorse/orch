package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kasorse/orch/internal/apperr"
)

// The tokens are assembled at run time: a token-shaped literal in the repository would be flagged
// by secret scanners (CLAUDE.md).
var (
	botToken = "xox" + "b-1111-test-bot"
	appToken = "xa" + "pp-1-A1-test-app"
)

const (
	botEnv = "SLACK_BOT_TOKEN"
	appEnv = "SLACK_APP_TOKEN"
)

// request is one Web API call the fake received.
type request struct {
	method string
	token  string
	form   url.Values
}

type answer func(w http.ResponseWriter)

// fakeSlack is Slack's Web API and Socket Mode's WebSocket on one httptest server.
type fakeSlack struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []request
	// answers queues a method's answers; the last one repeats. A method without any answers ok.
	answers map[string][]answer
	conns   chan *websocket.Conn
	// diag is what a failing test prints: the client's log lines, the WebSocket's failures.
	diag []string
}

func (f *fakeSlack) note(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diag = append(f.diag, fmt.Sprintf(format, args...))
}

func (f *fakeSlack) diagnostics() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var methods []string
	for _, r := range f.requests {
		methods = append(methods, r.method)
	}
	return fmt.Sprintf("calls %v; notes:\n%s", methods, strings.Join(f.diag, "\n"))
}

func newFakeSlack(t *testing.T) *fakeSlack {
	t.Helper()
	f := &fakeSlack{answers: map[string][]answer{}, conns: make(chan *websocket.Conn, 4)}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", f.api)
	// slack-go dials with Origin: https://api.slack.com, which the default check refuses.
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			f.note("upgrade %s: %v", r.URL, err)
			return
		}
		f.conns <- conn
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.note("unexpected %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSlack) client(mutate ...func(*Options)) *Client {
	opts := Options{
		BotToken: botToken, AppToken: appToken, BotTokenEnv: botEnv, AppTokenEnv: appEnv,
		APIURL: f.srv.URL + "/api/", Timeout: 5 * time.Second,
		Reconnect: func(int) time.Duration { return 10 * time.Millisecond },
		Logf:      func(format string, args ...any) { f.note(format, args...) },
	}
	for _, m := range mutate {
		m(&opts)
	}
	return New(opts)
}

func (f *fakeSlack) queue(method string, answers ...answer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[method] = append(f.answers[method], answers...)
}

func (f *fakeSlack) api(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/api/")
	form := url.Values{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		body, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		for k, v := range m {
			if s, ok := v.(string); ok {
				form.Set(k, s)
			} else {
				b, _ := json.Marshal(v)
				form.Set(k, string(b))
			}
		}
	} else {
		_ = r.ParseForm()
		form = r.Form
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" {
		token = form.Get("token")
	}
	f.mu.Lock()
	f.requests = append(f.requests, request{method: method, token: token, form: form})
	var a answer
	if q := f.answers[method]; len(q) > 0 {
		a = q[0]
		if len(q) > 1 {
			f.answers[method] = q[1:]
		}
	}
	f.mu.Unlock()
	if a == nil {
		a = f.ok(method)
	}
	a(w)
}

func (f *fakeSlack) ok(method string) answer {
	switch method {
	case "auth.test":
		return okJSON(`{"ok":true,"url":"https://team.slack.com/","team":"Team","user":"orch","team_id":"T1","user_id":"UBOT","bot_id":"B1"}`)
	case "apps.connections.open":
		return okJSON(fmt.Sprintf(`{"ok":true,"url":"ws://%s/ws"}`, strings.TrimPrefix(f.srv.URL, "http://")))
	case "chat.postMessage":
		return okJSON(`{"ok":true,"channel":"C1","ts":"9.000100"}`)
	case "chat.update":
		return okJSON(`{"ok":true,"channel":"C1","ts":"2.000100","text":"t"}`)
	}
	return okJSON(`{"ok":true}`)
}

func okJSON(body string) answer {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

func slackError(code string) answer {
	b, _ := json.Marshal(map[string]any{"ok": false, "error": code})
	return okJSON(string(b))
}

func status(code int, header ...string) answer {
	return func(w http.ResponseWriter) {
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(code)
	}
}

func (f *fakeSlack) calls(method string) []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []request
	for _, r := range f.requests {
		if r.method == method {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeSlack) one(t *testing.T, method string) request {
	t.Helper()
	got := f.calls(method)
	if len(got) != 1 {
		t.Fatalf("%s called %d times, want once", method, len(got))
	}
	return got[0]
}

func noToken(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if msg := err.Error(); strings.Contains(msg, botToken) || strings.Contains(msg, appToken) {
		t.Errorf("the error shows a token: %s", msg)
	}
}

func TestSlack_Me(t *testing.T) {
	f := newFakeSlack(t)
	id, err := f.client().Me(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if id != (Identity{UserID: "UBOT", User: "orch", TeamID: "T1", Team: "Team"}) {
		t.Errorf("identity = %+v", id)
	}
	if r := f.one(t, "auth.test"); r.token != botToken {
		t.Errorf("auth.test went with token %q, want the bot token", r.token)
	}
}

func TestSlack_Post(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	ts, err := c.Post(context.Background(), "C1", "1.000100", "done: <https://gitlab.corp/x|the merge request>")
	if err != nil || ts != "9.000100" {
		t.Fatalf("Post = %q, %v", ts, err)
	}
	r := f.one(t, "chat.postMessage")
	if r.token != botToken || r.form.Get("channel") != "C1" || r.form.Get("thread_ts") != "1.000100" ||
		r.form.Get("text") != "done: <https://gitlab.corp/x|the merge request>" || r.form.Get("unfurl_links") != "false" {
		t.Errorf("chat.postMessage = %v (token ok: %v)", r.form, r.token == botToken)
	}
	if _, err := c.Post(context.Background(), "D1", "", "top"); err != nil {
		t.Fatal(err)
	}
	if got := f.calls("chat.postMessage"); len(got) != 2 || got[1].form.Has("thread_ts") {
		t.Errorf("a top-level post: %v", got)
	}
}

func TestSlack_PostButtons(t *testing.T) {
	f := newFakeSlack(t)
	ts, err := f.client().PostButtons(context.Background(), "C1", "1.000100", "*plan*: implement, test", RunButton("C1/1.000100"), CancelButton("C1/1.000100"))
	if err != nil || ts != "9.000100" {
		t.Fatalf("PostButtons = %q, %v", ts, err)
	}
	r := f.one(t, "chat.postMessage")
	blocks := r.form.Get("blocks")
	for _, want := range []string{`"action_id":"orch_run"`, `"action_id":"orch_cancel"`, `"value":"C1/1.000100"`,
		`"style":"primary"`, `"style":"danger"`, `*plan*: implement, test`} {
		if !strings.Contains(blocks, want) {
			t.Errorf("blocks lack %s: %s", want, blocks)
		}
	}
	if r.form.Get("text") != "*plan*: implement, test" || r.form.Get("thread_ts") != "1.000100" {
		t.Errorf("chat.postMessage = %v", r.form)
	}
	if b := ForceButton("k"); b.ActionID != ActionForce || b.Value != "k" || b.Text != "Run anyway" {
		t.Errorf("ForceButton = %+v", b)
	}
}

func TestSlack_Update(t *testing.T) {
	f := newFakeSlack(t)
	if err := f.client().Update(context.Background(), "C1", "2.000100", "approved by <@U1>"); err != nil {
		t.Fatal(err)
	}
	r := f.one(t, "chat.update")
	if r.token != botToken || r.form.Get("channel") != "C1" || r.form.Get("ts") != "2.000100" || r.form.Get("text") != "approved by <@U1>" {
		t.Errorf("chat.update = %v", r.form)
	}
}

func TestSlack_React(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	if err := c.React(context.Background(), "C1", "1.000100", "eyes"); err != nil {
		t.Fatal(err)
	}
	r := f.one(t, "reactions.add")
	if r.form.Get("name") != "eyes" || r.form.Get("channel") != "C1" || r.form.Get("timestamp") != "1.000100" {
		t.Errorf("reactions.add = %v", r.form)
	}
	f.queue("reactions.add", slackError("already_reacted"))
	if err := c.React(context.Background(), "C1", "1.000100", "eyes"); err != nil {
		t.Errorf("already_reacted: %v", err)
	}
}

func TestSlack_ErrorKinds(t *testing.T) {
	cases := []struct {
		name     string
		answer   answer
		kind     apperr.SlackFailureKind
		want     string
		requests int // 0: at least two (retried)
	}{
		{"invalid_auth", slackError("invalid_auth"), apperr.SlackAuth, "Slack refused the token in SLACK_BOT_TOKEN calling chat.postMessage (invalid_auth)", 1},
		{"token_revoked", slackError("token_revoked"), apperr.SlackAuth, "token_revoked", 1},
		{"account_inactive", slackError("account_inactive"), apperr.SlackAuth, "account_inactive", 1},
		{"not_authed", slackError("not_authed"), apperr.SlackAuth, "not_authed", 1},
		{"channel_not_found", slackError("channel_not_found"), apperr.SlackOther, "Slack call chat.postMessage failed (channel_not_found)", 1},
		{"an error quoting the token", slackError("bad token " + botToken + " and " + appToken), apperr.SlackOther, "[REDACTED]", 1},
		{"HTTP 500", status(http.StatusInternalServerError), apperr.SlackOther, "chat.postMessage failed", 1},
		{"HTTP 429 every time", status(http.StatusTooManyRequests, "Retry-After", "0"), apperr.SlackRate, "Slack is rate limiting chat.postMessage", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSlack(t)
			f.queue("chat.postMessage", tc.answer)
			_, err := f.client(func(o *Options) { o.MaxRetries = 2 }).Post(context.Background(), "C1", "1.0", "x")
			var se *apperr.SlackError
			if !errors.As(err, &se) {
				t.Fatalf("err = %#v, want *apperr.SlackError", err)
			}
			if se.Kind != tc.kind || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %q (kind %s), want kind %s with %q", err, se.Kind, tc.kind, tc.want)
			}
			noToken(t, err)
			n := len(f.calls("chat.postMessage"))
			switch {
			case tc.requests > 0 && n != tc.requests:
				t.Errorf("%d requests, want %d: a post that may have reached Slack is never repeated", n, tc.requests)
			case tc.requests == 0 && n < 2:
				t.Errorf("%d requests: a 429 is retried", n)
			}
		})
	}
}

func TestSlack_RetriesA429ThenPosts(t *testing.T) {
	f := newFakeSlack(t)
	f.queue("chat.postMessage", status(http.StatusTooManyRequests, "Retry-After", "0"), okJSON(`{"ok":true,"channel":"C1","ts":"5.000100"}`))
	ts, err := f.client().Post(context.Background(), "C1", "1.0", "x")
	if err != nil || ts != "5.000100" {
		t.Fatalf("Post = %q, %v", ts, err)
	}
	if n := len(f.calls("chat.postMessage")); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

func TestSlack_UnreachableSlackShowsNoToken(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	f.srv.Close()
	_, err := c.Me(context.Background())
	var se *apperr.SlackError
	if !errors.As(err, &se) || se.Kind != apperr.SlackOther {
		t.Fatalf("err = %v, want a SlackError of kind other", err)
	}
	noToken(t, err)
}

// envelope is one Socket Mode message the fake server sends.
func envelope(id, typ, payload string) string {
	return fmt.Sprintf(`{"envelope_id":%q,"type":%q,"accepts_response_payload":false,"retry_attempt":0,"retry_reason":"","payload":%s}`, id, typ, payload)
}

func eventsAPI(id, event string) string {
	return envelope(id, "events_api", fmt.Sprintf(
		`{"token":"x","team_id":"T1","api_app_id":"A1","type":"event_callback","event_id":"Ev%s","event_time":1,"event":%s}`, id, event))
}

func blockAction(id, actionID, user, channel, ts, value string) string {
	return envelope(id, "interactive", fmt.Sprintf(
		`{"type":"block_actions","user":{"id":%q},"channel":{"id":%q},"message":{"type":"message","ts":%q,"text":"plan"},`+
			`"actions":[{"action_id":%q,"block_id":"orch","value":%q,"type":"button","action_ts":"8.0"}],"team":{"id":"T1"},"api_app_id":"A1"}`,
		user, channel, ts, actionID, value))
}

func TestSlack_Listen(t *testing.T) {
	f := newFakeSlack(t)
	c := f.client()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := make(chan Event, 32)
	done := make(chan error, 1)
	go func() { done <- c.Listen(ctx, func(e Event) { events <- e }) }()

	var conn *websocket.Conn
	select {
	case conn = <-f.conns:
	case err := <-done:
		t.Fatalf("Listen returned %v before connecting; %s", err, f.diagnostics())
	case <-time.After(10 * time.Second):
		t.Fatalf("Socket Mode never connected; %s", f.diagnostics())
	}
	defer conn.Close()
	if r := f.one(t, "apps.connections.open"); r.token != appToken {
		t.Errorf("apps.connections.open went with token %q, want the app-level token", r.token)
	}
	acks := make(chan string, 32)
	go func() {
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var a struct {
				EnvelopeID string `json:"envelope_id"`
			}
			if json.Unmarshal(msg, &a) == nil && a.EnvelopeID != "" {
				acks <- a.EnvelopeID
			}
		}
	}()

	msgs := []string{
		`{"type":"hello","num_connections":1,"debug_info":{"host":"test"},"connection_info":{"app_id":"A1"}}`,
		eventsAPI("m1", `{"type":"app_mention","user":"U1","text":"<@UBOT> web: fix it","ts":"1.000100","channel":"C1","event_ts":"1.000100"}`),
		eventsAPI("m2", `{"type":"app_mention","user":"U9","bot_id":"B9","text":"<@UBOT> hi","ts":"1.000200","channel":"C1","event_ts":"1.000200"}`),
		eventsAPI("m3", `{"type":"message","channel_type":"im","user":"U2","text":"more detail","ts":"2.000100","thread_ts":"1.500000","channel":"D1","event_ts":"2.000100"}`),
		eventsAPI("m4", `{"type":"message","subtype":"channel_join","channel_type":"im","user":"U2","text":"joined","ts":"2.000200","channel":"D1","event_ts":"2.000200"}`),
		eventsAPI("m5", `{"type":"message","channel_type":"im","user":"UBOT","text":"my own","ts":"2.000300","channel":"D1","event_ts":"2.000300"}`),
		eventsAPI("m6", `{"type":"message","channel_type":"channel","user":"U2","text":"not to me","ts":"2.000400","channel":"C1","event_ts":"2.000400"}`),
		blockAction("i1", ActionRun, "U1", "C1", "3.000100", "C1/1.000100"),
		blockAction("i2", "someone_elses", "U1", "C1", "3.000100", "x"),
		eventsAPI("m7", `{"type":"app_mention","user":"U3","text":"<@UBOT> again","ts":"4.000100","thread_ts":"1.000100","channel":"C2","event_ts":"4.000100"}`),
	}
	for _, m := range msgs {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}

	want := []Event{
		{Kind: EventMessage, Channel: "C1", TS: "1.000100", User: "U1", Text: "<@UBOT> web: fix it"},
		{Kind: EventMessage, Channel: "D1", TS: "2.000100", ThreadTS: "1.500000", User: "U2", Text: "more detail", Direct: true},
		{Kind: EventAction, Channel: "C1", TS: "3.000100", User: "U1", ActionID: ActionRun, Value: "C1/1.000100"},
		{Kind: EventMessage, Channel: "C2", TS: "4.000100", ThreadTS: "1.000100", User: "U3", Text: "<@UBOT> again"},
	}
	for i, w := range want {
		select {
		case got := <-events:
			if !reflect.DeepEqual(got, w) {
				t.Errorf("event %d = %+v, want %+v", i, got, w)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("event %d never came (want %+v)", i, w)
		}
	}
	acked := map[string]bool{}
	for len(acked) < len(msgs)-1 {
		select {
		case id := <-acks:
			acked[id] = true
		case <-time.After(10 * time.Second):
			t.Fatalf("acknowledged %v, want every envelope", acked)
		}
	}
	select {
	case e := <-events:
		t.Errorf("an event that should have been ignored: %+v", e)
	default:
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Listen after cancel = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Listen did not return after its context ended")
	}
}

func TestSlack_ListenInvalidAuthStops(t *testing.T) {
	f := newFakeSlack(t)
	f.queue("apps.connections.open", slackError("invalid_auth"))
	done := make(chan error, 1)
	go func() {
		done <- f.client().Listen(context.Background(), func(Event) { t.Error("an event without a connection") })
	}()
	select {
	case err := <-done:
		var se *apperr.SlackError
		if !errors.As(err, &se) || se.Kind != apperr.SlackAuth {
			t.Fatalf("Listen = %v, want a SlackError of kind auth", err)
		}
		if !strings.Contains(err.Error(), appEnv) {
			t.Errorf("err = %q, want it to name %s", err, appEnv)
		}
		noToken(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Listen did not stop on invalid_auth")
	}
}

func TestSlack_ListenRefusedBotTokenStops(t *testing.T) {
	f := newFakeSlack(t)
	f.queue("auth.test", slackError("token_revoked"))
	err := f.client().Listen(context.Background(), func(Event) {})
	var se *apperr.SlackError
	if !errors.As(err, &se) || se.Kind != apperr.SlackAuth || !strings.Contains(err.Error(), botEnv) {
		t.Fatalf("Listen = %v, want a SlackError of kind auth naming %s", err, botEnv)
	}
	noToken(t, err)
	if n := len(f.calls("apps.connections.open")); n != 0 {
		t.Errorf("Socket Mode opened %d times after auth.test failed", n)
	}
}

func TestSlack_DefaultReconnect(t *testing.T) {
	for n, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 6: 32 * time.Second, 7: time.Minute, 50: time.Minute} {
		if got := defaultReconnect(n); got != want {
			t.Errorf("defaultReconnect(%d) = %s, want %s", n, got, want)
		}
	}
}
