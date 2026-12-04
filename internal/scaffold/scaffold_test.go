package scaffold

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/kasorse/orch/internal/config"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// Every case's output is its golden file and passes config.Load and config.Validate
// (specs/onboarding/SPEC.md §2.3).
func TestRender(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		// caches are the directories that exist under the fixed home.
		caches      []string
		goos        string
		testCommand string
	}{
		{name: "go", files: map[string]string{"go.mod": "module x\n"}, caches: []string{"go/pkg/mod", ".cache/go-build"}},
		{name: "go-no-caches", files: map[string]string{"go.mod": "module x\n"}},
		{name: "node-npm", files: map[string]string{"package.json": `{"scripts":{"test":"jest","build":"tsc","lint":"eslint ."}}`}},
		{name: "node-pnpm", files: map[string]string{"package.json": `{"scripts":{"test":"vitest","typecheck":"tsc --noEmit"}}`, "pnpm-lock.yaml": ""}},
		{name: "node-yarn", files: map[string]string{"package.json": `{"scripts":{"test":"jest"}}`, "yarn.lock": ""}},
		{name: "node-bun", files: map[string]string{"package.json": `{"scripts":{"test":"bun test"}}`, "bun.lockb": ""}},
		{name: "python-uv", files: map[string]string{"pyproject.toml": "", "uv.lock": ""}},
		{name: "python-poetry", files: map[string]string{"pyproject.toml": "", "poetry.lock": ""}},
		{name: "python", files: map[string]string{"pyproject.toml": ""}},
		{name: "rust", files: map[string]string{"Cargo.toml": ""}, caches: []string{".cargo/registry"}},
		{name: "java-mvnw", files: map[string]string{"pom.xml": "", "mvnw": ""}, caches: []string{".m2/repository"}},
		{name: "java", files: map[string]string{"pom.xml": ""}},
		{name: "go-and-node", files: map[string]string{"go.mod": "module x\n", "package.json": `{"scripts":{"test":"jest","lint":"eslint ."}}`, "package-lock.json": ""}, caches: []string{"go/pkg/mod"}},
		{name: "go-darwin", files: map[string]string{"go.mod": "module x\n"}, caches: []string{"go/pkg/mod", "Library/Caches/go-build"}, goos: "darwin"},
		{name: "test-command", files: map[string]string{"README.md": ""}, testCommand: "make test"},
		{name: "node-no-test-with-command", files: map[string]string{"package.json": `{"scripts":{"build":"tsc"}}`}, testCommand: "./scripts/test.sh"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, home := t.TempDir(), t.TempDir()
			for name, body := range tc.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range tc.caches {
				if err := os.MkdirAll(filepath.Join(home, c), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			goos := tc.goos
			if goos == "" {
				goos = "linux"
			}
			stacks := Detect(dir, func(string) string { return "" }, home, goos)
			out, err := Render(stacks, Options{Version: "v0.0.0-test", Date: "2026-12-03", GOOS: goos, TestCommand: tc.testCommand})
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			golden := filepath.Join("testdata", tc.name+".yaml")
			if *update {
				if err := os.WriteFile(golden, out, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run with -update)", err)
			}
			if string(out) != string(want) {
				t.Errorf("output differs from %s:\n%s", golden, out)
			}

			path := filepath.Join(t.TempDir(), "orchestrator.yaml")
			if err := os.WriteFile(path, out, 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatalf("Load: %v\n%s", err, out)
			}
			if err := config.Validate(cfg); err != nil {
				t.Fatalf("Validate: %v\n%s", err, out)
			}
		})
	}
}

// No stack with a test command and no --test-command: Render refuses, naming the files it
// looked for.
func TestRender_NoTestCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"build":"tsc"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, stacks := range [][]Stack{nil, Detect(dir, func(string) string { return "" }, t.TempDir(), "linux")} {
		if _, err := Render(stacks, Options{GOOS: "linux"}); !errors.Is(err, ErrNoTestCommand) {
			t.Errorf("Render(%v) = %v, want ErrNoTestCommand", stacks, err)
		}
	}
}
