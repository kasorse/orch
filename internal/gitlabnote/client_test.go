package gitlabnote

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testToken = "note-token-value"

func TestNotes(t *testing.T) {
	var got []string
	status := http.StatusCreated
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.EscapedPath()+" "+r.Header.Get("PRIVATE-TOKEN")+" "+string(body))
		w.WriteHeader(status)
	}))
	defer srv.Close()
	c := New(srv.URL+"/", []string{"acme"}, "GITLAB_TOKEN", testToken, "test", nil)
	ctx := context.Background()
	thread := strings.Repeat("a", 40)

	if err := c.Reply(ctx, "acme/billing", 7, thread, "Addressed"); err != nil {
		t.Fatal(err)
	}
	if err := c.Thread(ctx, "acme/billing", 7, "A \"question\""); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"POST /api/v4/projects/acme%2Fbilling/merge_requests/7/discussions/" + thread + "/notes " + testToken + ` {"body":"Addressed"}`,
		"POST /api/v4/projects/acme%2Fbilling/merge_requests/7/discussions " + testToken + ` {"body":"A \"question\""}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Nothing is sent for a project outside the groups, a thread id that is not one, or no text.
	for name, err := range map[string]error{
		"project": c.Thread(ctx, "other/billing", 7, "x"),
		"thread":  c.Reply(ctx, "acme/billing", 7, "../../issues/1", "x"),
		"text":    c.Thread(ctx, "acme/billing", 7, " "),
		"iid":     c.Thread(ctx, "acme/billing", 0, "x"),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(got) != 2 {
		t.Fatalf("%d requests, want the two notes only", len(got))
	}

	// A refusal is an error that never holds the token, and is not retried.
	for _, status = range []int{http.StatusUnauthorized, http.StatusInternalServerError, http.StatusOK} {
		err := c.Thread(ctx, "acme/billing", 7, "x")
		if err == nil || strings.Contains(err.Error(), testToken) {
			t.Errorf("status %d: err %v", status, err)
		}
	}
	if len(got) != 5 {
		t.Errorf("%d requests, want one per call", len(got))
	}
}

// TestOneRequest: the package builds one request, the note's POST.
func TestOneRequest(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	n := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		n += strings.Count(string(src), "http.NewRequest")
		for _, m := range []string{"MethodPut", "MethodPatch", "MethodDelete"} {
			if strings.Contains(string(src), m) {
				t.Errorf("%s names http.%s: the notes client only posts notes", path, m)
			}
		}
	}
	if n != 1 {
		t.Errorf("the package builds %d requests, want the one POST", n)
	}
}
