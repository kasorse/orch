package gitlab

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestDiscussions(t *testing.T) {
	c, seen := server(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[
			{"id":"` + strings.Repeat("a", 40) + `","individual_note":false,"notes":[
				{"id":12,"body":"and the test\r\n\u0000too","author":{"id":1,"username":"alice"},"system":false,"resolvable":true,"resolved":false,"created_at":"2026-11-20T10:05:00.000Z"},
				{"id":11,"type":"DiffNote","body":"Rename it","author":{"id":1,"username":"alice"},"system":false,"resolvable":true,"resolved":false,
				 "created_at":"2026-11-20T10:00:00.000Z","position":{"new_path":"internal/a.go","new_line":7,"old_path":"internal/a.go","old_line":null}}]},
			{"id":"` + strings.Repeat("b", 40) + `","individual_note":true,"notes":[
				{"id":13,"body":"LGTM","author":{"id":2,"username":"bob"},"system":false,"resolvable":false,"resolved":false,"created_at":"2026-11-20T10:00:00.000Z"}]},
			{"id":"` + strings.Repeat("c", 40) + `","individual_note":false,"notes":[
				{"id":14,"body":"changed the description","author":{"id":2,"username":"bob"},"system":true,"resolvable":false,"resolved":false,"created_at":"2026-11-20T10:00:00.000Z"}]},
			{"id":"` + strings.Repeat("d", 40) + `","individual_note":false,"notes":[
				{"id":15,"body":"done","author":{"id":2,"username":"bob"},"system":false,"resolvable":true,"resolved":true,"created_at":"2026-11-20T10:00:00.000Z"}]}]`))
	})
	got, err := c.Discussions(context.Background(), "acme/payments/billing", 12)
	if err != nil {
		t.Fatal(err)
	}
	if r := (*seen)[0]; r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/v4/projects/acme%2Fpayments%2Fbilling/merge_requests/12/discussions" || r.URL.Query().Get("per_page") != "100" {
		t.Errorf("request = %s %s", r.Method, r.URL)
	}
	if len(got) != 2 || got[0].Resolved || !got[1].Resolved {
		t.Fatalf("threads = %+v, want the open one and the resolved one", got)
	}
	n := got[0].Notes
	if len(n) != 2 || n[0].ID != 11 || n[0].Path != "internal/a.go" || n[0].Line != 7 || n[0].Author != "alice" || n[0].AuthorID != 1 || n[0].CreatedAt.IsZero() {
		t.Fatalf("notes = %+v, want the oldest first with its position", n)
	}
	if n[1].Body != "and the test\ntoo" {
		t.Errorf("body = %q, want it without control characters", n[1].Body)
	}

	for _, bad := range []string{
		`{"id":"x"}`,
		`[{"id":"not hex","individual_note":false,"notes":[{"id":1,"body":"x","author":{"id":1,"username":"a"},"resolvable":true,"created_at":"2026-11-20T10:00:00Z"}]}]`,
		`[{"id":"` + strings.Repeat("a", 40) + `","notes":[{"id":1,"body":"x","author":{"id":1,"username":"a b"},"resolvable":true,"created_at":"2026-11-20T10:00:00Z"}]}]`,
		`[{"id":"` + strings.Repeat("a", 40) + `","notes":[{"body":"x","author":{"id":1,"username":"a"},"resolvable":true,"created_at":"2026-11-20T10:00:00Z"}]}]`,
	} {
		c, _ := server(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(bad)) })
		if _, err := c.Discussions(context.Background(), "acme/payments/billing", 12); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := c.Discussions(context.Background(), "other/billing", 12); err == nil || len(*seen) != 1 {
		t.Errorf("a project outside the allowed groups: err %v, %d requests", err, len(*seen))
	}
}

func TestAccessLevel(t *testing.T) {
	status, body := http.StatusOK, `{"id":5,"username":"alice","access_level":30}`
	c, seen := server(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	level, err := c.AccessLevel(context.Background(), "acme/payments/billing", 5)
	if err != nil || level != DeveloperAccess {
		t.Fatalf("level %d, err %v", level, err)
	}
	if r := (*seen)[0]; r.Method != http.MethodGet || r.URL.EscapedPath() != "/api/v4/projects/acme%2Fpayments%2Fbilling/members/all/5" {
		t.Errorf("request = %s %s", r.Method, r.URL)
	}
	status, body = http.StatusNotFound, `{"message":"404 Not found"}`
	if level, err := c.AccessLevel(context.Background(), "acme/payments/billing", 5); err != nil || level != 0 {
		t.Errorf("not a member: level %d, err %v", level, err)
	}
	status, body = http.StatusOK, `{"id":6,"access_level":50}`
	if _, err := c.AccessLevel(context.Background(), "acme/payments/billing", 5); err == nil {
		t.Error("another user's record is accepted")
	}
}

func TestTokenSelf(t *testing.T) {
	c, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":1,"user_id":99,"active":true,"revoked":false,"scopes":["api"]}`))
	})
	rec, err := c.TokenSelf(context.Background())
	if err != nil || rec.UserID != 99 || !rec.Usable || len(rec.Scopes) != 1 {
		t.Fatalf("record %+v, err %v", rec, err)
	}
	// The same token is refused where a read-only one is asked for.
	if err := c.CheckReadOnly(context.Background()); err == nil || !strings.Contains(err.Error(), "api") {
		t.Errorf("CheckReadOnly accepted the api scope: %v", err)
	}
}
