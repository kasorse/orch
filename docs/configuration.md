# Configuration

Run `orchestrator init` in the repository: it finds the stack at the root (`go.mod`,
`package.json`, `pyproject.toml`, `Cargo.toml`, `pom.xml`) and writes an `orchestrator.yaml` with its
test command, checks, sandbox binds and `worktree.setup`, which passes validation; then run
`orchestrator doctor`. Or copy `orchestrator.example.yaml` to `orchestrator.yaml` (the default
config path; override with `--config <path>`) and adjust it. Version 2 is required; a version 1 config (with
`classifier` and `actions.answer`) is rejected with a list of what changed.

```yaml
version: 2

decision:
  provider: jev              # jev | claude | codex | antigravity
  model: jev-1.13.0          # jev: a version, not an alias; CLI provider: its model
  timeout: 5s                # jev: one HTTP request; CLI provider: one call
  complexity:
    primary: choice          # choice | score - the question the policy decides on
    shadow: true             # also ask the other one, for comparison in the trace
  on_failure: ask            # ask: choose complexity and stages by hand; fail: stop
  jev:                       # read only when provider is jev
    base_url: https://api.typesafe.ai
    api_key_env: JEV_API_KEY
    max_retries: 1
    mock: false

translation:
  provider: claude
  model: haiku
  timeout: 60s

clarify:                     # required: a route, or `clarify: {enabled: false}` written out
  enabled: true              # false: no clarify step (the clarity question is still asked and recorded)
  provider: claude
  model: sonnet
  timeout: 120s
  docs: ["**/*.md"]          # globs over the files git lists; the deny list applies first
  max_bytes: 16384           # rules + excerpts sent with the task; 1024..131072
  max_rounds: 2              # additions the operator may make after a re-check; 0..5

policy:
  context_depth:
    project_threshold: 0.5
  clarify:
    threshold: 0.80          # P(clear) >= threshold -> the task is clear enough
  complexity:
    cuts: {medium: 1.24, complex: 1.48}
  stages:
    thresholds: {research: 0.81, development: 0.81}
    force:
      medium: [investigation, review]
      complex: [investigation, review]

context:
  max_files: 20
  max_bytes: 24576
  extra_deny: []

actions:
  research:    { provider: claude, model: sonnet }
  investigate: { provider: claude, model: sonnet }
  implement:   { provider: claude, model: opus }
  review:      { provider: claude, model: sonnet, timeout: 20m }

test:
  command: "go test ./..."
  sandbox: bwrap             # the default; none must be written out
  env_pass: []               # variables the tests need beyond the allowlist
  baseline: require_green    # run the tests before any change; off skips it

limits:
  max_steps: 12
  max_fix_iterations: 2
  stop_without_progress: true  # stop a fix loop that changes nothing or repeats a failure
  prompt:                    # optional bounds on repository data in prompts
    max_test_output_bytes: 32768
    max_diff_bytes: 262144
    diff_summarize: []

execution:
  timeout: 15m

security:
  require_clean_worktree: true
  protected_paths: [".claude/**", ".mcp.json", ".github/workflows/**", ".gitlab-ci.yml", ".envrc", ".vscode/**"]
  allow_unverified_cli: false
  secret_scan:
    mode: stop               # stop | warn | off
    allow_paths: []
```

