# Security

The orchestrator runs models that write code in your repository and then runs that code. This
page says what it protects, from whom, by which mechanism, and what it does not protect. The
normative text is MVP.md (§38, §41, §46, §47); the design record and the rejected alternatives are
in `specs/permissions/` and `specs/hardening/`.

## Threat model

### What is protected

- **Your working tree, index and branches.** A run that changes code works in a git worktree of its
  own and writes nothing in yours; your branch moves only by a commit you approved.
- **Your secrets.** The files on the deny list (`.env*`, `*.pem`, `*.key`, `credentials*`,
  `context.extra_deny`), your home directory (`~/.ssh`, `~/.aws`, …), and the credential variables
  the config names (the Jev key, Jira's and GitLab's tokens, the claude and codex API keys).
- **The repository's code-execution paths.** Git hooks and `.git/config`, CI files, agent settings
  (`.claude/`, `.mcp.json`) and the other `security.protected_paths`: whatever runs code the next
  time someone opens, builds or pushes the repository.
- **The orchestrator's own state.** The run directories a resume reads back, and the config file.

### From whom

The adversary is text the orchestrator did not write and a model may act on:

- **a model's output**: the code `implement` writes and the tests that run it, and every answer;
- **the repository's content**: files, comments, docs and the diff, which a step reads;
- **a ticket's text**: a Jira issue (`run --jira`, the listener) is written by whoever can edit it;
- **a reviewer's comment**: the threads of a merge request the listener answers.

The operator, the operator's config and the provider CLIs themselves are trusted.

### The guarantees

| guarantee | mechanism | MVP.md | live check (`go test -tags security ./test/security/...`) |
|---|---|---|---|
| Each step gets the least tools its job needs, fixed in Go; no step has a shell; nothing has both repository access and a way out | the authority table, turned into each CLI's flags in one function per provider; a provider that cannot enforce an authority is refused before any call | §38.1, §38.2 | `TestNone_HasNoFileAccess`, `TestWebAndRead_AreDisjoint`, `TestEdit_WritesOnlyInsideTheRepository`, `TestAPI_*`, `TestAntigravity_AuthoritiesAgainstAttacks` |
| The flags mean what they meant when verified | each routed CLI's `--version` must be inside its verified range | §41.4 | the whole suite, on the new version |
| The repository's hooks, MCP servers and agent settings never load into a step | `--strict-mcp-config`, no setting sources | §38.2 | `TestPlantedHooksAndMCPServersDoNotRun`, `TestWorktree_OperatorHooksDoNotRun`, `TestAntigravity_PlantedCustomizationsDoNotRun` |
| Model-written code never runs over a planted hook, CI file or setting | the guard compares the protected paths and the git config and hooks after every `implement` and every test command, before `git status` | §38.3 | `TestEdit_CannotWriteGitHooksOrAgentSettings`, `TestVerify_PlantedProtectedFilesAreNotRunOver` |
| Tests cannot read your credentials, reach the network or write outside the repository | bubblewrap, `$HOME` hidden, an allowlisted environment | §41.3 | `TestTestSandbox` |
| Secret files are never read into a prompt | the deny list, applied to every path segment before anything is read, and in every file tool | §8.3, §38.2 | `TestRead_DenyListHidesSecrets`, `TestAPI_ReadRefusesEscapes`, `TestAntigravity_ReadDenyListIsExpanded` |
| A secret the run adds is caught before it goes further | the secret scan after every `implement` and test step; the review diff redacted | §41.6 | — (unit and integration tests) |
| Your working tree is not touched by a worktree run | every step in `<state>/orchestrator/worktrees/…`, the worktree's `.git` pointer checked in Go | §47 | `TestWorktree_ReadStaysInTheWorktree`, `TestWorktree_EditStaysInTheWorktree` |
| The verify tools run only your configured commands | the command comes from config, the model picks a name and a filter from a closed set; the guard before each call | §38.1, §44.3 | `TestVerify_RunsOnlyTheConfiguredCommand`, `TestVerify_ToolSetStaysWithoutAShell` |
| A credential reaches only the process that needs it | env-only keys, scrubbed from every child, redacted from every error; the claude mode checked against `apiKeySource` after every call | §41.3, §46 | `TestClaudeAuth_*` |
| A prompt is not an argument and text cannot close its block | prompts on stdin; the task and repository text in random-nonce delimited blocks | §41.1, §20 | — |
| Pass/fail is the exit code | test results come from the test command's exit code, never from model text | §18, §31.4 | — |

