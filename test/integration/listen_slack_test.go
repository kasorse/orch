package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/kasorse/orch/internal/app"
)

// The listener's Slack source, mode auto (specs/slack-listener/SPEC.md §4, §5, §8, §9, §11): a fake
// Slack beside the fake Jira, with the Web API and Socket Mode's WebSocket on one httptest server. A
// message in a channel mapped to billing becomes a run in billing's slot; its thread gets the
// progress message and the outcome, and Jira gets nothing.

const (
	listenSlackUser     = "U0123456789"
	listenSlackOutsider = "U0999999999"
	listenSlackChannel  = "C0123456789"
	listenSlackBot      = "UBOT0000001"
	// listenSlackTS is the message that starts the task; its key and slot key follow.
	listenSlackTS   = "1765270000.000100"
	listenSlackKey  = listenSlackChannel + "/" + listenSlackTS
	listenSlackSlot = "slack:" + listenSlackKey
)

// The tokens are assembled at run time: a token-shaped literal in the repository would be flagged by
// secret scanners (CLAUDE.md).
var (
	slackBotToken = "xox" + "b-1111-integration-bot"
	slackAppToken = "xa" + "pp-1-A1-integration-app"
)

// slackStateItem is the part of a Slack entry of state.json the scenarios read.
type slackStateItem struct {
	Channel  string `json:"channel"`
	TS       string `json:"ts"`
	User     string `json:"user"`
	Text     string `json:"text"`
	Service  string `json:"service"`
	Phase    string `json:"phase"`
	Outcome  string `json:"outcome"`
	RunID    string `json:"run_id"`
	Attempts int    `json:"attempts"`
	// ApprovedBy, Prompt and ExpiresAt are a plan's, with mode approve.
	ApprovedBy string `json:"approved_by"`
	Prompt     *struct {
		TS string `json:"ts"`
	} `json:"prompt"`
	ExpiresAt string `json:"expires_at"`
	Reason    string `json:"reason"`
	Progress  struct {
		TS     string `json:"ts"`
		Intent bool   `json:"intent"`
	} `json:"progress"`
	Writes struct {
		Outcome struct {
			TS     string `json:"ts"`
			Intent bool   `json:"intent"`
		} `json:"outcome"`
	} `json:"writes"`

	// Rounds, ReplyTS and Override are a task that needed input: the answers taken, the last reply
	// and who pressed Run anyway.
	Rounds   int    `json:"rounds"`
	ReplyTS  string `json:"reply_ts"`
	Override string `json:"override"`
}

// slackTask is the Slack entry of key, if state.json has one.
func (e *listenEnv) slackTask(key string) (slackStateItem, bool) {
	data, err := os.ReadFile(filepath.Join(e.wd, ".orchestrator", "listener", "state.json"))
	if err != nil {
		return slackStateItem{}, false
	}
	var st listenerState
	if json.Unmarshal(data, &st) != nil {
		return slackStateItem{}, false
	}
	item, ok := st.Slack[key]
	return item, ok
}

// slackCall is one Web API call the fake received.
type slackCall struct {
	method string
	token  string
	form   url.Values
}

// listenSlack is Slack for the listener: the Web API under /api/ and Socket Mode's WebSocket at /ws.
type listenSlack struct {
	srv   *httptest.Server
	conns chan *websocket.Conn

	mu       sync.Mutex
	calls    []slackCall
	nextTS   int
	all      []*websocket.Conn
	envelope int
	// wmu makes the writes to a WebSocket one at a time.
	wmu sync.Mutex
}

// startListenSlack starts the fake and points every Slack client the listener builds at it.
func startListenSlack(t *testing.T) *listenSlack {
	t.Helper()
	f := &listenSlack{conns: make(chan *websocket.Conn, 8)}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", f.api)
	// slack-go dials with an Origin the default check refuses.
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.all = append(f.all, conn)
		f.mu.Unlock()
		if err := f.write(conn, `{"type":"hello","num_connections":1,"debug_info":{"host":"test"},"connection_info":{"app_id":"A1"}}`); err != nil {
			_ = conn.Close()
			return
		}
		// The acknowledgements are read and dropped; a ping now and then keeps the session alive.
		go func() {
			for {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
		}()
		go func() {
			for {
				time.Sleep(time.Second)
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)) != nil {
					return
				}
			}
		}()
		f.conns <- conn
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.all {
			_ = c.Close()
		}
	})
	t.Cleanup(app.SetListenSlackAPI(f.srv.URL + "/api/"))
	return f
}

