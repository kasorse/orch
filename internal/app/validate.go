package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/logging"
	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/repository"
)

// runDoctor is `orchestrator doctor`, and `validate`, its synonym (MVP.md §55.1): the checks of
// the fail-fast chain and those only the doctor makes, each reported as ok, warn, fail or skip.
// Unlike a run it does not stop at the first failure: a failed check skips only the checks that
// need it. The exit code is the first failure's. It checks the Jira variables whenever the
// section is present, so it answers "would run --jira work here?", and asks Jev whether it
// serves decision.model. With network it also reaches Jira, GitLab and Slack (auth.test, with
// listener.slack) with the configured credentials; without it, it makes no request but Jev's.
func runDoctor(ctx context.Context, configPath, claudeAuthFlag, codexAuthFlag string, push, network bool, stdout io.Writer) error {
	executor := execution.NewOSProcessExecutor()
	reporter := logging.NewTerminalReporter(stdout)
	c := &chain{configPath: configPath, claudeAuthFlag: claudeAuthFlag, codexAuthFlag: codexAuthFlag,
		registry: newRegistry(executor), executor: executor,
		depOpts: func(cfg config.Config) config.DependencyOptions {
			return config.DependencyOptions{Jira: cfg.Jira != nil, Listener: cfg.Listener != nil, GitLab: cfg.GitLab != nil && cfg.GitLab.APITokenEnv != ""}
		}}
	// repo is the repository the doctor runs in; nil outside one.
	var repo *repository.Repository
	checks := []check{{name: "git", run: func(ctx context.Context, _ *chain) (checkOutcome, error) {
		out, r, err := checkGit(ctx, executor)
		repo = r
		return out, err
	}}}
	checks = append(checks, configChecks()...)
	checks = append(checks,
		check{name: "agy sign-in", needs: []string{"provider CLIs"}, applies: routesTo(provider.Antigravity), run: checkAgySignIn},
		check{name: "delivery", needs: []string{"config"}, run: func(ctx context.Context, c *chain) (checkOutcome, error) {
			return checkValidateDelivery(ctx, c.cfg, push, repo)
		}},
		check{name: "jev model", needs: []string{"config"}, run: checkJevStep},
		check{name: "runs ignored", needs: []string{"git"}, run: func(ctx context.Context, _ *chain) (checkOutcome, error) {
			return checkRunsIgnored(ctx, repo, executor), nil
		}},
	)
	if network {
		// Only here: without --network they are not checks at all, not skipped ones.
		checks = append(checks,
			check{name: "jira", needs: []string{"dependencies"}, applies: func(c *chain) bool { return c.cfg.Jira != nil }, run: func(ctx context.Context, c *chain) (checkOutcome, error) {
				id, err := newListenerJiraClient(c.cfg).Myself(ctx)
				if err != nil {
					return checkOutcome{}, err
				}
				return checkOutcome{text: fmt.Sprintf("%s answers as %s", c.cfg.Jira.BaseURL, id)}, nil
			}},
			check{name: "gitlab", needs: []string{"dependencies"}, applies: func(c *chain) bool { return c.cfg.GitLab != nil && c.cfg.GitLab.APITokenEnv != "" }, run: func(ctx context.Context, c *chain) (checkOutcome, error) {
				if err := newListenerGitLab(c.cfg, nil).CheckReadOnly(ctx); err != nil {
					return checkOutcome{}, err
				}
				return checkOutcome{text: fmt.Sprintf("%s takes gitlab.api_token_env (%s): active, read-only", c.cfg.GitLab.BaseURL, c.cfg.GitLab.APITokenEnv)}, nil
			}},
			check{name: "slack", needs: []string{"dependencies"}, applies: func(c *chain) bool { return c.cfg.Listener != nil && c.cfg.Listener.Slack != nil }, run: func(ctx context.Context, c *chain) (checkOutcome, error) {
				return checkSlackNetwork(ctx, c.cfg)
			}},
		)
	}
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
// run. Outside a git repository (repo nil) there is no remote to look for: the text says it was
// not checked. Without a push (the hidden --story-no-push of a story with story.push: false) the
// remote is not needed.
func checkValidateDelivery(ctx context.Context, cfg config.Config, push bool, repo *repository.Repository) (checkOutcome, error) {
	if cfg.Execution.IsolationMode() != config.IsolationWorktree {
		return checkOutcome{text: "isolation inplace: a run commits on your branch, nothing is pushed"}, nil
	}
	text := "a worktree run can commit (no push)"
	switch {
	case push && repo == nil:
		text = "a worktree run can commit; the remote was not checked (no repository)"
	case push:
		if err := checkDeliveryRemote(ctx, repo, cfg); err != nil {
			return checkOutcome{}, err
		}
		text = fmt.Sprintf("a worktree run can commit and push to %s", cfg.Delivery.RemoteName())
	}
	if err := checkDeliverySecretScan(cfg); err != nil {
		return checkOutcome{}, err
	}
	return checkOutcome{text: text}, nil
}

// checkGit: without git nothing works, so the step fails; outside a repository it warns, as
// only run, resume and review need one.
func checkGit(ctx context.Context, executor execution.ProcessExecutor) (checkOutcome, *repository.Repository, error) {
	res, err := executor.Run(ctx, execution.Spec{Executable: "git", Args: []string{"--version"}})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit code %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return checkOutcome{}, nil, &apperr.DependencyError{Msg: "git --version failed", Err: err}
	}
	version := strings.TrimPrefix(strings.TrimSpace(res.Stdout), "git version ")
	cwd, err := os.Getwd()
	if err != nil {
		return checkOutcome{text: "git " + version, warns: []string{"the working directory: " + err.Error()}}, nil, nil
	}
	repo, err := repository.Open(ctx, cwd, executor)
	if err != nil {
		// The cause is git's own (not a repository, dubious ownership, ...): a fixed sentence would hide it.
		return checkOutcome{text: "git " + version, warns: []string{err.Error() + "; run, resume and review need a repository"}}, nil, nil
	}
	top, err := repo.TopLevel(ctx)
	if err != nil {
		top = cwd
	}
	return checkOutcome{text: fmt.Sprintf("git %s, repository %s", version, top)}, repo, nil
}

