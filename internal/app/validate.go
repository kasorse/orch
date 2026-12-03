package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/logging"
	"github.com/kasorse/orch/internal/repository"
)

// runDoctor is `orchestrator doctor`, and `validate`, its synonym (MVP.md §55.1): the checks of
// the fail-fast chain and those only the doctor makes, each reported as ok, warn, fail or skip.
// Unlike a run it does not stop at the first failure: a failed check skips only the checks that
// need it. The exit code is the first failure's. It checks the Jira variables whenever the
// section is present, so it answers "would run --jira work here?", and asks Jev whether it
// serves decision.model.
func runDoctor(ctx context.Context, configPath, claudeAuthFlag, codexAuthFlag string, push bool, stdout io.Writer) error {
	executor := execution.NewOSProcessExecutor()
	reporter := logging.NewTerminalReporter(stdout)
	c := &chain{configPath: configPath, claudeAuthFlag: claudeAuthFlag, codexAuthFlag: codexAuthFlag,
		registry: newRegistry(executor), executor: executor,
		depOpts: func(cfg config.Config) config.DependencyOptions {
			return config.DependencyOptions{Jira: cfg.Jira != nil, Listener: cfg.Listener != nil, GitLab: cfg.GitLab != nil && cfg.GitLab.APITokenEnv != ""}
		}}
	checks := append(configChecks(),
		check{name: "delivery", needs: []string{"config"}, run: func(ctx context.Context, c *chain) (checkOutcome, error) {
			return checkValidateDelivery(ctx, c.cfg, push, executor)
		}},
		check{name: "jev model", needs: []string{"config"}, run: checkJevStep},
	)
	results, first := walkChecks(ctx, c, checks, false)

	failed, warned, total := 0, 0, 0
	for _, r := range results {
		switch {
		case r.skippedBy != "":
			reporter.Check(logging.CheckSkip, r.name, "needs: "+r.skippedBy)
		case r.err != nil:
			failed++
			reporter.Check(logging.CheckFail, r.name, r.err.Error())
		case r.outcome.hidden:
			continue
		case len(r.outcome.warns) > 0:
			warned++
			reporter.Check(logging.CheckWarn, r.name, strings.Join(append([]string{r.outcome.text}, r.outcome.warns...), "\n"))
		default:
			reporter.Check(logging.CheckOK, r.name, r.outcome.text)
		}
		total++
	}
	reporter.ChecksDone(total, failed, warned)
	if first != nil {
		return &doctorError{failed: failed, total: total, first: first}
	}
	return nil
}

// doctorError is the doctor's result when a check failed: every failure was printed already,
// so its message is a count; its exit code is the first failure's (exitcode.FromError unwraps).
type doctorError struct {
	failed, total int
	first         error
}

func (e *doctorError) Error() string {
	return fmt.Sprintf("%d of %d checks failed (see above)", e.failed, e.total)
}

func (e *doctorError) Unwrap() error { return e.first }

// checkValidateDelivery is what the doctor adds when the configured isolation is worktree
// (specs/delivery/SPEC.md §8): the delivery remote exists in the repository the doctor runs in,
// and the secret scan is on. The target (check 2) depends on the run's branch and is left to the
// run. Outside a git repository there is no remote to look for, and the doctor says nothing
// about it, as it never needed a repository before. Without a push (the hidden --story-no-push of
// a story with story.push: false) the remote is not needed.
func checkValidateDelivery(ctx context.Context, cfg config.Config, push bool, executor execution.ProcessExecutor) (checkOutcome, error) {
	if cfg.Execution.IsolationMode() != config.IsolationWorktree {
		return checkOutcome{text: "isolation inplace: a run commits on your branch, nothing is pushed"}, nil
	}
	text := "a worktree run can commit and push"
	if !push {
		text = "a worktree run can commit (no push)"
	}
	if cwd, err := os.Getwd(); err == nil && push {
		if repo, err := repository.Open(ctx, cwd, executor); err == nil {
			if err := checkDeliveryRemote(ctx, repo, cfg); err != nil {
				return checkOutcome{}, err
			}
			text = fmt.Sprintf("a worktree run can commit and push to %s", cfg.Delivery.RemoteName())
		}
	}
	if err := checkDeliverySecretScan(cfg); err != nil {
		return checkOutcome{}, err
	}
	return checkOutcome{text: text}, nil
}

// checkJevStep asks Jev whether it serves decision.model; a check that on_failure: ask lets go
// on (checkJevModel's warning) is a warning here.
func checkJevStep(ctx context.Context, c *chain) (checkOutcome, error) {
	var warning bytes.Buffer
	checked, err := checkJevModel(ctx, c.cfg, &warning)
	if err != nil {
		return checkOutcome{}, err
	}
	if w := strings.TrimSpace(warning.String()); w != "" {
		return checkOutcome{text: "jev " + c.cfg.Decision.Model, warns: []string{strings.TrimPrefix(w, "Warning: ")}}, nil
	}
	if !checked {
		return checkOutcome{hidden: true}, nil
	}
	return checkOutcome{text: "jev serves " + c.cfg.Decision.Model}, nil
}
