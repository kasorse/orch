# Onboarding: `doctor`, `init` and the user documentation

TODO.md phase 6, items P2, P1 and P5 (also R11). Today a new user builds the binary, copies a
330-line `orchestrator.example.yaml`, and learns what is wrong with the host one `validate` at a
time: `validate` stops at the first failure. The README is 100 KB and mixes the quickstart with
the reference. This spec adds a command that reports everything at once, one that writes a
working config for the repository at hand, and a one-page README over a `docs/` folder.

## 0. The owner's decisions (2026-12-03)

| | decision |
|---|---|
| D1 | This spec covers P2 (`doctor`), P1 (`init`) and P5 (docs). P3 (policy presets) waits for R6/Q8, which may simplify the thresholds the presets would expand into. P4 (macOS sandbox), P9 (releases) and P10 (name, license) are not done now. |
| D2 | `validate` becomes `doctor`: it no longer stops at the first failure. The command is `doctor`; `validate` stays a synonym running the same code (story run, `examples/ci`, the Dockerfile and the tests call it). |
| D3 | With several failures the exit code is the first failure's, as it is today for one. A warning never changes the exit code. |
| D4 | Jira (`GET /myself`) and GitLab (the token's record) are reached only with `doctor --network`. The Jev model check stays as it is (it is already a network call of `validate`). |
| D5 | `init` asks nothing: it writes the file, with a comment saying where each guessed value came from, and prints what to check. An existing file is refused. `--stdout` prints instead of writing. |
| D6 | Several stacks at the root: their test commands are joined with `&&`, their builds and linters become `checks:`. No stack found: `init` refuses and asks for `--test-command`. |
| D7 | `init` writes one file, its config. It does not touch `.gitignore`; `doctor` warns when `.orchestrator/` is not ignored. |
| D8 | `docs/`: the README's sections move into `docs/` nearly unchanged, the README becomes a one-page quickstart linking to them, and `docs/security.md` is written anew as the threat model. |
| D9 | `init` writes the policy's raw thresholds (the values of `orchestrator.example.yaml`); a preset replaces them when P3 is done. |

## 1. `orchestrator doctor`

```
orchestrator [--config path] [--claude-auth …] [--codex-auth …] doctor [--network]
orchestrator … validate [--network]          # the same command
```

### 1.1 The checks

One line per check, in this order. A check whose prerequisite failed is `skip` and names it.

| # | name | what | needs | result |
|---|---|---|---|---|
| 1 | `git` | `git --version`; the working directory is inside a repository | — | fail without git; warn outside a repository |
| 2 | `config` | `config.LoadLayered` (org layer included) and `config.Validate` | — | fail; a missing file says `run orchestrator init` |
| 3 | `dependencies` | `config.ValidateDependencies` (executables, keys, Jira/GitLab variables, budget) | 2 | fail |
| 4 | `claude auth` (and `codex auth` when routed) | `ResolveClaudeAuth`/`applyClaudeAuth`, the same for codex; the mode line printed today | 2 | fail |
| 5 | `sandbox` | `testexec.Probe` when `test.sandbox: bwrap` | 2 | fail; `sandbox: none` is warn ("tests reach the network and $HOME") |
| 6 | `authorities` | `config.ValidateAuthorities` | 2 | fail |
| 7 | `provider CLIs` | `checkProviderCLIs`: one line per routed CLI with its version and range | 4 | fail; outside the range with `allow_unverified_cli` is warn |
| 8 | `delivery` | `checkValidateDelivery` | 1, 2 | fail |
| 9 | `jev model` | `checkJevModel`, as today | 2 | fail; `on_failure: ask` unreachable is warn, as today |
| 10 | `runs ignored` | `git check-ignore -q .orchestrator/runs` | 1 | warn when not ignored |
| 11 | `jira` | `--network` and a `jira:` section: `Myself` | 3 | fail |
| 12 | `gitlab` | `--network` and `gitlab.api_token_env`: `TokenSelf`, active and not revoked | 3 | fail |

The order of 2–7 is the order of today's chain, and credential scrubbing
(`execution.ScrubCredentials`, `AllowTestEnv`) and `registerAPIClients` happen at the same points:
no process the doctor starts inherits a credential the config names.

### 1.2 One chain, two modes

`run`, `resume`, `review`, `revise`, `story`, `jira listen` keep the fail-fast chain of MVP.md §7
exactly: the first failure returns, nothing after it runs. The doctor runs the **same code** with
the other mode: a failure is recorded, the checks that need it are skipped, the rest go on.
`loadAndValidateConfig` becomes a list of named steps with their prerequisites, walked by one
function that either stops at the first failure or records and continues. Two copies of the order
would drift; a test asserts that the run mode stops at the first failing step and calls nothing
after it.

### 1.3 Output

```
ok    git            git 2.43.0, repository /home/me/svc
ok    config         orchestrator.yaml (no org layer)
fail  dependencies   executable "codex" (actions.review) was not found in $PATH
                     → install it, or route actions.review to claude
ok    claude auth    login (the CLI's own login), decided by: auto, no ANTHROPIC_API_KEY
fail  sandbox        bubblewrap cannot create a sandbox on this host: …
                     → /etc/apparmor.d/bwrap profile (docs/security.md#sandbox), or test.sandbox: none
skip  authorities    needs: dependencies
…
2 failed, 1 warning
```

The failure text is the error's own message, unchanged (the remedies most errors carry today
stay where they are); the `→` line is added only where today's message has no remedy. Every
line goes to stdout; nothing is printed that the current `validate` hides (no key, no value of a
credential).

### 1.4 What does not change

`story run` checks each service with `validate` and reads only the exit code: non-zero on any
failure, as today. `--story-no-push` keeps its meaning. `examples/ci` keeps `validate`.