func (f *listenSlack) write(conn *websocket.Conn, msg string) error {
	f.wmu.Lock()
	defer f.wmu.Unlock()
	return conn.WriteMessage(websocket.TextMessage, []byte(msg))
}

func (f *listenSlack) api(w http.ResponseWriter, r *http.Request) {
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
	f.calls = append(f.calls, slackCall{method: method, token: token, form: form})
	var body string
	switch method {
	case "auth.test":
		body = fmt.Sprintf(`{"ok":true,"url":"https://team.slack.com/","team":"Team","user":"orch","team_id":"T0123456789","user_id":%q,"bot_id":"B0123456789"}`, listenSlackBot)
	case "apps.connections.open":
		body = fmt.Sprintf(`{"ok":true,"url":"ws://%s/ws"}`, strings.TrimPrefix(f.srv.URL, "http://"))
	case "chat.postMessage":
		f.nextTS++
		body = fmt.Sprintf(`{"ok":true,"channel":%q,"ts":"1765280000.%06d"}`, form.Get("channel"), f.nextTS)
	case "chat.update":
		b, _ := json.Marshal(map[string]any{"ok": true, "channel": form.Get("channel"), "ts": form.Get("ts"), "text": form.Get("text")})
		body = string(b)
	default:
		body = `{"ok":true}`
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

// requests are the Web API calls received, of method when it is not "".
func (f *listenSlack) requests(method string) []slackCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []slackCall
	for _, c := range f.calls {
		if method == "" || c.method == method {
			out = append(out, c)
		}
	}
	return out
}

// reactions are the names of the reactions added, in order.
func (f *listenSlack) reactions() []string {
	var out []string
	for _, c := range f.requests("reactions.add") {
		out = append(out, c.form.Get("name"))
	}
	return out
}

// posts are the texts posted, in order.
func (f *listenSlack) posts() []string {
	var out []string
	for _, c := range f.requests("chat.postMessage") {
		out = append(out, c.form.Get("text"))
	}
	return out
}

// connection waits for the listener's Socket Mode connection.
func (f *listenSlack) connection(t *testing.T) *websocket.Conn {
	t.Helper()
	select {
	case conn := <-f.conns:
		return conn
	case <-time.After(30 * time.Second):
		t.Fatalf("the listener never opened Socket Mode; calls: %+v", f.requests(""))
	}
	return nil
}

func (f *listenSlack) nextEnvelope() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.envelope++
	return fmt.Sprintf("env-%d", f.envelope)
}

// mention sends an app_mention of the bot by user, the message ts in the mapped channel.
func (f *listenSlack) mention(t *testing.T, conn *websocket.Conn, user, ts, text string) {
	t.Helper()
	event, _ := json.Marshal(map[string]string{
		"type": "app_mention", "user": user, "text": text, "ts": ts, "channel": listenSlackChannel, "event_ts": ts,
	})
	id := f.nextEnvelope()
	msg := fmt.Sprintf(`{"envelope_id":%q,"type":"events_api","accepts_response_payload":false,"retry_attempt":0,"retry_reason":"",`+
		`"payload":{"token":"x","team_id":"T0123456789","api_app_id":"A1","type":"event_callback","event_id":"Ev%s","event_time":1,"event":%s}}`,
		id, id, event)
	if err := f.write(conn, msg); err != nil {
		t.Fatal(err)
	}
}

