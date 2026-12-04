// Package scaffold writes a starting orchestrator.yaml for the repository at hand (MVP.md §55.2,
// specs/onboarding/SPEC.md §2): Detect reads the root's files to find its stacks, Render turns
// them into the config. Neither starts a process or reaches the network.
package scaffold

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Stack is one build system found at the repository's root.
type Stack struct {
	// Name is the stack's short name, the prefix of its checks when there are several: go, node,
	// python, rust, java.
	Name string
	// From names the files the stack was found from, as the config's comments cite them.
	From string
	// Test is the test command; empty for a package.json without scripts.test.
	Test   string
	Checks []Check
	// ROBinds and RWBinds are the caches the sandbox re-exposes, "~/"-relative when under home;
	// only those that exist.
	ROBinds, RWBinds []string
	// Setup is the command worktree.setup runs; empty for none.
	Setup string
}

// Check is one entry of checks:.
type Check struct{ Name, Command string }

// Looked are the files Detect looks for, in the order their stacks are written.
var Looked = []string{"go.mod", "package.json", "pyproject.toml", "Cargo.toml", "pom.xml"}

// Detect finds the stacks at dir's root (no recursion). getenv and home locate the caches, goos
// where Go keeps its build cache. It reads files and stats paths; it starts no process.
func Detect(dir string, getenv func(string) string, home, goos string) []Stack {
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	exists := func(p string) bool {
		_, err := os.Stat(p)
		return p != "" && err == nil
	}
	bind := func(p string) string {
		if rel, err := filepath.Rel(home, p); err == nil && home != "" && rel != "." && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
		return p
	}
	var stacks []Stack

	if has("go.mod") {
		s := Stack{Name: "go", From: "go.mod", Test: "go test ./...",
			Checks: []Check{{"build", "go build ./..."}, {"vet", "go vet ./..."}}}
		mod := getenv("GOMODCACHE")
		if mod == "" {
			if gopath, _, _ := strings.Cut(getenv("GOPATH"), string(os.PathListSeparator)); gopath != "" {
				mod = filepath.Join(gopath, "pkg", "mod")
			} else {
				mod = filepath.Join(home, "go", "pkg", "mod")
			}
		}
		if exists(mod) {
			s.ROBinds = append(s.ROBinds, bind(mod))
		}
		cache := getenv("GOCACHE")
		if cache == "" {
			cache = filepath.Join(home, ".cache", "go-build")
			if xdg := getenv("XDG_CACHE_HOME"); xdg != "" && goos != "darwin" {
				cache = filepath.Join(xdg, "go-build")
			}
			if goos == "darwin" {
				cache = filepath.Join(home, "Library", "Caches", "go-build")
			}
		}
		if exists(cache) {
			s.RWBinds = append(s.RWBinds, bind(cache))
		}
		stacks = append(stacks, s)
	}

	if has("package.json") {
		pm, lock, setup := "npm", "", "npm ci"
		switch {
		case has("pnpm-lock.yaml"):
			pm, lock, setup = "pnpm", "pnpm-lock.yaml", "pnpm install --frozen-lockfile"
		case has("yarn.lock"):
			pm, lock, setup = "yarn", "yarn.lock", "yarn install --frozen-lockfile"
		case has("bun.lock"), has("bun.lockb"):
			lock = "bun.lock"
			if !has("bun.lock") {
				lock = "bun.lockb"
			}
			pm, setup = "bun", "bun install --frozen-lockfile"
		}
		from := "package.json"
		if lock != "" {
			from += ", " + lock
		}
		s := Stack{Name: "node", From: from, Setup: setup}
		var pkg struct {
			Scripts map[string]any `json:"scripts"`
		}
		// An unreadable package.json gives no scripts: no test, no checks.
		if data, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
			_ = json.Unmarshal(data, &pkg)
		}
		if _, ok := pkg.Scripts["test"]; ok {
			s.Test = pm + " test"
		}
		for _, name := range []string{"build", "lint", "typecheck"} {
			if _, ok := pkg.Scripts[name]; ok {
				s.Checks = append(s.Checks, Check{name, pm + " run " + name})
			}
		}
		stacks = append(stacks, s)
	}

	if has("pyproject.toml") {
		s := Stack{Name: "python", From: "pyproject.toml", Test: "python -m pytest"}
		switch {
		case has("uv.lock"):
			s.From, s.Test, s.Setup = "pyproject.toml, uv.lock", "uv run pytest", "uv sync"
		case has("poetry.lock"):
			s.From, s.Test, s.Setup = "pyproject.toml, poetry.lock", "poetry run pytest", "poetry install"
		}
		stacks = append(stacks, s)
	}

	if has("Cargo.toml") {
		s := Stack{Name: "rust", From: "Cargo.toml", Test: "cargo test", Checks: []Check{{"build", "cargo build"}}}
		registry := filepath.Join(home, ".cargo", "registry")
		if ch := getenv("CARGO_HOME"); ch != "" {
			registry = filepath.Join(ch, "registry")
		}
		if exists(registry) {
			s.ROBinds = append(s.ROBinds, bind(registry))
		}
		stacks = append(stacks, s)
	}

	if has("pom.xml") {
		s := Stack{Name: "java", From: "pom.xml", Test: "mvn -B test"}
		if has("mvnw") {
			s.From, s.Test = "pom.xml, mvnw", "./mvnw -B test"
		}
		if repo := filepath.Join(home, ".m2", "repository"); exists(repo) {
			s.ROBinds = append(s.ROBinds, bind(repo))
		}
		stacks = append(stacks, s)
	}
	return stacks
}