## 2. `orchestrator init`

```
orchestrator [--config path] init [--test-command "<cmd>"] [--stdout]
```

Writes `orchestrator.yaml` (or `--config`) in the working directory. An existing file is refused
(exit 2) and nothing is written. No model call, no network, no process but reading files (the
stack is found from files; no `go env`, no `npm`).

### 2.1 What is detected (root files only, no recursion)

| file | test | checks | sandbox binds (only those that exist) | `worktree.setup` |
|---|---|---|---|---|
| `go.mod` | `go test ./...` | build `go build ./...`, vet `go vet ./...` | ro `$GOMODCACHE` else `$GOPATH/pkg/mod` else `~/go/pkg/mod`; rw `~/.cache/go-build` | — |
| `package.json` (pm from the lockfile: `pnpm-lock.yaml` pnpm, `yarn.lock` yarn, `bun.lock[b]` bun, else npm) | `<pm> test` if `scripts.test` exists | the scripts `build`, `lint`, `typecheck` that exist, `<pm> run <name>` | — | `npm ci` / `pnpm install --frozen-lockfile` / `yarn install --frozen-lockfile` / `bun install --frozen-lockfile` |
| `pyproject.toml` (`uv.lock` uv, `poetry.lock` poetry, else plain) | `uv run pytest` / `poetry run pytest` / `python -m pytest` | — | — | `uv sync` / `poetry install` / — |
| `Cargo.toml` | `cargo test` | build `cargo build` | ro `~/.cargo/registry` | — |
| `pom.xml` (`mvnw` if present) | `./mvnw -B test` / `mvn -B test` | — | ro `~/.m2/repository` | — |

A `package.json` without `scripts.test` contributes no test command. Several stacks: the test
commands are joined with ` && ` in the table's order, a check is named `<stack>-<name>` (`go-build`,
`node-lint`), setups are joined with ` && `. No test command found and no `--test-command`: refuse,
naming the files looked for. `--test-command` replaces the detected command; the checks stay.

### 2.2 What is written

Every key `config.Validate` requires (it has no defaults: `decision`, `translation`, `clarify`,
`policy`, `context`, `actions`, `limits`, `execution`, `security`), with the values of
`orchestrator.example.yaml` except:

- `decision.provider: claude`, `decision.model: sonnet` (no Jev, no key);
- `test.sandbox: bwrap` on Linux, `none` on other systems with a comment naming the risk;
- `security.protected_paths`: the example's list (`.claude/**`, `.mcp.json`,
  `.github/workflows/**`, `.gitlab-ci.yml`, `.envrc`, `.vscode/**`) always, whether the files
  exist or not: creating one is what the guard must catch;
- the detected `test`, `checks`, binds and `worktree.setup`.

A header comment names the version of `init`, the date and the files the stack was found from;
each detected value carries `# from go.mod` (or the lockfile). Comments are short: the reference
is `orchestrator.example.yaml` and `docs/configuration.md`, which the header names.

After writing, `init` prints the detected stacks, the values to check (the test command, the
binds) and the next step: `orchestrator doctor`. It does not run `doctor`.

### 2.3 Tests

For each row of §2.1, a combination of two stacks, and `--test-command` with no stack: the output
passes `config.Load` and `config.Validate`. The existing file is never overwritten. The renderer
is pure (a fixed home, environment and OS in, bytes out) and has a golden file per case.

## 3. Documentation

- `README.md`: one page. What it is (three lines), install (`go install
  github.com/kasorse/orch/cmd/orchestrator@latest`, prerequisites: git, the claude CLI, bwrap on
  Linux), `init`, `doctor`, the first `run`, where the run's files are, links to `docs/`.
- `docs/`: the README's sections moved nearly unchanged, one file per subject: `configuration.md`,
  `security.md`, `usage.md` (run, modes, stage select, resume, review, revise), `delivery.md`,
  `jira.md` (`run --jira`, story, listener), `ci.md`, `api-transport.md`, `artifacts.md` (run
  artifacts, reading a failure), `testing.md` (developing the orchestrator). Links inside the moved
  text are fixed; `orchestrator.example.yaml`, MVP.md, CLAUDE.md and the specs that link to a
  README anchor are updated.
- `docs/security.md`, written anew: what is protected (the operator's tree, secrets, the
  repository's code-execution paths, credentials), from whom (a model's output, a repository's
  content, a ticket's text, a reviewer's comment), the guarantees with the mechanism behind each
  (authority per step, no shell, the guard, the sandbox, the secret scan, the deny list, prompts on
  stdin, fencing), and what is **not** guaranteed (`test.sandbox: none`, the operator's own
  config, a provider's own behaviour, network reach of the clarify/decision calls, prompt
  injection that stays inside the authority). Each guarantee links to its MVP.md section and its
  live check, where one exists.
- MVP.md and `specs/` stay internal; the README says so in one line.

## 4. Out of scope

Policy presets (P3, after R6); a macOS sandbox (P4); releases, Homebrew, signatures (P9); name
and license (P10); `doctor --output json`; `doctor --fix`; `init` for Gradle, .NET, PHP or a
monorepo's subdirectories; an interactive `init`; editing `.gitignore`; translating the docs.

## 5. Risks

- Refactoring the fail-fast chain is the one change here that can weaken an invariant: a check
  that moves after a process start, or a credential not scrubbed before the probe. §1.2's test and
  the existing scenarios (14, 21, 24, org config) are the guard.
- The detected binds are guesses about the host; a wrong one fails the sandbox at the first test,
  which `doctor` does not run. `init` prints them for that reason.
- Moving the README breaks external links to its anchors; GitHub keeps no redirects.
