package app

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/scaffold"
)

// runInit is `orchestrator init` (MVP.md §55.2): it finds the stack at the working directory's
// root and writes a config that passes Validate. It asks nothing, calls nothing and never
// overwrites: an existing file is refused before anything is read. With toStdout the config goes
// to stdout and the summary to stderr.
func runInit(configPath, testCommand string, toStdout bool, stdout, stderr io.Writer) error {
	if !toStdout {
		if _, err := os.Lstat(configPath); !errors.Is(err, fs.ErrNotExist) {
			return &apperr.ConfigError{Msg: fmt.Sprintf("%s already exists: init never overwrites a config (remove it, or give another --config, or use --stdout)", configPath)}
		}
	}
	dir, err := os.Getwd()
	if err != nil {
		return &apperr.ConfigError{Msg: "the working directory", Err: err}
	}
	home, _ := os.UserHomeDir()
	stacks := scaffold.Detect(dir, os.Getenv, home, runtime.GOOS)
	out, err := scaffold.Render(stacks, scaffold.Options{
		Version: Version, Date: time.Now().Format(time.DateOnly), GOOS: runtime.GOOS, TestCommand: testCommand,
	})
	if err != nil {
		return &apperr.ConfigError{Msg: err.Error()}
	}

	summary := stdout
	if toStdout {
		if _, err := stdout.Write(out); err != nil {
			return err
		}
		summary = stderr
	} else {
		// O_EXCL: a file that appeared since the check above is still not overwritten.
		f, err := os.OpenFile(configPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return &apperr.ConfigError{Msg: "cannot write " + configPath, Err: err}
		}
		if _, err := f.Write(out); err != nil {
			f.Close()
			return &apperr.ConfigError{Msg: "cannot write " + configPath, Err: err}
		}
		if err := f.Close(); err != nil {
			return &apperr.ConfigError{Msg: "cannot write " + configPath, Err: err}
		}
		fmt.Fprintf(summary, "wrote %s\n", filepath.Clean(configPath))
	}
	printInitSummary(summary, stacks, testCommand)
	return nil
}

func printInitSummary(w io.Writer, stacks []scaffold.Stack, testCommand string) {
	var found, tests []string
	for _, s := range stacks {
		found = append(found, fmt.Sprintf("%s (%s)", s.Name, s.From))
		if s.Test != "" {
			tests = append(tests, s.Test)
		}
	}
	if len(found) == 0 {
		found = []string{"none"}
	}
	fmt.Fprintf(w, "stacks: %s\n", strings.Join(found, ", "))
	test := strings.Join(tests, " && ")
	if testCommand != "" {
		test = testCommand
	}
	fmt.Fprintf(w, "check:  test.command %q runs your whole suite\n", test)
	for _, s := range stacks {
		for _, b := range append(append([]string(nil), s.ROBinds...), s.RWBinds...) {
			fmt.Fprintf(w, "check:  the sandbox bind %s is the cache your tests need\n", b)
		}
		if s.Setup != "" {
			fmt.Fprintf(w, "check:  worktree.setup %q installs the dependencies\n", s.Setup)
		}
	}
	if runtime.GOOS != "linux" {
		fmt.Fprintf(w, "note:   test.sandbox is none on %s: the tests run unsandboxed\n", runtime.GOOS)
	}
	fmt.Fprintln(w, "next:   orchestrator doctor")
}