// checkRunsIgnored warns when git would see the run directories: a run's logs and prompts would
// show in git status and could be committed. The trailing slash matters: before the first run the
// directory does not exist, and git applies a directory-only pattern (.orchestrator/runs/) to a
// missing path only when the path says it is a directory.
func checkRunsIgnored(ctx context.Context, repo *repository.Repository, executor execution.ProcessExecutor) checkOutcome {
	if repo == nil {
		return checkOutcome{hidden: true}
	}
	const runs = ".orchestrator/runs/"
	res, err := executor.Run(ctx, execution.Spec{Executable: "git", Args: []string{"check-ignore", "-q", runs}, WorkingDir: repo.Dir})
	switch {
	case err != nil:
		return checkOutcome{text: runs, warns: []string{"git check-ignore failed: " + err.Error()}}
	case res.ExitCode == 0:
		return checkOutcome{text: runs + " is ignored"}
	case res.ExitCode == 1:
		return checkOutcome{text: runs, warns: []string{"git does not ignore " + runs + ": add .orchestrator/ to .gitignore, or a run's logs and prompts can be committed"}}
	default:
		return checkOutcome{text: runs, warns: []string{fmt.Sprintf("git check-ignore failed (exit code %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))}}
	}
}

// routesTo is a check's applies for a provider the config routes a call to.
func routesTo(id provider.ID) func(c *chain) bool {
	return func(c *chain) bool { return slices.Contains(config.ProvidersInUse(c.cfg), string(id)) }
}

// signInChecker is an adapter that can tell whether its CLI is signed in (the antigravity one:
// `agy login --status`, specs/antigravity/SPEC.md §1.8).
type signInChecker interface {
	SignedIn(ctx context.Context) (bool, error)
}

// checkAgySignIn is the doctor's sign-in check of agy. A run does not make it: an unsigned call
// fails on its own.
func checkAgySignIn(ctx context.Context, c *chain) (checkOutcome, error) {
	client, err := c.registry.Resolve(string(provider.Antigravity))
	if err != nil {
		return checkOutcome{}, err
	}
	s, ok := client.(signInChecker)
	if !ok {
		return checkOutcome{hidden: true}, nil
	}
	signedIn, err := s.SignedIn(ctx)
	if err != nil {
		return checkOutcome{}, apperr.NewDependencyError("cannot tell whether agy is signed in: "+err.Error(), err)
	}
	if !signedIn {
		return checkOutcome{}, apperr.NewDependencyError("agy is not signed in (agy login --status); run: agy login", nil)
	}
	return checkOutcome{text: "agy is signed in (agy login --status)"}, nil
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
