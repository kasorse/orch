package antigravity

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kasorse/orch/internal/projectctx"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExpandDenyRead(t *testing.T) {
	wd := t.TempDir()
	// An ignored secret counts like any other file: the walk does not ask git.
	write(t, filepath.Join(wd, ".gitignore"), "certs/\n*.pem\n")
	write(t, filepath.Join(wd, "certs", "server.pem"), "key")
	write(t, filepath.Join(wd, "src", "app.go"), "package app")
	write(t, filepath.Join(wd, "src", "Deploy.KEY"), "key")
	// A matching directory gets one rule and is not entered.
	write(t, filepath.Join(wd, "credentials", "aws", "config"), "x")
	write(t, filepath.Join(wd, "credentials", "inner.pem"), "x")
	// .git is skipped, even where a pattern would match inside it.
	write(t, filepath.Join(wd, ".git", "secret.pem"), "x")
	// A path pattern is anchored at the root.
	write(t, filepath.Join(wd, "config", "prod.yaml"), "x")
	write(t, filepath.Join(wd, "nested", "config", "prod.yaml"), "x")
	// A symlink is not followed: a directory outside, holding a match, stays unlisted.
	outside := t.TempDir()
	write(t, filepath.Join(outside, "outside.pem"), "x")
	if err := os.Symlink(outside, filepath.Join(wd, "link")); err != nil {
		t.Fatal(err)
	}

	got, err := expandDenyRead(wd, projectctx.DenyPatterns([]string{"config/prod.yaml"}))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(wd, "certs", "server.pem"),
		filepath.Join(wd, "config", "prod.yaml"),
		filepath.Join(wd, "credentials"),
		filepath.Join(wd, "src", "Deploy.KEY"),
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("got\n %q\nwant\n %q", got, want)
	}
	for _, p := range got {
		if strings.Contains(p, "outside") || strings.Contains(p, ".git") || strings.Contains(p, "inner.pem") {
			t.Errorf("unexpected rule %s", p)
		}
	}
}

func TestExpandDenyRead_RunsDirectory(t *testing.T) {
	wd := t.TempDir()
	write(t, filepath.Join(wd, ".orchestrator", "runs", "r1", "prompt.txt"), "x")
	got, err := expandDenyRead(wd, append(projectctx.DenyPatterns(nil), ".orchestrator/runs"))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got, filepath.Join(wd, ".orchestrator", "runs")) {
		t.Errorf("the runs directory is not denied: %q", got)
	}
	for _, p := range got {
		if strings.Contains(p, "r1") {
			t.Errorf("the denied runs directory was entered: %s", p)
		}
	}
}

func TestExpandDenyRead_TooMany(t *testing.T) {
	wd := t.TempDir()
	for i := 0; i <= maxDenyRules; i++ {
		write(t, filepath.Join(wd, "k"+strconv.Itoa(i)+".pem"), "")
	}
	if _, err := expandDenyRead(wd, projectctx.DenyPatterns(nil)); err == nil || !strings.Contains(err.Error(), "more than 2000") {
		t.Errorf("2001 rules must be refused, got %v", err)
	}
	if err := os.Remove(filepath.Join(wd, "k0.pem")); err != nil {
		t.Fatal(err)
	}
	got, err := expandDenyRead(wd, projectctx.DenyPatterns(nil))
	if err != nil || len(got) != maxDenyRules {
		t.Errorf("2000 rules: %d, %v", len(got), err)
	}
}

func TestExpandDenyRead_NoPatterns(t *testing.T) {
	wd := t.TempDir()
	write(t, filepath.Join(wd, ".env"), "x")
	if got, err := expandDenyRead(wd, nil); err != nil || len(got) != 0 {
		t.Errorf("no patterns: %q, %v", got, err)
	}
}