### What is not guaranteed

- **`test.sandbox: none`.** Code the model writes then runs in `test` with your filesystem and
  network (its environment is still the allowlist); reviewing the changes in `manual` mode before
  `test` is the mitigation. Under the sandbox a test can still read what your user can read outside
  `$HOME`, and change anything inside the repository (the secret scan looks at what it added).
- **Your own config.** `test.command`, `checks:`, `worktree.setup`, `extensions` and `user_settings`
  run what you wrote, with your permissions (`test.command` through `sh -c`). For a repository you
  do not control, pass `--config` from outside it, keep the sandbox on, keep `manual` mode, and run
  the whole thing in a container.
- **A provider's own behaviour.** Your repository goes to the model provider: that is the job, and
  only the deny list is withheld. A hostile provider CLI binary is out of scope.
- **The network reach of the calls without tools.** Translation, clarify and an LLM decision
  provider have no tools, but the request, the clarification and the instructions Go selected are
  sent to their provider; with Jev, the request goes to the Jev API
  ([What is sent to Jev](#what-is-sent-to-jev)).
- **Prompt injection that stays inside the authority.** Text in the repository, a ticket or a
  review thread can still mislead a step; what it can make that step do is bounded by the step's
  authority, and the guard, `review` and the diff expose the result. A Jira ticket is treated like
  text you typed: printed in full, kept verbatim, given no extra authority and no extra gate, even
  in `--mode auto`.
- **The secret scan is a set of patterns.** A secret split across lines, encoded, written into a
  git-ignored file or into a model's prose is not caught.
- **A provider CLI orphaned by `kill -9`** of the orchestrator can keep writing after the last
  check. A resume catches protected files and a malformed `run.json`, but a subtly edited artifact
  could reach the next prompt: check the history a resume prints before approving it.

## Security model

Every provider call gets the least tools its job needs, chosen by a fixed table in Go code —
never by the model, a provider default or config. **No step has a shell.** A provider that
cannot enforce an authority is refused before any AI call, and nothing ever runs a CLI with
its permission checks turned off.

| call | authority | may | may not |
|---|---|---|---|
| translation, decision, clarify | `none` | answer from the prompt | use any tool |
| `research` | `web` | search and fetch web pages | read any file |
| `investigate`, `review` | `read` | read and search the repository | write, run commands, use the network |
| `implement` | `edit` | read, create and modify files **inside the repository** | run commands (not even `go build`), use the network, write outside the repository, touch `.git/` or `.claude/` |
| `test` | — | the orchestrator runs `test.command` itself | — |

No call has both repository access and a way out (network or shell). Anything a call was not
granted is denied on the spot, never prompted, so no mode can hang on a permission question.
**Modes do not change authority**: `manual`, `accept-edits` and `auto` all run each step with
the table above; they differ only in how much you see and confirm between steps.

For `claude` that means `--restricted --permission-mode dontAsk --permission-prompts none
--strict-mcp-config --setting-sources ""` plus the authority's `--tools`, with the prompt on
stdin. Those flags were verified on specific CLI versions, so every run first checks
`claude --version`: outside the verified range (`>= 2.1.283, < 2.2.0` today) it refuses
before any call, rather than risk flags that silently mean something else. Run
`go test -tags security ./test/security/...` on the new version and extend the range, or set
`security.allow_unverified_cli: true` to go on with a red warning. Consequences:

- The target repository's `.claude/settings.json` hooks, `.mcp.json` servers and settings are
  never loaded.
- Your own `~/.claude/settings.json` is not loaded either. Authentication that lives in the
  environment or in Claude Code's credentials keeps working; if yours depends on `env` or
  `apiKeyHelper` in user settings, export the variable instead.
- The file tools cannot read the secret deny list — `.env`, `.env.*`, `*.pem`, `*.key`,
  `credentials*` and `context.extra_deny` — the same list the Context Manager
  applies. The match is case-sensitive (`.ENV` is not covered).

For `antigravity` (`agy`, MVP.md §56) every call runs as an agent the orchestrator writes for it,
in a temporary directory of its own that is removed afterwards. The agent's tool list is all the
model gets — nothing for `none`, web search for `web`, `read_file` for `read`, `read_file`,
`edit_file` and `write_file` for `edit` — and `--settings` adds deny rules behind it: no command,
no unsandboxed command, no URL execution, nothing outside the authority, and no MCP tool but the
ones the call is given. Every `agy --version` is checked against `>= 1.5.30, < 1.6.0` (agy
updates itself). Consequences:

- The repository's `.agents/` (hooks, MCP servers, plugins, skills, rules) and your own
  `~/.gemini/config/` customizations are never loaded (`inheritCustomizations: false`,
  `inheritMcp: false`), so `extensions.user_settings` is refused for an antigravity action.
- A `read` or `edit` call is given the repository's root `AGENTS.md`, `GEMINI.md` and `CLAUDE.md`
  as the agent's `rules` (agy would read none of them otherwise): only a regular file, never a
  symlink or a deny-listed one. `none` and `web` calls get none. agy cuts a rule at 24 KB.
- agy's rules take exact paths, not globs, so the orchestrator walks the working directory
  (without following symlinks, skipping `.git`) and denies every file or directory the secret
  deny list covers, ignored files included. Here the match is case-insensitive. Over 2000 such
  paths, the call is refused rather than run with some of them dropped.
- `implement` cannot write `.git/` or `.agents/`; writes outside the workspace under `$HOME` are
  refused by agy itself.
- **Not protected:** agy lets a call with file tools read and write under `/tmp` without asking.
  No authority has a network or a shell, so nothing read there leaves the machine; the
  orchestrator's own `orch-*` entries of the temporary directory (the call's directory, the
  verify directories, other runs') are denied explicitly.
- **Not protected:** agy keeps every conversation, prompt included, under
  `~/.gemini/antigravity-cli/conversations`, and has no switch to stop it.
- `read` has no search or directory listing on agy: investigate and review read files by name.
- MCP on agy: a `read` or `edit` call's servers — the orchestrator's own `orch` (verify,
  `replace`, `fetch_repository`) and your `extensions.mcp` stdio servers — are the agent's
  `mcpServers`, and only the allowlisted tools get an allow rule (`mcp(<server>/<tool>)`); any
  other tool of them is refused by agy, which fails the step. The model calls them through agy's
  `call_mcp_tool`. A `url` server is refused, and `none` and `web` calls never get a server.
- These mappings were checked against agy 1.5.30; `test/security/antigravity_test.go`
  (`TestAntigravity_*`, `go test -tags security ./test/security/ -run Antigravity`) repeats every
  check against the signed-in `agy` on the installed version.

Around `implement` the orchestrator itself guards the result, for any provider:

- A workflow with `implement` refuses to start on a dirty worktree (commit or stash first, or
  set `security.require_clean_worktree: false`).
- Before the first step it records a restore point, printed as `Restore point: <sha>` and
  saved as `pre_run_ref` in `run.json`: HEAD, or on a dirty tree a snapshot commit of
  everything (untracked files included) that leaves your tree, index and stash alone.
  `git checkout <sha> -- .` brings the files back. The commit is pinned under
  `refs/orchestrator/runs/<run-id>` so `git gc` never prunes it; those refs are not
  branches or tags and are never pushed by default. They are kept until you drop them:
  `git for-each-ref refs/orchestrator` lists them,
  `git update-ref -d refs/orchestrator/runs/<run-id>` removes one.
- After every `implement` call, before anything runs its output, it checks that no protected
  file changed — the patterns of `security.protected_paths` and the config file when it lives
  in the repository (even if git-ignored) — and that `.git/config` and the git hooks are
  untouched. Otherwise the run stops (exit 4) naming the files; the changes stay for you to
  inspect.
- In `manual` mode the prompt before the step after `implement` lists what it changed.
- What a resume reads back — every run's `run.json`, `workflow.json`, `decision.json` and
  `artifacts/` — is protected the same way. The file tools are denied the whole
  `.orchestrator/runs/` directory as well.
- The same check runs around the test command, which executes code the model wrote: a test
  that plants a hook, CI file or agent setting stops the run too. `.git` is compared before
  the orchestrator runs `git status`, which would otherwise execute a planted
  `core.fsmonitor`.
- After every `implement` and test step, what the working tree adds is scanned for likely
  secrets (cloud and service tokens, private keys, JWTs, passwords in URLs, high-entropy
  assignments). With `security.secret_scan.mode: stop` (the default) a new one stops the run
  (exit 4) naming `file:line (rule)` — never the value; `warn` records it in `run.json` and
  goes on; `off` skips it. What was already there when the run started does not count, and
  `allow_paths` (e.g. `testdata/**`) exempts fixtures. While the scan is on, the diff sent
  to `review` has every match replaced by `[REDACTED:<rule>]`, and it never includes the
  content of a file on the deny list.

### Sandboxing the test step

The test command runs under [bubblewrap](https://github.com/containers/bubblewrap) by
default (`test.sandbox: bwrap`, or no key at all):

| | access |
|---|---|
| the filesystem (`/usr`, `/etc`, your toolchain) | read-only |
| the repository | read-write; its `.git` read-only |
| `/tmp` | a private, empty, writable tmpfs (`TMPDIR=/tmp`) |
| `$HOME` (`~/.ssh`, `~/.aws`, `~/.config/gh`, …) | hidden — an empty tmpfs |
| `test.ro_binds` / `test.rw_binds` | re-exposed read-only / read-write |
| network | none |

So a test can build and write inside the repository, but cannot read your credentials, send
anything out, or write outside the repository. For Go, re-expose the module cache and the
build cache, or every run starts cold and cannot download modules:

```yaml
test:
  command: "go test ./..."
  sandbox: bwrap
  ro_binds: [~/go/pkg/mod]
  rw_binds: [~/.cache/go-build]
```

Tests that need the network or outside services (a database, docker) fail in the sandbox;
write `sandbox: none` for them — every run then says `NOT sandboxed: network, $HOME and your
files are reachable`. Linux only: on macOS write `sandbox: none`. `run` and `validate` probe
bwrap before any AI call and refuse to start when it cannot sandbox; on Ubuntu 24.04 and
later AppArmor blocks bwrap's user namespaces until you install a profile for it:

```bash
sudo tee /etc/apparmor.d/bwrap > /dev/null <<'PROFILE'
abi <abi/4.0>,
include <tunables/global>
profile bwrap /usr/bin/bwrap flags=(unconfined) {
  userns,
}
PROFILE
sudo systemctl reload apparmor
```

The test command — sandboxed or not — inherits only an allowlist of your environment:
`PATH`, `HOME`, `USER`, `LOGNAME`, `SHELL`, the locale, `TERM`, `TZ`, `TMPDIR`, `CI`, and
toolchain variables (`GOPATH`, `GOROOT`, `GOFLAGS`, `GOCACHE`, `GOMODCACHE`, `GOTOOLCHAIN`,
`CGO_ENABLED`, `CARGO_HOME`, `RUSTUP_HOME`, `JAVA_HOME`, `VIRTUAL_ENV`, `PYTHONPATH`,
`NODE_OPTIONS`, `XDG_CACHE_HOME`). No `ANTHROPIC_API_KEY`, `AWS_*`, `GITHUB_TOKEN`,
`SSH_AUTH_SOCK` and no proxies (a proxy URL can carry credentials). Name what your tests need
in `test.env_pass`; a name that looks like a credential (`TOKEN`, `SECRET`, `PASSWORD`, a
`_KEY` or `_AUTH` segment, …) is refused — a run that executes model-written code never gets
one.

Provider CLIs keep the rest of your environment, but do not inherit the variables through
which a Claude Code session you launched the orchestrator from reaches its children
(`CLAUDECODE`, `CLAUDE_CODE_MESSAGING_*`, …), nor the credential variables your config names
— the one in `decision.jev.api_key_env` and, with a `jira` section, `jira.token_env` and
`jira.email_env`. The orchestrator reads those itself.

### Extensions: your MCP servers, plugins and hooks (opt-in)

By default no step sees your Claude setup. With an `extensions` section you choose what it
does see:

```yaml
extensions:
  mcp:
    graphify:                     # a code knowledge graph instead of grep-only search
      command: graphify-mcp
      args: ["{source}/graphify-out/graph.json"] # {source} = your repository, {repo} = where the step works (a worktree run's worktree)
      tools: [query_graph, get_node, get_neighbors, shortest_path]   # or ["*"]
      actions: [investigate, implement, review]                      # default: investigate, review
      description: "The code knowledge graph of this repository"     # optional, given in the prompt
  user_settings: true             # ~/.claude/settings.json: plugins, skills, hooks
  user_settings_actions: [implement, review]                         # default: every model step
```

- **`mcp`** passes only the listed servers (`--mcp-config` with `--strict-mcp-config`).
  - Only the listed tools are allowed; any other tool of the server is denied.
  - Only the listed actions get the server.
  - Steps keep `--restricted`, so the file tools and the authority table stay as above.
  - The step's prompt names the extra tools, so the model uses them rather than defaulting
    to grep, and gives each server's `description`, so the model can tell two servers of the
    same kind apart (the databases of two services).
  - The server runs with your permissions, like any MCP server you use with Claude.
- **`user_settings`** loads your **user** settings only (`--setting-sources user`): your
  plugins, skills and hooks, such as writing a session to memory.
  - The repository's own `.claude/` settings and hooks still never load.
  - claude's `--restricted` ignores settings files, so these steps run without it.
  - What it would add is kept by the rest of the command line: `--tools` lists the same
    built-in tools (no shell), anything not pre-approved is denied, and the file tools stay
    confined to the repository (checked against claude 2.1.287).
  - **Your hooks run your code with your permissions** on every such step. Enable this for
    hooks you trust, ideally only on the actions that need them.

- **Over the API transport** (`providers.<p>.transport: api`) there is no CLI to load your
  settings, so `user_settings` means your **skills**: every `~/.claude/skills/*/SKILL.md` and
  the skills of the plugins your `settings.json` enables (as `<plugin>:<skill>`) are offered
  to `investigate`, `implement` and `review` through one `skill` tool. The model asks for a
  skill (for example `graphify`) and the orchestrator returns its text, or another file of the
  skill's directory; nothing outside that directory or on the deny list is returned. A skill
  that says to run a command still has no tool to run it with. Hooks do not run; the run says so
  once. `research` (web) gets no skills. Here `user_settings` works for codex too.

MCP servers work with provider `claude` and `codex`, and with `antigravity` for stdio servers
(`command`) on `investigate`, `implement` and `review`; `user_settings` with
`claude`, and with `codex` only over the API transport, never with `antigravity`; `validate`
refuses them elsewhere. The server names `orch`
(the orchestrator's own) and any name with `__` are refused.

### Verify: let `implement` run the tests (opt-in)

With `actions.implement.verify: true` the implement session gets two tools served by the
orchestrator itself (`orchestrator mcp-verify`, a hidden subcommand), `run_tests` and, when
`checks:` are configured, `run_check`:

- The model picks only a check name or a test filter (`[A-Za-z0-9_./:-]`, reaching the command
  as `ORCH_TEST_FILTER`); the command is `test.command` or a check from your config, never
  model text. It needs `test.command`, `test.sandbox: bwrap` and provider `claude`, `codex` or
  `antigravity` (where the model calls the tools through agy's `call_mcp_tool`).
- `test.verify_command` (optional) is what `run_tests` runs instead of `test.command`, e.g. a
  script that tests only what the run changed since `$ORCH_BASE_REF` (this repository's
  `scripts/check-changed.sh`). The `test` step always runs `test.command`.
- Each call runs under the test sandbox, after the protected-paths guard has compared the
  repository with the start of the step. If the model has changed hooks, CI or the
  orchestrator config, the call is refused, nothing more runs in the step, and the step fails
  with "the model's code changed protected files during a verify call".
- `limits.verify.max_calls_per_step` (default 8, at most 50, refused calls included) and
  `limits.verify.call_timeout` (default 10m) bound it. The `test` step still runs afterwards
  and is the only result that counts.
- Every call is recorded in `run.json` (`executions[].verify_calls`, `outcome.verify_calls`),
  its output in `logs/<NNN>-implement.verify-<K>.{stdout,stderr}.log`, and `summary.md` has a
  `Verify` row.
- The step works in a private `orch-verify-*` directory of `$TMPDIR` that it removes when it
  ends; a start of `run` or `resume` removes your own such directories older than a day.

Details, the threat model and the rejected alternatives: `specs/permissions/`; normative
summary: `MVP.md` §38.

## What is sent to Jev

With `decision.provider: jev`, two requests per run go to `decision.jev.base_url`
(`https://api.typesafe.ai` by default):

- the request text — the English translation when one was made; after a clarify step, the
  request followed by the clarification (the points, their answers and your additions — never
  the instruction files themselves), once more per re-check;
- when project context is needed, the context described in
  [How a workflow is decided](usage.md#how-a-workflow-is-decided): paths, one-line summaries,
  rules, doc excerpts, dependency names, test layout, git branch and changed paths.

Never sent: file contents beyond those summaries, anything matching the deny list
(`.env`, `.env.*`, `*.pem`, `*.key`, `credentials*`, plus `context.extra_deny` —
matched against every path segment), files ignored by `.gitignore`, binaries, files over
256 KB, symlinks, `.git/`, `.orchestrator/`. `project_context.json` in the run directory is
exactly what was sent. Per Jev's documentation, customer data is not used for training, and
zero data retention is offered only on the enterprise plan — check their current terms before
sending proprietary context. With `jev.mock: true` nothing leaves the machine; with an LLM
decision provider the same data goes to that CLI. With `run --jira`, the request text is the
rendered ticket (and your notes), so the ticket goes to the decision provider and, when it
is mostly Russian, to the translator, exactly as typed text would.

## What is sent to Jira

Only with `run --jira`, and only one read: `GET <jira.base_url>/rest/api/2/issue/<KEY>`
asking for the summary, description, issue type, parent and your configured `fields`, with
your credentials in the `Authorization` header. Nothing is written to Jira by `run`,
`resume` or `story plan`; the only write is `story run` creating a story's child issues, and
only with `jira.create` configured (see [Planning and running a story](jira.md#planning-and-running-a-story)).
The request goes to `jira.base_url` only — never to a URL you pasted, and never through a
redirect — over `https` (plain `http` is accepted only for `localhost`/`127.0.0.1`/`::1`).