- **`decision`** chooses who estimates the probabilities, like an action chooses its
  provider:
  - `jev` — the Jev HTTP API. The API key is read from the environment variable
    `api_key_env` names; a literal `api_key` in the file is a validation error.
    `max_retries` retries only 408/429/5xx/529, honouring `Retry-After`.
  - `jev` with `jev.mock: true` — an offline stand-in for Jev: no network, no key,
    deterministic answers from keywords in the request. Useful while you have no API
    access; a warning is printed and the trace marks the model as `mock:<model>`. The
    numbers are plausible, not calibrated.
  - `claude` / `codex` / `antigravity` (`agy`) — the same questions answered by that CLI (`claude`
    and `antigravity` pass the authority check; `codex` cannot run a tool-free call, see
    [Security model](security.md#security-model)).
  - The flow is the same for all of them. A failing provider never falls back to another:
    with `on_failure: ask` you choose the complexity and stages yourself (interactive runs
    only); with `fail` the run stops.
  - `complexity.primary` picks the question the policy decides on; with `shadow` on, the
    other one is asked too and only recorded, so the two can be compared.
- **`translation`** — a request that is mostly Russian is translated to English for the
  decision provider (the stages still get your original text). If translation fails, the
  original is sent and a warning is printed.
- **`clarify`** (required) routes the one call that makes an unclear task clear, see
  [Clarifying an unclear task](usage.md#clarifying-an-unclear-task). `enabled: false` turns the step
  off (the benchmark does); `provider`, `model`, `effort` and `timeout` route it like an
  action; `docs` (globs over the files git lists, default `["**/*.md"]`) and `max_bytes`
  (1024..131072, default 16384) bound the repository's rules and documentation excerpts it
  gets; `max_rounds` (0..5, default 2) is how many additions you may make after a re-check.
  The provider must be able to enforce authority `none`.
- **`policy`** turns probabilities into decisions (`specs/decision-shape/`, `specs/clarify/`):
  - `clarify.threshold` (in (0, 1], required): the task is clear enough when the decision
    provider's P(clear) is at or above it. 0.80 is not calibrated: `decisions calibrate`
    shows the distribution and how many runs stopped `task needs input`;
  - `project_threshold` for collecting project context;
  - `complexity.cuts` on size = P(medium) + 2·P(complex), from 0 to 2: size at or above
    `complex` is complex, at or above `medium` medium, else simple. The example's cuts are the
    50/35/15 quantiles of past decisions of one decision model on one repository's tasks;
    take yours from `decisions calibrate`;
  - `stages.thresholds` for the two stages the decision provider is asked about:
    development (are files changed; without it the run only answers) and research (is outside
    knowledge needed);
  - `stages.force`, the template: the stages on at each complexity. Testing always comes
    with development; without development, testing and review are off.

  If nothing qualifies, the workflow is `investigation`. The same values apply to every
  decision provider. `analysis` and `planning` are not stages any more: a config that still
  names them (a threshold, the template, `policy.explore`, `actions.analyze`, `actions.plan`)
  is refused with the replacement and a pointer to `specs/clarify/`.
- **`context`** bounds the project context sent to the decision provider; `extra_deny`
  adds glob patterns that are never read.
- Each entry under **`actions`** independently chooses a `provider` (`claude` | `codex` |
  `antigravity`) and a `model` string passed straight through to that provider's CLI — there's no
  automatic "best model" selection, fallback, or benchmarking. `timeout` optionally tightens
  that action's share of `execution.timeout`. A provider must be able to enforce the
  action's authority: Codex supports the `read` and `edit` workflow routes; its `none` and
  `web` routes remain unavailable. Antigravity (`agy`, MVP.md §56) supports every authority; it
  uses the CLI's own sign-in (`agy login`, there is no `providers.antigravity` section, and
  `GEMINI_API_KEY`, `GOOGLE_API_KEY` and `AGY_ADC_AUTH` never reach it, so a call is never billed
  to Google Cloud), reports
  no cost (so `limits.max_cost_usd` is refused with an antigravity route) but records tokens
  like the others, and takes no `extensions.user_settings` (agy cannot load your customizations
  without the repository's). Its `investigate`, `implement` and `review` calls get the root
  `AGENTS.md`, `GEMINI.md` and `CLAUDE.md` as agy rules, each cut at 24 KB by agy. It takes `extensions.mcp` stdio servers (`command`) on
  `investigate`, `implement` and `review`, and `actions.implement.verify`; a `url` server, or a
  server offered to `research`, on an antigravity action is refused. A signed-out call fails as
  `auth`, a quota refusal as `rate_limit`.
  `agy --version` must be inside `>=1.5.30 <1.6.0`. The old id `gemini` is refused with a
  pointer to it.
- `effort` (optional, wherever a route takes one: an action, a `by_complexity` entry, `clarify`)
  is one of `low`, `medium`, `high`, `xhigh`, `max`, for `claude`, `codex` and `antigravity`
  alike (`--effort` on agy).
- `test.command` runs via `sh -c` in the target repository (the one place a shell is used —
  it's trusted operator configuration, not user input). It runs under bubblewrap unless
  `test.sandbox: none` — see [Sandboxing the test step](security.md#sandboxing-the-test-step);
  `test.ro_binds` / `test.rw_binds` re-expose paths such as a module cache (read-only) and a
  build cache (writable). It inherits only an allowlist of your environment; `test.env_pass`
  adds names (never credentials). `test.baseline` (default `require_green`) runs the tests
  once before any change in a workflow that implements and tests, see
  [Tests that already fail](usage.md#tests-that-already-fail).
- `limits.max_steps` bounds total workflow steps; `limits.max_fix_iterations` bounds how many
  times a failing test or review can send the workflow back to `implement` — both exist purely
  to guarantee termination. `limits.stop_without_progress` (default `true`) ends a fix loop
  earlier when it goes nowhere: `implement` left the working tree as the previous implement
  did, the same tests fail the same way, or review repeats its blocking issues. The run is
  `stopped` with a `no progress: …` reason and exit code 4, and `orchestrator resume` goes back
  into `implement`; `false` spends every iteration as before. `limits.prompt` bounds what goes into a prompt: a failing test's
  output in the implement retry (keeping the failure lines) and the diff review sees (lock
  files as a stat line, the rest in full while it fits). Artifacts and logs keep everything.
- `execution.timeout` (Go duration syntax, e.g. `15m`) bounds the whole run, including the
  decision — except the time you spend on a manual choice.
- **`security`** never widens what a step may do. `protected_paths` is required: the whole
  list of patterns `implement` must not change (nothing is built in; `[]` protects nothing;
  copy the list above). A pattern matches at any depth, or only from the repository root with
  a leading `/` (`/.gitlab-ci.yml` leaves `examples/ci/.gitlab-ci.yml` alone).
  `require_clean_worktree` (default `true`) makes a workflow with `implement` refuse to start
  on a dirty worktree; `allow_unverified_cli` lets a
  run go on with a provider CLI outside the verified version range (warned and recorded);
  `secret_scan` decides what happens when a step adds what looks like a secret. See
  [Security model](security.md#security-model).
- **`jira`** (optional) is where `run --jira` reads a ticket from. It is validated whenever
  present, but its credential variables are needed only by `run --jira` (and checked by
  `validate`). See [Taking the task from a Jira ticket](jira.md#taking-the-task-from-a-jira-ticket).
- **`listener.slack`** (optional, for `orchestrator jira listen` only) makes Slack the listener's
  second source of tasks (MVP.md §51.20): `bot_token_env` and `app_token_env` name the variables
  holding the bot token (`xoxb-…`) and the app-level token (`xapp-…`, Socket Mode), env only (a
  literal `bot_token` or `app_token` is refused); `users` (required, 1..200 user IDs) may start a
  run and press a button; `mode` (required, no default) is `auto` (a message runs at once) or
  `approve` (the plan is posted with Run and Cancel, and only Run resumes it); `channels` maps a
  channel ID to a service, `services` a service not cloned yet to its project under
  `gitlab.allowed_groups`; `expire` (1h..7d, default 24h) is how long a plan or a question waits.
  The two variables are checked by `jira listen` and `doctor`, never reach a run's processes, and
  `doctor --network` calls `auth.test` with the bot token. The Slack app is
  `examples/slack-app-manifest.yaml`. Without the section the listener is unchanged. See
  [Tasks from Slack](jira.md#tasks-from-slack-listenerslack).

### Getting more from the same stages (opt-in)

Every stage already gets what the earlier ones found (the investigation's files and risks, its
acceptance criteria, the clarification agreed before the run, and on a retry the diff stat of what the run changed so far), and
review checks each acceptance criterion. The keys below are all optional and off unless
written; a run with none of them behaves as before, apart from those richer prompts and
`limits.stop_without_progress`:

```yaml
checks:                          # run in order before test.command; the first non-zero exit stops the step
  - {name: vet,  command: "go vet ./..."}
  - {name: lint, command: "golangci-lint run --new-from-rev=$ORCH_BASE_REF"}
test:
  command: 'go test ./... ${ORCH_TEST_FILTER:+-run "$ORCH_TEST_FILTER"}'
actions:
  implement:
    provider: claude
    model: sonnet
    effort: medium
    timeout: 30m                 # the verify calls run inside this step: raise its timeout
    verify: true                 # implement may run test.command and the checks (sandbox, guard)
    by_complexity:               # model and effort per decided complexity; --stage uses the base
      simple:  {model: haiku, effort: low}
      complex: {model: opus,  effort: high}
  review:
    provider: claude
    model: sonnet
    models: [opus]               # extra reviewers, one after the other; issues are merged
review:
  fix_medium: true               # a passing review with a medium issue sends implement back once
limits:
  verify: {max_calls_per_step: 8, call_timeout: 10m}
```

- **`checks`** are exit-code gates like the tests: build, vet, lint or a SAST scan, each run
  under the test sandbox, environment and guard, with `ORCH_BASE_REF` set to the commit the run
  started from. A failed check is named in the retry prompt, and the pre-run test runs them too.
  Checks only run in a workflow with a `testing` stage, which every workflow with development
  has.
- **`verify`** is described under [Verify](security.md#verify-let-implement-run-the-tests-opt-in); the
  `${ORCH_TEST_FILTER:+…}` in `test.command` lets the model run a subset of the tests, and a
  command that does not use it simply runs everything.
- **`by_complexity`** is a static table: Go reads the complexity the decision already made and
  picks the entry; nothing is chosen by a model, and the provider cannot be overridden. With
  **`escalate: true`** (implement only) a fix after a failed test or review runs on the entry
  one level up (simple → medium → complex), recorded as `model_source: escalated.<level>`. An
  entry can name its own fix route, `complex: {model: sonnet, effort: high, escalate: {model:
  opus}}`, which wins for its level (complex included), needs no `escalate: true` and is
  recorded as `model_source: by_complexity.<level>.escalate`.
- **`review.fix_medium`** and **`actions.review.models`** make review stricter; the second
  costs one more call per extra model.
- Nothing here changes what decides success: the `test` step's exit code and, for review,
  `ReviewResult.Decide`. Details: `MVP.md` §44 and `specs/quality/`.

## Governance

Controls for teams (`MVP.md` §45, design record in `specs/governance/`). All of it is
optional and commented out in `orchestrator.example.yaml`; the org file has its own example,
`org.example.yaml`.

- **Path rules.** `policy.paths` asks for more care where a change lands, for example
  `match: "migrations/**"`, `require_stages: [review, testing]`, `approval: manual`. They are
  checked after each implement on the files git says the run changed, never on a model's list.
  If the workflow lacks a required stage, the step fails (a new run with `--stage` adds it);
  the workflow is never rebuilt mid-run. `approval: manual` keeps `auto_commit` from
  committing and adds the rule to the commit question; `outcome.approval_required` in
  `run.json` tells a CI job. To forbid a path outright use `security.protected_paths`.
- **Budget.** `limits.max_cost_usd` stops a run before the next step once its steps have cost
  that much (status `stopped`, exit code 4); a resume counts what was spent and continues once
  you raise it. A step can overshoot by its own cost; the decision phase is not counted, except
the clarify call and its re-checks.
  Only providers that report a call's cost (claude) can be routed with a budget, or validation
  refuses it.
- **Org layer.** `/etc/orchestrator/org.yaml` (or the file `ORCHESTRATOR_ORG_CONFIG` names,
  only when the `/etc` one does not exist) sets floors, ceilings and additions that a
  repository's `orchestrator.yaml` can only tighten, plus an `allowed_models` list. A weaker
  repository setting or an unreadable org file is a config error before any call; `run.json`
  records the file's path and sha256.
- **Calibration.** `orchestrator decisions calibrate` proposes `testing` and `review`
  thresholds from your history (see [Usage](usage.md#usage)). It never writes config. The opt-in
  `policy.explore` (`band`, `rate`) turns a stage on in a share of runs just below its
  threshold, so lowering a threshold has data behind it; it never turns a stage off.

On a developer's own machine these rules hold only while the developer cooperates: they own
the machine and the files, and root can delete the org file. They are a real boundary where
the operator controls the machine, such as CI or a managed host.

## Running claude on an API key

Every `claude` call (steps, translation, an LLM decision provider) uses one credential per
process: `api` (a Claude Console API key, billed per token) or `login` (whatever the CLI is
logged in with: a claude.ai subscription, `CLAUDE_CODE_OAUTH_TOKEN`, a cloud provider). The
mode comes from `--claude-auth auto|api|login`, then `providers.claude.auth`, then `auto`
(the key variable is set → `api`, otherwise `login`).

```bash
export ANTHROPIC_API_KEY=...             # the key goes in the environment, never in the config
orchestrator --claude-auth api run "<task>"
orchestrator --claude-auth login run "<task>"   # ignore the key, use the CLI's own login
orchestrator --claude-auth api resume <run-id>  # finish a run that hit the subscription limit
```

```yaml
providers:
  claude:
    auth: auto                      # auto | api | login
    api_key_env: ANTHROPIC_API_KEY  # name of the variable that holds the key
```

- The console prints the resolved mode (`claude auth: api key (ANTHROPIC_API_KEY, auto)`), and
  so does `validate`; `run.json` records it, and `summary.md` shows it. `api` with no usable
  key is a config error before any call.
- In `api` the orchestrator sets the key and removes the variables that would outrank it
  (`ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_USE_BEDROCK`/`_VERTEX`/`_FOUNDRY`,
  `CLAUDE_CODE_OAUTH_TOKEN`). After each call it checks the `apiKeySource` the CLI reported; if
  the CLI did not use the key, or the call fails on authentication or billing, the run stops
  (exit 2) and never falls back to another mode. A key from `claude setup-token`
  (`sk-ant-oat…`) belongs in `CLAUDE_CODE_OAUTH_TOKEN` with `--claude-auth login`.
- A literal `api_key` in the config is rejected. `resume` decides the mode again from its own
  flag and environment. Details: MVP.md §46.
- If the key goes to a gateway that serves other model names than your login, put the
  gateway's variables in `providers.claude.api_env` instead of exporting them. They are set
  for claude in `api` and removed in `login`, so the same config works in both modes and a
  shell export cannot pull a subscription call onto the gateway:

  ```yaml
  providers:
    claude:
      api_env:
        ANTHROPIC_BASE_URL: https://ai-gateway.example.internal
        AWS_PROFILE: claude-bedrock
        ANTHROPIC_DEFAULT_OPUS_MODEL: bedrock/eu.anthropic.claude-opus-5-5
  ```

  Routes keep `opus`/`sonnet`. The console prints `claude env (api): …` with the gateway's host
  and no other value, and `summary.md` adds `, env: N variables`. No secret goes there:
  credential names, a URL with a user or password, and values that look like a secret are
  config errors. Only claude gets these variables; the test command does not.

## Running Codex on a subscription or API key

Codex uses `codex exec` with the same `auto`, `api` and `login` choice. In API mode the
configured key is passed to the child as `CODEX_API_KEY`; login mode uses the Codex CLI's
saved ChatGPT login.

```bash
export OPENAI_API_KEY=...
orchestrator --codex-auth api run "<task>"
orchestrator --codex-auth login run "<task>"
```

```yaml
providers:
  codex:
    auth: auto
    api_key_env: OPENAI_API_KEY
```

`--codex-auth` overrides `providers.codex.auth`. The key is read from the environment,
never from YAML or argv, and the resolved mode is recorded without the key. Codex read and
edit actions use its `read-only` and `workspace-write` sandboxes. To call the Responses API
directly instead, see the next section.
