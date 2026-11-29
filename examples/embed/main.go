// Command embed is the Jira listener as a service of your own (specs/embed/SPEC.md §5, MVP.md §53,
// README.md next to this file). It uses the standard library only; on the platform the same two
// calls are one runner of the platform's application:
//
//	app := bootstrap.New(...)
//	app.AddRunnerFunc(func() error { return orchestrator.Listen(app.Context(), opts) })
//
// The corporate service replaces main below with that, keeping the Embedded call first.
//
// The listener opens no port. It reports what it is doing to Options.OnStatus, and this host
// answers the platform's probe and its metrics scrape from the last status it was given
// (/healthz and /metrics below); a platform with its own HTTP server registers the two handlers
// there instead.
package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"sync/atomic"
	"syscall"
	"time"

	orchestrator "github.com/kasorse/orch"
)

func main() {
	// First, before anything else: git starts `<this binary> --config <path> git-credential get`
	// and the MCP client `<this binary> mcp-verify --dir <path>`; Embedded answers both and
	// returns false for every other first argument.
	if code, ok := orchestrator.Embedded(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); ok {
		os.Exit(code)
	}
	os.Exit(run())
}

func run() int {
	// SIGTERM (the platform's stop) and SIGINT end Listen with nil; a step in flight is cut off
	// and the ticket is resumed on the next start.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The last status the listener published; nil until its first one (it is still starting).
	var last atomic.Pointer[orchestrator.Status]

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if reason := unhealthy(last.Load(), time.Now()); reason != "" {
			http.Error(w, reason, http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
		writeMetrics(w, last.Load())
	})
	srv := &http.Server{Addr: getenv("LISTENER_HTTP_ADDR", ":8080"), Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintln(os.Stderr, "http:", err)
		}
	}()
	defer srv.Close()

	opts := orchestrator.Options{
		Dir:    getenv("LISTENER_DIR", "/data"), // the persistent volume
		Config: getenv("LISTENER_CONFIG", "/etc/orchestrator/listener.yaml"),
		// Called from the listener's goroutines, one call at a time: only keep the value.
		OnStatus: func(s orchestrator.Status) { last.Store(&s) },
	}
	if err := orchestrator.Listen(ctx, opts); err != nil {
		fmt.Fprintln(os.Stderr, "listener:", err)
		return 1
	}
	return 0
}

// unhealthy says why the probe must fail, "" when the listener is well. The rule:
//
//   - no status yet: the listener is starting (configuration, GET /myself); well.
//   - "stopped": Listen is returning; not well.
//   - "backoff": Jira does not answer. A restart would not help, so the probe stays green; alert
//     on listener_backoff instead.
//   - "idle" and "busy": the status is published again at least every poll interval, so one
//     three intervals old means the loop hangs.
func unhealthy(s *orchestrator.Status, now time.Time) string {
	switch {
	case s == nil || s.State == "backoff":
		return ""
	case s.State == "stopped":
		return "the listener stopped"
	case now.Sub(s.At) > 3*s.PollInterval:
		return fmt.Sprintf("no status for %s (state %s)", now.Sub(s.At).Round(time.Second), s.State)
	}
	return ""
}

// writeMetrics writes the status in the Prometheus text format, without a client library.
func writeMetrics(w io.Writer, s *orchestrator.Status) {
	if s == nil {
		return
	}
	backoff := 0
	if s.State == "backoff" {
		backoff = 1
	}
	fmt.Fprintf(w, "listener_slots %d\n", s.Slots)
	fmt.Fprintf(w, "listener_running %d\n", len(s.Running))
	fmt.Fprintf(w, "listener_watching %d\n", len(s.Watching))
	fmt.Fprintf(w, "listener_reviewing %d\n", len(s.Reviewing))
	fmt.Fprintf(w, "listener_backoff %d\n", backoff)
	if !s.LastPollOK.IsZero() {
		fmt.Fprintf(w, "listener_last_poll_ok_timestamp_seconds %d\n", s.LastPollOK.Unix())
	}
	outcomes := make([]string, 0, len(s.Outcomes))
	for o := range s.Outcomes {
		outcomes = append(outcomes, o)
	}
	sort.Strings(outcomes)
	for _, o := range outcomes {
		fmt.Fprintf(w, "listener_outcomes_total{outcome=%q} %d\n", o, s.Outcomes[o])
	}
}

func getenv(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
