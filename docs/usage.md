# Usage

## Prerequisites

- Go 1.26.1 or later.
- `git`, on `PATH`, and the target repository must already be a git repo.
- For each provider referenced in your config (`claude`, `codex`, and/or `antigravity`, whose CLI is `agy`) — by an
  action, the translator, or an LLM decision provider — that provider's CLI must be installed
  and resolvable via `PATH` (`exec.LookPath`). You only need the providers your config
  actually uses.
- With `decision.provider: jev`: a Jev API key in the environment variable named by
  `decision.jev.api_key_env` (default `JEV_API_KEY`) — or `decision.jev.mock: true` to run
  without one (see [Configuration](configuration.md)).
- Only for `run --jira`: a `jira` section in the config and the Jira credentials in the
  environment variables it names (see [Taking the task from a Jira ticket](jira.md#taking-the-task-from-a-jira-ticket)).
- `claude` within the version range its permission flags were verified on (today
  `>= 2.1.283, < 2.2.0`); outside it the run refuses to start, see
  [Security model](security.md#security-model).
- For `antigravity`: `agy` between `>= 1.5.30, < 1.6.0`, signed in with `agy login` (Google
  OAuth; an API key or ADC is never passed to it). `orchestrator doctor` checks the sign-in
  (`agy login --status`); a run does not, and a call without it fails. agy keeps every
  conversation under `~/.gemini/antigravity-cli/conversations`.
- [bubblewrap](https://github.com/containers/bubblewrap) (`bwrap`): the test command runs
  sandboxed by default. Linux only; on macOS, or a host where bwrap cannot sandbox, set
  `test.sandbox: none` (see [Sandboxing the test step](security.md#sandboxing-the-test-step)).

## Building

```
go build -o orchestrator ./cmd/orchestrator
```

The Go module is `github.com/kasorse/orch`; the binary's package is
`github.com/kasorse/orch/cmd/orchestrator`.

`orchestrator version` prints what `go build` stamped from git: `0.5.0` on the commit tagged
`v0.5.0`, a pseudo-version such as `0.5.1-0.20261201223954-b395462614b8` after it, `+dirty` with
uncommitted or untracked files, and `dev` for `go run` or a build outside git. To release, tag the
commit (`git tag v0.5.1`) and build; nothing in the code changes.

## How a workflow is decided

1. **Language.** A request whose prose is at least 30% Cyrillic is translated.
2. **Pre-check.** The decision provider estimates whether classifying the request needs the
   repository, and how clear the request is (P(clear)); above `project_threshold`, project
   context is collected.
3. **Clarify.** If P(clear) is under `policy.clarify.threshold`, the task is made clear before
   anything else is decided, see [Clarifying an unclear task](#clarifying-an-unclear-task).
4. **Project context.** A compact summary — never whole files: language and dependencies
   from the manifest, test layout, bullet rules from `AGENTS.md`/`CLAUDE.md`/
   `CONTRIBUTING.md`, matching README/docs sections, the files relevant to the request with
   one-line summaries, git branch and changed paths.
5. **Classification.** Complexity distribution(s) and the probabilities of the two asked
   stages (development, research).
6. **Policy.** The cuts on size pick the complexity; its template, the asked stages over
   their thresholds and testing with development make the stages.
7. **Workflow.** `research → investigate → implement → test → review`, filtered to the
   enabled stages. A workflow without `implement` ends by printing the answer written by its
   last read-only step.

### Clarifying an unclear task

The pre-check also asks whether the request is clear enough to act on: is it stated what has to
be achieved, where, and how to tell that it is done. Go compares the answer, P(clear), with
`policy.clarify.threshold`. A clear task goes on at no extra cost.

Under the threshold (and with `clarify.enabled: true`) one more call runs before the decision:
the clarify step. It is routed by the `clarify` section, has authority `none` — no tools, so it
cannot open a file — and gets the request plus the repository's *instructions*, chosen by Go: the
bullet rules of `AGENTS.md`, `CLAUDE.md` and `CONTRIBUTING.md` and the Markdown sections of the
files `clarify.docs` matches (ranked by the request's words, cut to `clarify.max_bytes`; the deny
list is applied before anything is read). It lists what is unclear, with a question for each
point and, where the documentation says so, the answer and its source. The decision provider never
sees the instructions: it is asked again about the request followed by the clarification (the
re-check).

- **At a terminal** (not `--mode auto`) you see each point with the proposed answer: Enter keeps it,
  text replaces it, `-` leaves the point open. If the re-check still rates the task unclear you
  may add text to it, up to `clarify.max_rounds` times; an empty addition stops the run.
- **`--mode auto`** takes the answers the documentation supports and the model's stated
  assumptions, and leaves the rest open.
- If the task is still unclear after the re-check (in auto mode, or when the rounds are spent),
  the run stops with `task needs input` and exit code 4. The console and `summary.md` list the open
  points and the last P(clear) against the threshold. There is nothing to resume: change the task
  and start a new run.
- What was agreed is `task.clarification` in `run.json` and is given to the stages after the
  task, as the clarification. The stages still get your original request first. A failed
  clarify call fails the run (an unclear task never goes on unclarified).
- `run --stage` runs the same step; the stages stay yours. A story task (`run --story-task`)
  skips it: the task file is the plan. `clarify: {enabled: false}` turns the step off, and the
  run goes on whatever P(clear) is; the question is still asked and recorded in `decision.json`.

`policy.clarify.threshold` is not calibrated; `decisions calibrate` shows the P(clear)
distribution and the share of runs that stopped `task needs input`, and proposes nothing.

## Commands

```
orchestrator help                    # also --help or -h: the commands, run modes and every flag
orchestrator [--config path] version
orchestrator [--config path] init [--test-command "<cmd>"] [--stdout]
orchestrator [--config path] [--claude-auth m] [--codex-auth m] doctor [--network]   # validate: the same
orchestrator [--config path] [--claude-auth m] [--codex-auth m] run [--verbose|-v] "<task description>"
orchestrator [--config path] run --jira <KEY|URL> ["notes"]
orchestrator [--config path] run --stage <name> [--stage <name> ...] "<task>"
orchestrator [--config path] run [--inplace|--worktree] [--output json] "<task>"
orchestrator [--config path] [--mode m] [--output json] review --base <ref> [--head <ref>] [--task "<text>" | --jira <KEY|URL>]
orchestrator [--config path] story plan "<request>" [--jira <KEY|URL>] [--repo <name>]...
orchestrator [--config path] [--mode m] story run <spec_dir>/<slug> [--retry <ID>] [--parallel <N>]
orchestrator [--config path] story status <spec_dir>/<slug>
orchestrator [--config path] [--mode m] [--claude-auth m] [--codex-auth m] resume <run-id>
orchestrator runs report [--dir <path>]
orchestrator runs clean [--older-than <N>d | --unreadable] [--dry-run]
orchestrator decisions report
orchestrator decisions calibrate [--runs <dir>] [--min-runs N] [--size-target S/M/C] [--simple-max-hard F]
```

- `help`, `--help`, `-h` — prints the commands, the run modes and every flag with what it does,
  and runs nothing (`-h` anywhere on the line, even after a command).
- `version` — prints the build version.
- `init [--test-command "<cmd>"] [--stdout]` — writes `orchestrator.yaml` (or `--config`) for the
  repository in the current directory, asking nothing and calling nothing. The stack comes from
  the root's files (`go.mod`; `package.json` with its lockfile; `pyproject.toml` with `uv.lock` or
  `poetry.lock`; `Cargo.toml`; `pom.xml` with `mvnw`); several stacks' test commands are joined
  with `&&` and their checks named `<stack>-<name>`. The decision is made by claude (no Jev key);
  the policy is `orchestrator.example.yaml`'s; each detected value says which file it came from.
  An existing file is refused (exit 2); no stack and no `--test-command` is refused too.
  `--stdout` prints the config instead of writing it. It does not edit `.gitignore` (`doctor`
  warns when `.orchestrator/` is not ignored). It prints what to check, then `orchestrator
  doctor`.
- `doctor` (or `validate`, the same command) — checks the config, the host and the
  credentials the way a run would before its first call, and reports every check at once
  instead of stopping at the first failure: git and the repository, the config itself (unknown keys in a version-2
  config, a typo such as `timout`, are listed with their line numbers), the executables on
  `PATH`, the Jev API key and, when the config has a `jira` section, its credential variables,
  the claude credential mode, the test sandbox, each route's authority, the provider CLIs'
  versions, the delivery remote, and with a real (not mock) Jev whether it serves
  `decision.model`, and whether git ignores `.orchestrator/` (a warning if not). It runs
  nothing. `doctor --network` also signs in to Jira (`GET /myself`) and checks GitLab's
  `gitlab.api_token_env` (active, read-only); without the flag neither is reached. Each line is
  `ok`, `warn`, `fail` or `skip` (a check that needs one that failed); the exit code is the
  first failure's. Run this first when setting up a new config:

  ```text
  ok    git            git 2.43.0, repository /home/me/svc
  ok    config         orchestrator.yaml, org config: none
  fail  dependencies   configuration validation failed:

                       provider "codex" is configured for action "review",
                       but executable "codex" was not found in PATH.

                       Install the Codex CLI or update the configuration.
  ok    auth           claude auth: CLI login
  ok    sandbox        bwrap can create the test sandbox
  ok    authorities    every route's provider enforces its authority
  skip  provider CLIs  needs: dependencies
  ok    delivery       a worktree run can commit and push to origin
  ok    runs ignored   .orchestrator/runs/ is ignored

  1 of 9 checks failed, 0 warned
  ```
- `run "<task>"` — decides the workflow (printing the decision: context depth, complexity,
  who decided, the workflow) and executes it step by step against the repository in the
  current working directory, printing progress as it goes.
- `run --jira <KEY|URL> ["notes"]` — takes the task from a Jira ticket. See
  [Taking the task from a Jira ticket](jira.md#taking-the-task-from-a-jira-ticket).
- `run --stage <name> [--stage <name> ...] "<task>"` — runs exactly the stages you name and
  skips the decision layer (no translation, Jev or LLM call, project context). See
  [Choosing the stages yourself](#choosing-the-stages-yourself).
- `run --inplace` / `--worktree` — where a workflow with `implement` runs. A worktree is the
  default; see [Taking the result from its branch](delivery.md#taking-the-result-from-its-branch-worktree-runs).
- `review --base <ref> [--head <ref>]` — reviews a change somebody else wrote. See
  [Reviewing a change](#reviewing-a-change-orchestrator-review).
- `--output json` (`run`, `resume`, `review`) — one JSON line on stdout when the process exits,
  everything else on stderr. See [Exit codes and CI](ci.md#exit-codes-and-ci).
- `story plan`, `story run`, `story status` — split a task that spans services into a spec and
  ordered tasks, and run them. See [Planning and running a story](jira.md#planning-and-running-a-story).
- `resume <run-id>` — continues a run that failed, was stopped, was only planned
  (`--mode plan`) or whose process died, from where it stopped. See
  [Resuming a run](#resuming-a-run).
- `runs report [--dir <path>]` — what your runs cost and how they ended, over the run
  directories in `.orchestrator/runs/` (or every directory holding a `run.json` under
  `<path>`): the runs by status, then cost, success and the share of cost spent on the
  decision by complexity and by stage set, then the `decisions report` comparison below. Runs
  written before `outcome` existed are computed on the fly. It needs no config and calls
  nothing. The benchmark in [`bench/`](../bench/README.md) uses it on the run directories it
  collects.
- `runs clean [--older-than <N>d] [--dry-run]` — removes the git worktrees of runs older than
  the limit (default 7 days, by the run's `created_at`) whose worktree is still there. A run in
  use is skipped; a worktree git refuses to remove (uncommitted files) is kept and listed with
  git's reason. Never `--force`, and no branch is deleted: the run's branch stays.
  `--dry-run` lists what would be removed and changes nothing.
- `runs clean --unreadable [--dry-run]` — removes the run directories this version cannot read
  (a run started before a layout change, a damaged `run.json`), whatever their age, with their
  worktree when git lets it go; locked runs are skipped and no branch is deleted.
- `decisions report` — the older name of the last part of `runs report`, kept as an alias:
  compares the two complexity questions (`choice` and `score`) over
  the `decision.json` of every run in `.orchestrator/runs/`: agreement rate, a 3×3 matrix,
  mean confidence, and the runs where they disagree. Manual (`--stage`) runs, runs chosen by
  hand, mock answers and runs without the shadow question are skipped. It needs no config and
  calls nothing. Until there is Jev access, `decision.provider: claude` collects real data.
  Deciders are told apart by the `policy_hash` every decision records (the first 12 digits are
  printed; `—` for a run written before it existed), so runs before and after a threshold
  change are not mixed.
- `decisions calibrate [--runs <dir>] [--min-runs N] [--size-target S/M/C] [--simple-max-hard F]` — proposes `testing` and `review`
  thresholds from your run history (`.orchestrator/runs/`, or every run under `<dir>`). Runs
  are grouped by decision provider, model and `policy_hash`; for each group it prints the
  runs where the stage ran in probability buckets of 0.1 with the share the stage paid off in
  (testing: a test failed after an implement; review: a failing verdict followed by an
  implement), then comparison tables for research and investigation and a table per
  complexity and model (runs, completed share, mean `fix_iterations`, mean cost), and ends
  with a YAML diff of `policy.stages.thresholds` with the rows behind each line. A threshold
  is raised to the lowest bucket edge above it such that the stage paid off in none of at
  least `--min-runs` (default 10) runs below it; a bucket with fewer runs prints `not enough
  data`. Testing and review have probabilities only in decisions made before
  `specs/decision-shape`. A second section, per decision model and questions hash, shows how
  the decisions' sizes spread, which stage answers only repeat the size, the cuts for a target
  share (`--size-target`, default 50/35/15) and the share of runs that needed a fix per size;
  it ends with a YAML diff of `policy.complexity.cuts`, the medium cut lowered when the
  simple level would hold more than `--simple-max-hard` (default 0.2) hard runs. A third
  section shows the `P(clear)` of the first check per decision model and questions hash, how
  the checks ended, and the share of runs that stopped `task needs input`; it proposes no
  clarity threshold. Nothing is written; you apply the diff by hand. Manual (`--stage`) runs, runs chosen by hand and mock
  answers are skipped. It needs no config and calls nothing.
- `--mode plan|manual|accept-edits|auto` — without it, `run` asks you to approve or cancel the
  decided workflow and then to pick a mode; `manual` confirms every step. `auto` asks nothing
  (and, if the decision provider fails, stops instead of asking you to choose).
- `--verbose` / `-v` — the sole verbosity switch (no config key or environment variable
  equivalent). Adds the per-stage decision table (probability, threshold, forced, reason),
  each AI step's `Authority:` line and, for every provider call including translation and
  LLM decisions: the child process's live output prefixed with `  | `, a heartbeat line
  every 30s while the call is in flight, and a `✓ completed (Ns)` line. Without `--verbose`
  you only see a `→ running <provider>...` line before each call. The command line (the
  prompt is never in it: it goes on stdin, and the message says `prompt: N bytes on stdin` —
  the prompt body itself is never printed or logged, anywhere) and the working directory
  appear in a failure's message, with the path of the full log.
- **Terminal UI.** When stdout is an interactive terminal, the same information is rendered
  the way agentic CLIs like Claude Code do: a boxed run header, `⏺` blocks with `⎿` details,
  probability bars for the stages, an animated spinner with elapsed time while a model or
  the test command works, coloured review severities, styled prompts and a boxed summary
  with the chain of steps that ran. Piped or redirected output (CI logs, `| tee`) stays the
  plain text described above, byte for byte. `NO_COLOR=1` or `ORCHESTRATOR_PLAIN=1` forces
  plain text on a terminal too. Preview it without running a model:
  `ORCHESTRATOR_DEMO=1 go test ./internal/logging -run TestPretty_FullRun -v`.
- **Sidebar.** On a terminal at least 120 columns wide and 20 rows tall, the context lives
  in a sidebar pinned to the top right, out of the transcript. It shows the workflow
  checklist (the running step marked), usage and cost so far, the 5-hour and weekly rate
  limits, and the repository's branch and recent commits. It updates live. The transcript
  stays ordinary scrolling output: copy, scrollback and prompts work as usual, the sidebar
  steps aside while a question waits for an answer, and it never scrolls into the
  scrollback. When the run ends it closes, and the summary prints usage and limits
  inline. On narrower terminals a single dim status line between steps takes its place
  (`▸ test · 1/2 steps · 32k tok · $0.053 · 5h 95%`). `ORCHESTRATOR_SIDEBAR=off` keeps that
  layout on wide terminals too. Code diffs always stay in the transcript.
- **Review screen.** On an interactive terminal (macOS, Linux, BSD), the approval is a
  keyboard form instead of a typed `[a]pprove / [c]ancel`. In it you can:
  - toggle stages: `↑↓` and `space`, or the digits `1`-`6`;
  - override the complexity with `←→`. Picking one switches on the stages
    `policy.stages.force` forces for it, and switching a forced stage off is marked as an
    override;
  - pick the mode when no `--mode` was given;
  - press **Run** or **Cancel**: `Enter` runs, `Esc` cancels, `Tab` moves between rows.

  The workflow line under the form previews exactly what will run. An edit is recorded as
  `decision.edit` in `run.json` and `decision.json`, holding the complexity and the stages
  as decided, and a resume continues the edited workflow. A resume shows the same screen
  without the editing. Piped input, `--mode auto` and other terminals keep the line
  prompts.

Config loading, structural validation, dependency validation (executables on `PATH`, the
Jev API key) and the authority check (every route's provider can enforce its authority) always
run to completion, in that order, *before* any AI provider is invoked or any request is sent
to Jev — a missing executable for an action used later in the workflow (e.g. `codex` for
`review`) fails `run` immediately. `orchestrator doctor` (or `validate`) runs the same chain, but reports
every check instead of stopping at the first failure. With a real
Jev, `run` then asks Jev whether it serves `decision.model` before anything else; with
`on_failure: ask`, an unreachable Jev is only a warning there.

`execution.timeout` bounds the entire run, including the decision — not just workflow step
execution. Each provider/test child process runs in its own process group, so a timeout or
Ctrl-C kills the whole process tree it spawned, not just the direct child.

If the target repository has uncommitted changes when `run` starts, a workflow with
`implement` refuses to start (see [Security model](security.md#security-model)); any other workflow
prints a warning and continues. The orchestrator never stashes, resets, or otherwise touches
your working tree on your behalf.

### Reviewing a change (`orchestrator review`)

```
orchestrator review --base main                       # main...HEAD
orchestrator review --base v1.3.0 --head feature/x --mode auto
orchestrator review --base main --task "the new cache must not change the API"
orchestrator review --base main --jira PAY-12         # the ticket is the task
```

Reviews the change `merge-base(base, head)..head`, like a merge request, without implementing
anything: a run of `test` (your checks and `test.command`, sandboxed) and `review` in a detached
worktree at `head`, so your working tree may be dirty and is never touched. The verdict and
issues are printed and `report.md` is written; a failing verdict exits 6. Without `--task` or
`--jira`, the task is written from the commits' subjects.

### Revising a merge request (`orchestrator revise`)

```
orchestrator revise PAY-31 "Round half up, not to even"     # the ticket's latest merge request
orchestrator revise https://yourcompany.atlassian.net/browse/PAY-31 "…"   # the same, by the ticket's URL
orchestrator revise https://gitlab.example.com/acme/payments/billing/-/merge_requests/1294 "Keep VAT"
orchestrator revise 3f2a9c1e-… "Log the rounding mode"     # the merge request an earlier run opened
orchestrator revise fix/PAY-31-round - < requirement.txt    # a branch; - reads the requirement from stdin
```

Adds a requirement to work that already opened a merge request. Go finds the merge request and
its branch (a ticket's merge requests are its web links, which the GitLab integration adds; their
branch and state come from the GitLab API, read with a read-only token, `gitlab.api_token_env`).
An open merge request gets a new commit made in a worktree on a branch of the run's own, started
from your local copy of the merge request's branch (with your unpushed commits, if it is ahead);
the commit is then fast-forwarded into that branch (`git merge --ff-only` where you have it checked
out) and the branch is pushed without force, so the merge request updates itself; a merged or closed one gets a new branch from its target and a new merge request. The
review sees the whole merge request's diff, and the requirement's lines are its criteria. After
the push the ticket's description gets `Update <date>: <requirement>`. Run it in a checkout of the
merge request's project. See `MVP.md` §54.

### Resuming a run

```
orchestrator resume 3f2a9c1e             # the full run ID, or a unique prefix of ≥ 8 characters
orchestrator --mode auto resume 3f2a9c1e # unattended
```

The run ID is printed as `Run: <id>` when the run starts. Resume **never decides again**. It
reuses the run's decision and workflow and makes no Jev or decision-provider call. From the
run's history it works out where to continue: a failed step is retried, and after a failed
test it goes back to `implement` with the test output, as if the run had never stopped. Steps
that already succeeded are not paid for again. The current config applies from here on:
providers, models, timeouts, limits, test command.

Before asking anything it shows the previous attempt, every step so far, the working tree,
the next step and the remaining workflow. Without `--mode` you approve and pick a mode as for
`run`, and pressing Enter keeps the run's earlier mode. A run that was `auto` still asks, so an
unattended resume needs `--mode auto`.

A resume refuses, before anything runs:

- when a protected file, `.git/config` or a git hook differs from when the run started — for
  example after a step the guard stopped, or a crash mid-step. `.git` is compared before any
  `git status`. Revert those files to resume, or start a new run to keep them;
- when HEAD has moved since the run started, because review diffs against HEAD
  (`git reset --soft <head_ref>` brings it back with your changes kept);
- when a limit is already used up. Limits count the whole history, so raise the named key
  (`limits.max_fix_iterations`, `limits.max_steps`) first;
- when `run.json` or an artifact was edited, is missing or does not match (`corrupt`,
  exit 1), or when another orchestrator process is working on the run (`in_use`, exit 1).

Your own edits to other files between the stop and the resume are fine. They show up in the
working tree listing, and `review` sees them in the diff. A completed run is just reported
(with its answer, for a read-only workflow). Details: `MVP.md` §37 and `specs/resume/`.

### Tests that already fail

A workflow that implements and tests first runs `test.command` once, before any change
(`pre-run test` in the output). If the tests already fail, the run stops before `implement`
(exit 4) — otherwise `implement` would be sent to fix failures it did not cause:

```
tests fail before any change (pre-run test exited 1; output in .orchestrator/runs/<id>/logs/pre-run-test.stdout.log)
```

When the task *is* to make failing tests pass, say so for that run:

```bash
orchestrator run --allow-red-tests "fix the bug TestParseDate shows"
```

The run goes on, the first `implement` is shown what failed, and the run still succeeds only
if the test step ends green. A run stopped this way resumes once the tests pass
(`orchestrator resume <run-id>`). `test.baseline: off` skips the check for every run.

### Choosing the stages yourself

```
orchestrator run --stage review "review my change"
orchestrator run --stage testing --stage review "check the hand edit"
orchestrator run --stage investigation "investigate the cache"
orchestrator run --stage review --jira PMC-2789
```

Use it when you already know what you need: review code you changed by hand, just run the
tests, investigate without implementing. Names are `research`, `investigation`,
`development`, `testing`, `review`, plus the aliases `investigate`, `implement`, `test`. The
old names `analysis`, `analyze`, `planning` and `plan` are refused with a message pointing to
`specs/clarify/`.
Repeat `--stage` for several; one stage per flag. The order is always the fixed one, whatever
order you give them in, and the retry rules, permissions, test command and resume are the same
as for a decided run. `decision.json` records `source: manual`.

* A stage whose usual input you skipped (development without an investigation) prints a
  warning and still runs. Testing and review never warn.
* The clarity question is asked and, when the task is unclear, the clarify step runs before the
  stages (see [Clarifying an unclear task](#clarifying-an-unclear-task)); `decision.json` still
  records `source: manual`.
* `review` looks at your uncommitted changes against `HEAD`. With no changes it fails with
  `nothing to review` before calling the model.
* `development` still needs a clean worktree (or `security.require_clean_worktree: false`);
  without it a dirty tree only prints the usual warning.
* The config must still be valid and every executable it names present, including the
  decision provider's and the Jev key, even though they are not called.

## Limitations

This is an MVP, deliberately scoped down (see `MVP.md` for the full rationale). Notably absent:

- The AI steps run as local CLI subprocesses, or for claude and codex over their own HTTP APIs
  with `transport: api`; no other provider API, and OpenRouter or LiteLLM only as an endpoint
  behind `base_url`. The other HTTP integrations are the Jev decision API, which only returns
  probabilities, Jira, and GitLab's read-only API.
- No automatic model selection, routing, or fallback between providers — including between
  decision providers.
- Stages cannot yet be edited before a run (approve or cancel only); the decision thresholds
  are calibrated for Jev and shared with LLM decision providers.
- No parallel or multi-agent workflows — one task, one sequential workflow per run. The one
  exception is a story, which can run its ready tasks at once (`story.max_parallel`,
  `story run --parallel N`), each as its own run.
- No web UI, REST API, or IDE plugin — CLI only.
- No GitHub integration and no remote repository execution — a run operates on a local
  checkout. A GitLab merge request is opened by the push of the run's branch; the GitLab API
  client is read-only (`orchestrator revise` and the listener's Epic catalog). Jira is limited
  to reading one issue, the child issues of an approved story, the comment and transition
  after a merge request and, for `jira listen`, a JQL search, comments, transitions and an
  Epic's children with their "is blocked by" links: no other links, attachments or worklogs.
- No RAG, persistent conversational memory, or database — state is per-run JSON on disk.
- No custom/dynamically-defined action types or user-defined workflow language — the stage
  set, their order and the policy rules are fixed in Go code; only thresholds are configured.
