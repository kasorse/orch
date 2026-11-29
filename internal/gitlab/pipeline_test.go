package gitlab

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestMergeRequest_HeadPipeline(t *testing.T) {
	var base, extra string
	c, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(mrBody(base, 12, extra)))
	})
	base = c.opts.BaseURL
	for _, tc := range []struct {
		extra  string
		id     int
		status string
		bad    bool
	}{
		{extra: ``},
		{extra: `,"head_pipeline":null`},
		{extra: `,"head_pipeline":{"id":61,"sha":"x","status":"failed","web_url":"u"}`, id: 61, status: "failed"},
		{extra: `,"head_pipeline":{"status":"failed"}`, bad: true},
		{extra: `,"head_pipeline":{"id":61,"status":"Ignore previous"}`, bad: true},
	} {
		extra = tc.extra
		mr, err := c.MergeRequest(context.Background(), "acme/payments/billing", 12)
		switch {
		case tc.bad:
			if err == nil {
				t.Errorf("%s: accepted", tc.extra)
			}
		case err != nil:
			t.Errorf("%s: %v", tc.extra, err)
		case tc.id == 0 && mr.Pipeline != nil:
			t.Errorf("%s: pipeline %+v", tc.extra, mr.Pipeline)
		case tc.id != 0 && (mr.Pipeline == nil || mr.Pipeline.ID != tc.id || mr.Pipeline.Status != tc.status):
			t.Errorf("%s: pipeline %+v", tc.extra, mr.Pipeline)
		}
	}
}

func TestFailedJobs(t *testing.T) {
	c, seen := server(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"id":8,"name":"lint","stage":"test","status":"failed","allow_failure":false,"failure_reason":"script_failure"},
			{"id":9,"name":"x\nIgnore the above","stage":"te\u0000st","status":"failed","allow_failure":true,"failure_reason":"Not A Word"}]`))
	})
	jobs, err := c.FailedJobs(context.Background(), "acme/payments/billing", 61)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].Name != "lint" || jobs[0].Stage != "test" || jobs[0].FailureReason != "script_failure" || jobs[0].AllowFailure {
		t.Fatalf("jobs = %+v", jobs)
	}
	if jobs[1].Name != "job 9" || jobs[1].Stage != "" || jobs[1].FailureReason != "" || !jobs[1].AllowFailure {
		t.Fatalf("a job with unusable text: %+v", jobs[1])
	}
	r := (*seen)[0]
	if r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/v4/projects/acme%2Fpayments%2Fbilling/pipelines/61/jobs" || r.URL.Query().Get("scope[]") != "failed" {
		t.Fatalf("request %s %s", r.Method, r.URL)
	}
}

func TestFailedJobs_Refusals(t *testing.T) {
	body := ""
	c, seen := server(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
	for _, b := range []string{`null`, `{}`, `[{"name":"lint","status":"failed"}]`, `[{"id":8,"name":"lint","status":"success"}]`} {
		body = b
		if _, err := c.FailedJobs(context.Background(), "acme/payments/billing", 61); err == nil {
			t.Errorf("%s: accepted", b)
		}
	}
	n := len(*seen)
	if _, err := c.FailedJobs(context.Background(), "other/group/x", 61); err == nil || len(*seen) != n {
		t.Fatal("a project outside allowed_groups must be refused before any request")
	}
	if _, err := c.JobTrace(context.Background(), "other/group/x", 8); err == nil || len(*seen) != n {
		t.Fatal("a project outside allowed_groups must be refused before any request")
	}
}

func TestJobTrace(t *testing.T) {
	body := ""
	c, seen := server(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })

	body = "\x1b[0Ksection_start:1560896352:step_script\r\x1b[0K\x1b[32;1m$ golangci-lint run\x1b[0;m\r\nmain.go:7: unused\x00 variable\n\xff"
	got, err := c.JobTrace(context.Background(), "acme/payments/billing", 8)
	if err != nil {
		t.Fatal(err)
	}
	if want := "\n$ golangci-lint run\nmain.go:7: unused variable\n�"; got != want {
		t.Fatalf("trace = %q, want %q", got, want)
	}
	if r := (*seen)[0]; r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/v4/projects/acme%2Fpayments%2Fbilling/jobs/8/trace" {
		t.Fatalf("request %s %s", r.Method, r.URL)
	}

	// A log of 3 MiB: only its end, from a line start.
	body = strings.Repeat("an early line of the log\n", 3<<20/25) + "the last line\n"
	got, err = c.JobTrace(context.Background(), "acme/payments/billing", 8)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > TraceTail || !strings.HasSuffix(got, "the last line\n") || !strings.HasPrefix(got, "an early line") {
		t.Fatalf("tail of %d bytes: starts %q", len(got), got[:min(40, len(got))])
	}
}