// click sends a press of the button actionID by user, on the message ts, with value.
func (f *listenSlack) click(t *testing.T, conn *websocket.Conn, actionID, user, ts, value string) {
	t.Helper()
	id := f.nextEnvelope()
	msg := fmt.Sprintf(`{"envelope_id":%q,"type":"interactive","accepts_response_payload":false,"retry_attempt":0,"retry_reason":"",`+
		`"payload":{"type":"block_actions","user":{"id":%q},"channel":{"id":%q},"message":{"type":"message","ts":%q,"text":"plan"},`+
		`"actions":[{"action_id":%q,"block_id":"orch","value":%q,"type":"button","action_ts":"8.0"}],"team":{"id":"T0123456789"},"api_app_id":"A1"}}`,
		id, user, listenSlackChannel, ts, actionID, value)
	if err := f.write(conn, msg); err != nil {
		t.Fatal(err)
	}
}

// slackRunOf is run.json of the run id in the service directory dir.
func slackRunOf(t *testing.T, dir, id string) slackRunJSON {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".orchestrator", "runs", id, "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var run slackRunJSON
	if err := json.Unmarshal(data, &run); err != nil {
		t.Fatal(err)
	}
	return run
}

// noSlackVariable checks that the environment dump vars holds neither Slack variable nor a token.
func noSlackVariable(t *testing.T, who string, vars map[string]string) {
	t.Helper()
	if len(vars) == 0 {
		t.Errorf("the environment of %s is empty: it proves nothing", who)
	}
	for _, name := range []string{"SLACK_BOT_TOKEN", "SLACK_APP_TOKEN"} {
		if _, ok := vars[name]; ok {
			t.Errorf("%s got %s", who, name)
		}
	}
	for name, value := range vars {
		if strings.Contains(value, slackBotToken) || strings.Contains(value, slackAppToken) {
			t.Errorf("%s got a Slack token in %s", who, name)
		}
	}
}

