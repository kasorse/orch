// Package antigravity adapts the Antigravity CLI ("agy") to the common provider.Client
// interface (specs/antigravity/SPEC.md). It replaces the former adapter of Google's earlier CLI. Until
// the call of specs/antigravity/SPEC.md §1 is built (AG02), the adapter supports no
// authority: every route to it is refused before any AI call. The argv below is the
// placeholder of the former adapter, isolated here so the real call replaces it without
// touching orchestrator code (see buildArgs).
package antigravity

import (
	"context"
	"errors"
	"fmt"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/provider"
)

const executable = "agy"

type Client struct {
	Executor execution.ProcessExecutor
}

func New(executor execution.ProcessExecutor) *Client {
	return &Client{Executor: executor}
}

// buildArgs is the placeholder argv, not the call of specs/antigravity/SPEC.md §1 (AG02
// replaces it: the prompt goes on stdin as a stream-json event, never in argv). Each
// authority needs its checks of that spec before Supports may report it.
func buildArgs(model, prompt string) []string {
	return []string{"-p", prompt, "-m", model}
}

// redactedArgs mirrors buildArgs' shape but replaces the prompt with a byte count -
// this is the one place that knows the prompt occupies argv position 1, so
// apperr.ProviderError never has to know or receive the real prompt text.
func redactedArgs(model string, promptLen int) []string {
	return []string{"-p", fmt.Sprintf("<prompt: %d chars>", promptLen), "-m", model}
}

// Supports is false for every authority. The permission translation of agy is specified
// in specs/antigravity/SPEC.md and built by AG02; an unverified translation must not ship
// as verified (specs/permissions/SPEC.md §6.4, D13): until it is, every route to
// antigravity is refused before any AI call rather than run with unknown authority.
func (c *Client) Supports(a domain.Authority) bool {
	return false
}

// Execute refuses every request: antigravity supports no authority yet (see Supports).
// The call path below is kept, and tested, until AG02 replaces it.
func (c *Client) Execute(ctx context.Context, req provider.Request) (provider.Result, error) {
	if !c.Supports(req.Authority) {
		return provider.Result{}, &apperr.AuthorityError{
			Provider:  string(provider.Antigravity),
			Authority: string(req.Authority),
			Reason:    "No permission translation for antigravity (agy) is built yet (specs/antigravity/SPEC.md, specs/permissions/SPEC.md §6.4).",
		}
	}
	return c.run(ctx, req)
}

func (c *Client) run(ctx context.Context, req provider.Request) (provider.Result, error) {
	args := buildArgs(req.Model, req.Prompt)

	spec := execution.Spec{
		Executable: executable,
		Args:       args,
		WorkingDir: req.WorkingDir,
		Env:        execution.ScrubbedEnv(),
	}
	if req.Stream != nil {
		spec.StdoutSink = req.Stream
		spec.StderrSink = req.Stream
	}

	res, err := c.Executor.Run(ctx, spec)

	result := provider.Result{
		Output:   res.Stdout,
		Stderr:   res.Stderr,
		ExitCode: res.ExitCode,
		Duration: res.Duration,
	}

	if err != nil {
		kind := apperr.FailureSpawn
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			kind = apperr.FailureTimeout
		case errors.Is(err, context.Canceled):
			kind = apperr.FailureCancelled
		}
		return result, &apperr.ProviderError{
			Provider:   string(provider.Antigravity),
			Model:      req.Model,
			Kind:       kind,
			Executable: executable,
			Args:       redactedArgs(req.Model, len(req.Prompt)),
			WorkingDir: req.WorkingDir,
			ExitCode:   res.ExitCode,
			Duration:   res.Duration,
			Stdout:     res.Stdout,
			Stderr:     res.Stderr,
			Err:        err,
		}
	}

	if res.ExitCode != 0 {
		return result, &apperr.ProviderError{
			Provider:   string(provider.Antigravity),
			Model:      req.Model,
			Kind:       apperr.FailureExit,
			Executable: executable,
			Args:       redactedArgs(req.Model, len(req.Prompt)),
			WorkingDir: req.WorkingDir,
			ExitCode:   res.ExitCode,
			Duration:   res.Duration,
			Stdout:     res.Stdout,
			Stderr:     res.Stderr,
		}
	}

	return result, nil
}
