package slack

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const slackGo = "github.com/slack-go/slack"

// TestImportsOnlySlackGoDomainApperrAndStdlib enforces specs/slack-listener/SPEC.md §2.2: the client
// imports slack-go, domain, apperr and the standard library, nothing else of the core or outside
// it. Its tests may also import gorilla/websocket (slack-go's own dependency) for the fake Socket
// Mode server.
func TestImportsOnlySlackGoDomainApperrAndStdlib(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files: %v", err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			first, _, _ := strings.Cut(p, "/")
			switch {
			case p == "github.com/kasorse/orch/internal/domain", p == "github.com/kasorse/orch/internal/apperr":
			case p == slackGo || strings.HasPrefix(p, slackGo+"/"):
			case strings.HasSuffix(path, "_test.go") && p == "github.com/gorilla/websocket":
			case strings.Contains(first, "."):
				t.Errorf("%s imports %q: internal/slack may import only slack-go, domain, apperr and the standard library", path, p)
			}
		}
	}
}

// TestNoOtherPackageImportsSlackGo enforces SPEC.md D1: slack-go is imported by internal/slack only.
func TestNoOtherPackageImportsSlackGo(t *testing.T) {
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	root := here
	for {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatal("no go.mod above the package")
		}
		root = parent
	}
	fset := token.NewFileSet()
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules" || name == "graphify-out" || path == here) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		files++
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			return nil
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == slackGo || strings.HasPrefix(p, slackGo+"/") {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("%s imports %q: only internal/slack may import slack-go", rel, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("walked %d Go files from %s: not the module", files, root)
	}
}