// A message runs (mode auto) in the service its channel names: the thread gets one progress message,
// edited as the run goes and at its end, then the outcome with the merge request; the message gets
// :eyes: and then :white_check_mark:. Jira gets no write, and no process of the run gets a Slack
// variable.
func TestListenSlack_AMessageRunsAndItsThreadGetsProgressAndTheOutcome(t *testing.T) {
	testEnvPath := filepath.Join(t.TempDir(), "test.env")
	envDir := t.TempDir()
	t.Setenv("FAKE_ENV_DIR", envDir)
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.85, slack: true, childOpts: []func(*configOptions){
		func(o *configOptions) { o.testCommand = "env > '" + testEnvPath + "' && go test ./..." },
	}})
	recordPushEnv(t, env.bare)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var stderr syncBuffer
	wait := env.startListener(ctx, &stderr)
	conn := fake.connection(t)
	fake.mention(t, conn, listenSlackUser, listenSlackTS, "<@"+listenSlackBot+"> "+listenTask)
	waitFor(t, "the outcome's reaction", func() bool { return slices.Contains(fake.reactions(), "white_check_mark") })
	stop()
	if err := wait(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	log := stderr.String()

	runs := env.runs()
	if len(runs) != 1 || runs[0].Status != "completed" || runs[0].MR == nil || runs[0].MR.State != "created" {
		t.Fatalf("runs = %+v, want one completed run with its merge request\nstderr:\n%s", runs, log)
	}
	id := runs[0].ID
	if runs[0].Task.Description != listenTask {
		t.Errorf("the run's task = %q, want the message without the mention", runs[0].Task.Description)
	}
	src := slackRunOf(t, env.svc, id).Task.Source
	if src == nil || src.Kind != "slack" || src.Key != "" || src.Slack == nil ||
		src.Slack.Channel != listenSlackChannel || src.Slack.TS != listenSlackTS || src.Slack.User != listenSlackUser {
		t.Errorf("task.source = %+v, want kind slack with the message", src)
	}
	task := filepath.Join(env.wd, ".orchestrator", "listener", "tasks", "slack-"+listenSlackChannel+"-"+listenSlackTS+".1.json")
	if _, err := os.Stat(task); err != nil {
		t.Errorf("the task file: %v", err)
	}

	e, ok := env.slackTask(listenSlackKey)
	if !ok || e.Phase != "finished" || e.Outcome != "done" || e.Attempts != 1 || e.Service != "billing" || e.RunID != id ||
		e.Progress.TS == "" || e.Writes.Outcome.TS == "" || e.Writes.Outcome.Intent {
		t.Fatalf("the Slack entry = %+v, want done after one run with its progress and outcome messages", e)
	}

	posts := fake.requests("chat.postMessage")
	if len(posts) != 2 {
		t.Fatalf("posts = %q, want the progress message and the outcome", fake.posts())
	}
	for _, p := range posts {
		if p.form.Get("channel") != listenSlackChannel || p.form.Get("thread_ts") != listenSlackTS || p.token != slackBotToken {
			t.Errorf("a post to %s in the thread %s: want the task's thread, with the bot token", p.form.Get("channel"), p.form.Get("thread_ts"))
		}
	}
	progress := "In progress: run `" + id + "` in *billing*, attempt 1 of 4.\nStep "
	if got := posts[0].form.Get("text"); !strings.HasPrefix(got, progress) {
		t.Errorf("the first post = %q, want the progress message", got)
	}
	outcome := posts[1].form.Get("text")
	if !strings.HasPrefix(outcome, "*Done*: merge request <") || !strings.HasSuffix(outcome, "run `"+id+"`.") {
		t.Errorf("the outcome = %q, want done with the merge request and the run", outcome)
	}
	updates := fake.requests("chat.update")
	if len(updates) == 0 {
		t.Fatal("the progress message was never edited")
	}
	for _, u := range updates {
		if u.form.Get("channel") != listenSlackChannel || u.form.Get("ts") != e.Progress.TS {
			t.Errorf("an edit of %s %s, want only the progress message %s", u.form.Get("channel"), u.form.Get("ts"), e.Progress.TS)
		}
	}
	if last := updates[len(updates)-1].form.Get("text"); last != "Run `"+id+"` ended: done." {
		t.Errorf("the last edit = %q, want the end's line", last)
	}
	if got := fake.reactions(); !slices.Equal(got, []string{"eyes", "white_check_mark"}) {
		t.Errorf("reactions = %v, want eyes then white_check_mark", got)
	}
	if w := env.jira.writes(); len(w) != 0 {
		t.Errorf("Jira writes = %+v, want none for a Slack task", w)
	}
	if !strings.Contains(log, "listen: "+listenSlackSlot+" running in billing") {
		t.Errorf("stderr lacks the start line of the Slack task:\n%s", log)
	}
	for _, c := range fake.requests("") {
		want := slackBotToken
		if c.method == "apps.connections.open" {
			want = slackAppToken
		}
		if c.token != want {
			t.Errorf("%s went with the wrong token", c.method)
		}
	}

	noSlackVariable(t, "the git push", readEnvDump(t, filepath.Join(env.bare, "push-env.log")))
	noSlackVariable(t, "the test command", readEnvDump(t, testEnvPath))
	noSlackVariable(t, "the provider", readEnvDump(t, filepath.Join(envDir, "implement.env")))
}

