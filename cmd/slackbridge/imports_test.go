package main

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestImportBoundary keeps the bridge a client of the orchestrator: from the core it takes only
// the Jira client, its ticket type and the secret rules, and it starts orchestrator as a program
// for everything else. No other package of the module imports the Slack library.
func TestImportBoundary(t *testing.T) {
	allowed := map[string]bool{
		"github.com/kasorse/orch/internal/domain":     true,
		"github.com/kasorse/orch/internal/jira":       true,
		"github.com/kasorse/orch/internal/secretscan": true,
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	here, _ := filepath.Abs(".")
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "bench" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		mine := filepath.Dir(path) == here
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			switch {
			case mine && strings.HasPrefix(p, "github.com/kasorse/orch/") && !allowed[p]:
				t.Errorf("%s imports %q: the bridge takes from the core only %v", path, p, allowed)
			case !mine && strings.HasPrefix(p, "github.com/slack-go/"):
				t.Errorf("%s imports %q: only cmd/slackbridge talks to Slack", path, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
