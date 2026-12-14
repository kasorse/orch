# AI Model Orchestrator

A local CLI that takes one engineering task, decides from a model's probabilities which stages it
needs (research, investigation, implementation, testing, review), and runs them with the AI CLIs
you have installed (`claude`, `codex`, `antigravity` as `agy`) against your git repository. Go code decides
everything; models only reason, and only your test command's exit code says whether tests pass.

## Install

```
go install github.com/kasorse/orch/cmd/orchestrator@latest
```

You need Go 1.26.1 or later, `git`, the [Claude Code](https://docs.anthropic.com/en/docs/claude-code)
CLI (logged in, or an `ANTHROPIC_API_KEY`), and on Linux
[bubblewrap](https://github.com/containers/bubblewrap) for the test sandbox (Ubuntu 24.04 and later
also need an [AppArmor profile](docs/security.md#sandboxing-the-test-step)). On macOS the tests run
unsandboxed. The full list: [docs/usage.md](docs/usage.md#prerequisites).

## First run

```
cd your-repository
orchestrator init                    # writes orchestrator.yaml for the stack it finds
orchestrator doctor                  # checks the config, the host and the credentials at once
orchestrator run "add a --dry-run flag to the export command"
```

`init` finds the stack at the root (Go, Node, Python, Rust, Maven), writes its test command,
checks and sandbox caches, and prints what to check. `doctor` reports every problem at once;
`doctor --network` also signs in to Jira and GitLab (and Slack, with `listener.slack`). Add `.orchestrator/` to your `.gitignore`.

`run` prints the decided workflow, asks you to approve it and to pick a mode (`manual` confirms
every step, `auto` asks nothing; `--mode` picks it up front). A task that changes code runs in a git worktree of its own, so your working tree is never
touched, and ends with a commit, a push that opens a merge request, and the worktree's removal,
each asked first; `run --inplace` works in your tree and only offers a commit. `orchestrator help`
lists every command.

## Where things are

Each run is a directory under `.orchestrator/runs/<run-id>/`: `run.json` (the state, every step and
its cost), `summary.md` (what happened, for a person), `decision.json`, the prompts in `artifacts/`
and every process's output in `logs/`. A failed or stopped run continues with
`orchestrator resume <run-id>`. See [run artifacts and reading a failure](docs/artifacts.md).

## Documentation

- [Usage](docs/usage.md): installing, how a workflow is decided, every command, modes, choosing
  the stages, resume, `review`, `revise`.
- [Configuration](docs/configuration.md): every section, governance, the claude and codex
  credentials.
- [Security](docs/security.md): the threat model, the permission of each step, the guard, the test
  sandbox, extensions, what leaves the machine, what is not protected.
- [Delivery](docs/delivery.md): the commit, the branch and the merge request.
- [Jira](docs/jira.md): a ticket as the task, stories across services, the Jira listener (with
  its pipeline and review loops, and a ticket's end-to-end tests written first in their own
  repository and checked against the deployed change) and Slack as its second source of tasks
  (mention the bot and the message runs in the listener's slots; its thread gets the progress, the
  plan to approve with `mode: approve`, the questions of an unclear task, answered in the thread or
  with Run anyway, and the merge request).
- [CI and exit codes](docs/ci.md), [the API transport](docs/api-transport.md),
  [developing the orchestrator](docs/testing.md).

`MVP.md` and `specs/` are the internal design record (the normative specification and each
feature's design and tasks); `CLAUDE.md` summarizes the invariants for the code.

## License

Source-available under the [PolyForm Noncommercial License 1.0.0](LICENSE): free for
personal use, research, education and noncommercial organizations. Any commercial use needs
a separate commercial license — contact the author (orsaevkhasan@gmail.com).