// A Slack task and a ticket of one service share its slot: with a slot free, the message that comes
// while the ticket runs in billing waits, queued with a reply, and runs once the ticket is done. No
// sample of the state ever shows both in progress.
func TestListenSlack_ASlackTaskAndATicketOfOneServiceRunOneAfterTheOther(t *testing.T) {
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.85, maxParallel: 2, slack: true})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing")
	barrier := newRunBarrier(1)
	defer app.SetListenRunHook(barrier.hook)()
	defer barrier.open()

	both := make(chan struct{})
	var overlap sync.Once
	sampling, stopSampling := context.WithCancel(context.Background())
	var sampler sync.WaitGroup
	sampler.Add(1)
	go func() {
		defer sampler.Done()
		for sampling.Err() == nil {
			ticket, _ := env.ticket("PAY-12")
			task, _ := env.slackTask(listenSlackKey)
			if ticket.Phase == "running" && task.Phase == "running" {
				overlap.Do(func() { close(both) })
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	defer sampler.Wait()
	defer stopSampling()

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var stderr syncBuffer
	wait := env.startListener(ctx, &stderr)
	if keys := barrier.waitReached(t); !slices.Equal(keys, []string{"PAY-12"}) {
		t.Fatalf("held runs = %v, want PAY-12", keys)
	}
	conn := fake.connection(t)
	fake.mention(t, conn, listenSlackUser, listenSlackTS, "<@"+listenSlackBot+"> "+listenTask)
	waitFor(t, "the reply that the task waits", func() bool {
		return slices.Contains(fake.posts(), "Queued for *billing*, 1 ahead.")
	})
	time.Sleep(300 * time.Millisecond)
	if e, ok := env.slackTask(listenSlackKey); !ok || e.Phase != "queued" {
		t.Errorf("the Slack entry = %+v while PAY-12 runs in billing, want queued", e)
	}
	barrier.open()
	waitFor(t, "the ticket and the Slack task to finish", func() bool {
		e, _ := env.slackTask(listenSlackKey)
		return env.finished("PAY-12") && e.Phase == "finished" && slices.Contains(fake.reactions(), "white_check_mark")
	})
	stop()
	if err := wait(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	select {
	case <-both:
		t.Error("PAY-12 and the Slack task, of one service, were in progress at once")
	default:
	}

	runs := env.runs()
	if len(runs) != 2 {
		t.Fatalf("billing runs = %+v, want two, one after the other\nstderr:\n%s", runs, stderr.String())
	}
	if runs[0].Status != "completed" || !strings.Contains(runs[0].Task.Description, "PAY-12") {
		t.Errorf("the first run = %+v, want PAY-12's, completed", runs[0])
	}
	if src := slackRunOf(t, env.svc, runs[1].ID).Task.Source; runs[1].Status != "completed" || src == nil || src.Kind != "slack" {
		t.Errorf("the second run = %+v (source %+v), want the Slack task's, completed", runs[1], src)
	}
	if got := env.jira.statusOf("PAY-12"); got != "Ready to Review" {
		t.Errorf("PAY-12 is in %q, want Ready to Review", got)
	}
	if e, _ := env.slackTask(listenSlackKey); e.Outcome != "done" || e.RunID != runs[1].ID {
		t.Errorf("the Slack entry = %+v, want done with the second run", e)
	}
}

// A restart resumes the Slack task a stop cut off: the same run goes on, the same progress message is
// edited, and the outcome is posted once.
func TestListenSlack_ARestartResumesARunningSlackTask(t *testing.T) {
	t.Setenv("FAKE_SLEEP_ACTION", "implement")
	t.Setenv("FAKE_SLEEP_SECONDS", "30")
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.85, slack: true})

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var stderr syncBuffer
	wait := env.startListener(ctx, &stderr)
	conn := fake.connection(t)
	fake.mention(t, conn, listenSlackUser, listenSlackTS, "<@"+listenSlackBot+"> "+listenTask)
	waitFor(t, "the run to reach implement with its progress message", func() bool {
		e, _ := env.slackTask(listenSlackKey)
		atImplement := func(c slackCall) bool { return strings.Contains(c.form.Get("text"), ": implement") }
		return slices.Contains(invocationsOrNone(env.invocationsLog), "implement") && e.Progress.TS != "" &&
			(slices.ContainsFunc(fake.requests("chat.update"), atImplement) || slices.ContainsFunc(fake.requests("chat.postMessage"), atImplement))
	})
	stop()
	if err := wait(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}
	first, _ := env.slackTask(listenSlackKey)
	if first.Phase != "running" || first.Outcome != "" || first.Writes.Outcome.TS != "" {
		t.Fatalf("the Slack entry = %+v, want running, nothing posted of its outcome", first)
	}

	t.Setenv("FAKE_SLEEP_ACTION", "")
	log := mustListen(t, env)

	runs := env.runs()
	if len(runs) != 1 || runs[0].Status != "completed" {
		t.Fatalf("runs = %+v, want the one run, completed\nstderr:\n%s", runs, log)
	}
	if !strings.Contains(log, "listen: "+listenSlackSlot+": resuming run "+runs[0].ID) {
		t.Errorf("stderr lacks the resume line:\n%s", log)
	}
	e, _ := env.slackTask(listenSlackKey)
	if e.Phase != "finished" || e.Outcome != "done" || e.Attempts != 1 || e.Progress.TS != first.Progress.TS {
		t.Errorf("the Slack entry = %+v, want done after one attempt with the same progress message %s", e, first.Progress.TS)
	}
	var progress, outcomes int
	for _, p := range fake.posts() {
		switch {
		case strings.HasPrefix(p, "In progress: "):
			progress++
		case strings.HasPrefix(p, "*Done*"):
			outcomes++
		}
	}
	if progress != 1 || outcomes != 1 {
		t.Errorf("posts = %q, want one progress message and one outcome", fake.posts())
	}
	updates := fake.requests("chat.update")
	if last := updates[len(updates)-1].form; last.Get("ts") != first.Progress.TS || last.Get("text") != "Run `"+runs[0].ID+"` ended: done." {
		t.Errorf("the last edit = %v, want the end's line on the progress message", last)
	}
}

// A message and a click from someone not in listener.slack.users do nothing: the message gets one
// reply, and nothing is queued, reacted to or run.
func TestListenSlack_AnOutsiderStartsNothing(t *testing.T) {
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.85, slack: true})

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var stderr syncBuffer
	wait := env.startListener(ctx, &stderr)
	conn := fake.connection(t)
	// Handled in order: once the message's reply is there, the click was handled too.
	fake.click(t, conn, "orch_run", listenSlackOutsider, "1765270000.000900", listenSlackKey)
	fake.mention(t, conn, listenSlackOutsider, listenSlackTS, "<@"+listenSlackBot+"> billing: "+listenTask)
	waitFor(t, "the reply to the outsider", func() bool { return len(fake.posts()) > 0 })
	time.Sleep(300 * time.Millisecond)
	stop()
	if err := wait(); err != nil {
		t.Fatalf("the stopped listener returned %v\nstderr:\n%s", err, stderr.String())
	}

	posts := fake.requests("chat.postMessage")
	if len(posts) != 1 || posts[0].form.Get("thread_ts") != listenSlackTS ||
		posts[0].form.Get("text") != "Only the users in listener.slack.users start a run here: ask the operator to add your user ID." {
		t.Errorf("posts = %q, want the one refusal in the message's thread", fake.posts())
	}
	for _, c := range fake.requests("") {
		if c.method != "auth.test" && c.method != "apps.connections.open" && c.method != "chat.postMessage" {
			t.Errorf("a call of %s for an outsider", c.method)
		}
	}
	if _, ok := env.slackTask(listenSlackKey); ok {
		t.Error("the outsider's message is in the state")
	}
	if runs := env.runs(); len(runs) != 0 {
		t.Errorf("runs = %+v, want none", runs)
	}
	log := stderr.String()
	for _, want := range []string{
		"slack: a click by " + listenSlackOutsider + ", who is not in listener.slack.users, is ignored",
		"slack: " + listenSlackKey + ": " + listenSlackOutsider + " is not in listener.slack.users",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("stderr lacks %q:\n%s", want, log)
		}
	}
}

// Without listener.slack nothing reaches Slack: the listener runs its ticket as before.
func TestListenSlack_WithoutTheSectionNoRequestReachesSlack(t *testing.T) {
	fake := startListenSlack(t)
	env := newListenEnv(t, listenOptions{pPre: 0.85})
	env.jira.add("PAY-12", "Add() subtracts", listenTask, "service:billing")

	mustListen(t, env)

	env.delivered(t, "PAY-12", env.svc)
	if calls := fake.requests(""); len(calls) != 0 {
		t.Errorf("Slack got %d calls without listener.slack: %+v", len(calls), calls)
	}
	select {
	case <-fake.conns:
		t.Error("Socket Mode was opened without listener.slack")
	default:
	}
	if _, err := os.Stat(filepath.Join(env.wd, ".orchestrator", "listener", "state.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if st := env.state(); len(st.Slack) != 0 {
		t.Errorf("state.json has Slack tasks: %+v", st.Slack)
	}
}
