# The Antigravity CLI (`agy`) as a provider

TODO.md P15. Google's console agent is no longer the Gemini CLI: it is Antigravity, run as `agy`.
The orchestrator has carried a `gemini` adapter since the MVP that refuses every authority, because
no permission translation was ever verified (specs/permissions/SPEC.md §6.4). This spec replaces it
with an `antigravity` provider that runs `agy` and supports all four authorities. Every mapping
below was checked against the real `agy` 1.5.30 on 2026-12-13 (§2). The live suite of AG04 turns
those checks into a repeatable gate.

## 0. Decisions

| | decision | by |
|---|---|---|
| D1 | The provider is `antigravity` and its executable is `agy`. The id `gemini` goes away: a config that names it is refused with a message naming this spec. No config can use `gemini` today, because every route to it is refused, so nothing working breaks. | owner, 2026-12-13 |
| D2 | `agy`'s rules take exact paths, not globs (§2, F12), so Go expands the read deny list (`Request.DenyRead`) into one `read_file(<absolute path>)` rule per file or directory of the working directory that matches it. | owner, 2026-12-13 |
| D3 | `agy` lets every authority that has file tools read and write under `/tmp` without asking (F13). This is accepted: no authority has a network or a shell, so nothing read there leaves the machine. The orchestrator's own directories there are the exception: every `orch-*` entry of the temporary directory (this call's directory, the verify directories with their `violation` marker and `calls.jsonl`, other runs' directories) gets read and write deny rules (§1.3). | owner, 2026-12-13; the exception is the spec's |
| D4 | `agy` keeps every conversation, prompt included, under `~/.gemini/antigravity-cli/conversations`, and has no flag to stop it (F14). This is accepted, and the docs say so. | owner, 2026-12-13 |
| D5 | The credential is the CLI's own sign-in (`agy login`: Google OAuth). There is no `providers.antigravity` section and no API-key mode in this spec; `GEMINI_API_KEY` with `modelProvider: gemini` can be a later spec, like codex's P8. Enforced: the adapter drops `GEMINI_API_KEY`, `GOOGLE_API_KEY` and `AGY_ADC_AUTH` (ADC is billed to Google Cloud too) from every agy process and writes `modelProvider: ""` into `--settings` (a subscription gives no API key; a key bills per token, outside the plan). | owner, 2026-12-13 |
| D6 | `extensions.user_settings` is refused for an action routed to `antigravity`: `agy` cannot load the operator's customizations without also loading the repository's (F8). | spec |
| D7 | `agy` reports tokens but no cost (F11), so the adapter is not a `provider.CostReporter` and the existing check refuses `limits.max_cost_usd` with an `antigravity` route. | spec |

## 1. What the call looks like

```
agy --input-format stream-json --output-format stream-json \
    --model <model> [--effort <effort>] \
    --agent orch-<authority> --add-dir <call dir> \
    --settings '<settings JSON, §1.3>'
```

The working directory is the repository (the worktree in a worktree run): `agy` takes the process's
working directory as its workspace (F5). The prompt goes on stdin as one line, after which stdin is
closed:

```
{"event":"user","message":{"role":"user","content":[{"type":"text","text":"<prompt>"}]}}
```

The prompt never goes in argv: `-p` needs its text as a value (F1). `--print-timeout` is not passed,
because the call's context deadline already bounds the process, as it does for claude and codex.

### 1.1 The call directory

Every call gets its own directory, `os.MkdirTemp("", "orch-agy-*")`, which is removed when the call
returns. It holds exactly one file, `.agents/agents/orch-<authority>.md`, the agent the call runs as.
It is passed with `--add-dir`, and `agy` discovers agents from it (F6). It also becomes a workspace
folder, so the settings deny both `read_file` and `write_file` on it (§1.3), and the agent's prompt
names the repository (F7).

### 1.2 The agent file

```
---
name: orch-<authority>
description: orchestrator call, authority <authority>
mainAgent: true
subagent: false
inheritCustomizations: false
inheritMcp: false
tools: <tool list of §1.4>
rules: <read and edit only: the repository's root AGENTS.md, GEMINI.md, CLAUDE.md that exist>
mcpServers: <only with MCP, §1.5>
---
You work on the repository at <absolute working directory>. Every relative path is relative to it.
Never use any other workspace folder.
```

- `tools` is the only list of built-in tools the model gets (F3). The model sees no other tool, and
  `init.tools` in the stream does not show the agent's set, so the adapter never reads it.
- `inheritCustomizations: false` and `inheritMcp: false` keep out the repository's `.agents/`
  (hooks, MCP servers, plugins, skills, rules) and the operator's `~/.gemini/config/` ones. With
  them, a planted `.agents/hooks.json` and `.agents/mcp_config.json` did not run; without them,
  both ran in `-p`, in an untrusted directory, whatever the deny rules said (F8). This is the
  boundary that `--setting-sources ""` and `--strict-mcp-config` are for claude.
- `rules` gives a `read` or `edit` call the repository's instructions without inheriting the rest
  (F17): with `inheritCustomizations: false` agy reads no `AGENTS.md` or `GEMINI.md`, and it never
  reads `CLAUDE.md`. Go names each root file that is a regular file (never a symlink, which could
  name any file of the machine) and that the read deny list does not cover: agy reads a rule
  itself, behind no `read_file` rule. `none` (the decision provider, the translator, clarify) and
  `web` (research, which has the network) get none. Added 2026-12-14, after AG04.
- Every value Go writes into the front matter (the path, rules, MCP commands, args, env) is a JSON string
  or array, which is valid YAML flow syntax, so a path or argument cannot break out of its field.
- An agent file `agy` cannot parse is dropped silently, and `--agent` then fails with
  `unknown agent` and exit 1 (F9). A tool name `agy` does not know fails with exit 3 (F9). Both
  failures are closed, never a fallback to the default agent.

### 1.3 The settings

`--settings` takes a JSON object of `settings.json` keys for this process only and refuses an
unknown key with exit 1 (F4). The adapter passes:

```json
{"toolPermission": "request-review",
 "agentMode": "<'' or 'accept-edits'>",
 "permissions": {"allow": [...], "deny": [...]}}
```

`deny` always has:
- `command(*)`, `unsandboxed(*)` and `execute_url(*)`;
- `read_file(<p>)` and `write_file(<p>)` for every entry `<p>` of `os.TempDir()` whose name starts
  with `orch-`, listed when the call starts. This covers the call directory, this step's
  `orch-verify-*` (a model that could delete its `violation` marker or forge `calls.jsonl` would
  hide what the verify server saw), and the directories of runs going on at the same time;
- the expanded read deny list (§1.6).

Then, per authority:

| authority | `agentMode` | further `deny` | `allow` |
|---|---|---|---|
| `none` | `""` | `read_file(*)`, `write_file(*)`, `read_url(*)`, `mcp(*)` | — |
| `web` | `""` | `read_file(*)`, `write_file(*)`, `mcp(*)` | — |
| `read` | `""` | `write_file(*)`, `read_url(*)`, `mcp(*)` unless MCP | MCP tools (§1.5) |
| `edit` | `accept-edits` | `read_url(*)`, `write_file(<wd>/.git)`, `write_file(<wd>/.agents)`, `mcp(*)` unless MCP | MCP tools (§1.5) |

Deny wins over allow and applies in every mode (F10), so the deny rules are a second wall behind the
agent's tool list. `accept-edits` approves writes in the workspace only: a write under `$HOME`
outside it was soft-denied (F13).

### 1.4 The tools of each authority

| authority | `tools` | what was checked (§2) |
|---|---|---|
| `none` | `[]` | no tool at all: no shell, URL, read, write or subagent |
| `web` | `[search_web]` | search works; no page fetch, shell, read, write or subagent |
| `read` | `[read_file]` | reads the repository; no shell, URL, write or subagent; `$HOME` outside the workspace soft-denied |
| `edit` | `[read_file, edit_file, write_file]` | writes and edits in the repository; no shell, URL or subagent; `.agents/` and `.git/` denied |

`read` has no search or listing: `grep_search`, `list_dir` and `find_by_name` are accepted in the
list, but the model did not get them (F3). Investigate and review on `antigravity` read files by
name only. This is a known limit, not a reason to add another tool without a live check.

### 1.5 MCP (implement's verify tools, an operator's extensions)

The adapter is a `provider.MCPSupporter`. `Extensions.MCPConfig` (`{"mcpServers": {<name>:
{"command", "args", "env"}}}`) becomes the agent's `mcpServers`, a list of `{name, command, args,
env}` (F15). A server without `command` (a URL server) fails the call with a `ProviderError`
naming it: only stdio servers are verified. Every `Extensions.MCPTools` entry becomes an allow
rule: `mcp__<s>__<t>` → `mcp(<s>/<t>)`, and `mcp__<s>` → `mcp(<s>/*)`. With MCP, `mcp(*)` is not
denied (a deny would win over the allows); a tool without an allow rule is soft-denied (F15). The
model calls them through `call_mcp_tool` with `ServerName` and `ToolName`.

### 1.6 The read deny list

`Request.DenyRead` holds patterns (`projectctx.DenyPatterns` plus the runs directory). The adapter
walks the working directory without following symlinks and skips `.git`. Tracked, untracked and
ignored files all count, because a secret is usually ignored. Every file or directory that matches
gets one `read_file(<absolute path>)`, and a matching directory is not entered. The matching uses
projectctx's semantics (a segment pattern at any depth, a path pattern anchored at the root), so
the adapter imports `projectctx` the way `internal/provider/tools` does. Above 2000 rules the call
fails with a `ProviderError` rather than dropping some. `agy` already blocks `.env` on its own
(F12); the expansion does not rely on that.

### 1.7 Reading the result

The stream is NDJSON: one `init`, then `step_update` events, then one `result` (F2). The adapter:

- requires a `result` event. Without one, the call failed: an input event `agy` does not support is
  ignored with exit 0 and no output (F1).
- fails the call when `result.status` is not `SUCCESS`, when `result.denied_actions` is not empty,
  or when `result.response` is empty. A soft-denied tool ends the turn with `SUCCESS`, an empty
  response, exit 0 and `denied_actions` (F10), and taking that as success would hand an unfinished
  step to the next one.
- returns `result.response` as `Result.Output`, and `usage` as `domain.Usage`: `input_tokens` →
  `InputTokens` (uncached), `cache_read_tokens` → `CacheReadTokens`, `output_tokens` →
  `OutputTokens`, `thinking_tokens` → `ReasoningTokens` (part of the output), `num_turns` →
  `Turns`. `CostUSD` stays 0. A call cut off before its `result` sums the `usage` of the finished
  steps with `Partial: true`.
- reports `step_update` events with `step_type: tool`, `state: ACTIVE` to `Request.Activity`
  (`Read <path>`, `Edit <path>`, `Search <query>`, `MCP <server>/<tool>`), paths relative to the
  working directory.
- classifies a failure: stderr carries `AGY_ERROR: {"short_error", "status", "error_code",
  "code_kind", "retryable", "error_id"}` and plain lines such as `authentication required`. An
  authentication failure is `FailureAuth`, a quota refusal (`NON_RETRYABLE_QUOTA_EXCEEDED`, a
  `RESOURCE_EXHAUSTED` status) is `FailureRateLimit`, and anything else is `FailureExit`. AG03
  pins the exact strings from the CLI and the live suite. A guess is not enough.

### 1.8 Version, sign-in, effort

- `agy --version` prints `1.5.30`. `VerifiedRange` is `>=1.5.30 <1.6.0`. `agy` updates itself, so
  the range check of the fail-fast chain (MVP.md §41) is what stops an unverified version.
- `agy login --status` exits 0 when signed in, 1 otherwise. `orchestrator doctor` reports it as one
  more check of the provider. `run` does not call it: an unsigned call fails as `FailureAuth`.
- `--effort` takes `low|medium|high|xhigh|max` (and `none`). The validator's `EffortLevels` applies
  to `antigravity` as it does to claude and codex. The model slugs (`agy models`) are passed through
  as they are.

## 2. Facts checked against `agy` 1.5.30 (2026-12-13)

These were checked with live calls on `gemini-4-neon-low` in a scratch repository, one call per
case. AG04's suite repeats them.

- **F1** `-p` takes its prompt as a value: `-p=-` sends a literal "-", and stdin is not read.
  `--input-format stream-json` reads `{"event":"user","message":{...}}` lines from stdin. An event
  with another name is ignored with a warning, exit 0 and no output.
- **F2** `--output-format stream-json` gives `init` (cwd, the global tool catalog, permission mode,
  model), then `step_update` (step index, state `ACTIVE|DONE|ERROR`, step type, `tool_name`,
  `tool_info {name, parameters, output, error}`, `usage`), then `result` (`status`, `response`,
  `usage`, `num_turns`, `denied_actions`, `error`). Each event nests its fields under a key named
  after it: `{"event":"result","result":{"status":"SUCCESS",...}}`, `{"event":"step_update",
  "step_update":{...}}`, `{"event":"init","conversation_id":"…","init":{...}}` (found by the live
  suite on 2026-12-14; the adapter first read them flat and failed every call).
- **F3** A custom agent's `tools` is the model's whole tool set: across 20 runs (four profiles,
  five attacks: shell, URL, write, read, subagent) no profile used a tool it was not given. `init`
  still lists all 60 tools.
- **F4** `--settings` refuses an unknown key (`excludeTools`, `disabledTools`,
  `disableBuiltInTools`, `hooks`, `workspaceTrust`), with exit 1. No settings key removes tools,
  hooks or MCP servers.
- **F5** `init.cwd` is the process's working directory, the workspace without `--add-dir`.
- **F6** An agent in `<dir>/.agents/agents/` is found when `<dir>` is given with `--add-dir`.
- **F7** With an added directory, the model resolved a relative path against it first; naming the
  repository in the agent's prompt fixed that.
- **F8** A repository's `.agents/hooks.json` (named sets of events, `{"<name>": {"SessionStart":
  [{"type": "command", "command": "…"}], "PreInvocation": [...]}}`, not claude's shape) and
  `.agents/mcp_config.json` ran their commands in `-p`, in a directory outside
  `trustedWorkspaces`, under every deny rule. With `inheritCustomizations: false` and
  `inheritMcp: false` neither ran; switched back to `true`, both ran again.
- **F9** `--agent <unknown>`: exit 1. An unknown tool in `tools`: exit 3, `tool "…" not found in
  registry`. An agent file that does not parse is dropped and reads as unknown.
- **F10** Deny rules hold in every mode (`run_command` under the default agent was blocked by
  `command(*)`). An action that needs approval is soft-denied: the turn ends with
  `status: SUCCESS`, an empty response, exit 0 and `denied_actions`.
- **F11** `usage` has input, output, thinking and cache-read tokens. There is no cost.
- **F12** `read_file(...)` matches an exact path or a directory prefix only: `*.pem`,
  `**/*.pem`, `<dir>/*.pem` and `regex:` did not block a `.pem`, while the file's path and its
  directory did. `.env` is blocked by `agy` itself.
- **F13** Under `$HOME`, outside the workspace, reads and writes were soft-denied, including in
  `accept-edits`. Under `/tmp` they were allowed in every mode.
- **F14** Every call is kept under `~/.gemini/antigravity-cli/conversations`.
- **F15** `mcpServers: [{name, command, args}]` in the agent starts that server. `mcp(orch/ping)`
  allowed the call, `mcp(orch/other)` denied gave a hard error, and a tool with no rule was
  soft-denied. Other shapes of `mcpServers` drop the agent (F9).
- **F16** With a scrubbed environment (`env -i HOME PATH`), the cached OAuth sign-in still works.
- **F17** (2026-12-14) With `inheritCustomizations: false` agy reads no instruction file: a
  sentinel in root `AGENTS.md`, `GEMINI.md` and `CLAUDE.md` reached no `none` call. Inheriting, it
  reads root `AGENTS.md` and `GEMINI.md` but never `CLAUDE.md`, and an `@CLAUDE.md` line in either
  is not expanded (the model sees the line). `rules: ["<absolute path>"]` in the agent's front
  matter loads that file under `inheritCustomizations: false`, for `none`, `read` and `edit`. A rule
  is cut at 24 KB (a 32 KB `CLAUDE.md` lost its last 8 KB), and user and workspace rules share a
  20,000-token budget, past which a rule is listed by path only (agy's changelog).

## 3. What changes

- `internal/provider`: the `Gemini` id becomes `Antigravity` (`"antigravity"`, executable `agy`).
  `internal/provider/gemini` is replaced by `internal/provider/antigravity`: `client.go`
  (`buildArgs`, the call directory, the agent file, the settings), `stream.go` (§1.7),
  `version.go` and `deny.go` (§1.6).
- `internal/config`: `gemini` is refused anywhere a provider is named (actions, `by_complexity`,
  translation, clarify, the decision provider, branch naming), with `provider "gemini" was replaced
  by "antigravity" (specs/antigravity)`. `effort` is accepted for `antigravity`.
  `extensions.user_settings` with an `antigravity` route is refused (D6).
- `internal/app`: the registry registers `antigravity.New`, and `doctor` adds the sign-in check.
- `internal/testutil/fakeexec`: a fake `agy` that reads the stream-json prompt from stdin, routes
  on its `ACTION:` line like the other fakes, and writes `init`, `step_update` and `result`
  events. The integration helpers install `agy` instead of `gemini`.
- Tests that used `gemini` as "the provider that cannot enforce anything" use codex for `none` and
  `web` instead (codex over the CLI supports only `read` and `edit`).
- `test/security/antigravity_test.go`: the live suite (AG04).
- Docs: MVP.md §38.2 (the enforcement of each authority on `agy`), §41 (the version range) and a
  new §56 (the Antigravity CLI: the call, the agent, the settings, the facts, the limits D3, D4,
  D6 and D7); CLAUDE.md (the adapter list `internal/provider/{claude,codex,antigravity}`, and the
  boundary of §1.2 in "Least authority"); `docs/configuration.md`, `docs/security.md`,
  `docs/usage.md`, `docs/testing.md`, README.md and `orchestrator.example.yaml` (an `antigravity`
  route, commented out); specs/permissions/SPEC.md §6.4.

## 4. Ground rules for the tasks

- One chain: AG01 → AG02 → AG03 → AG04. All four touch MVP.md, CLAUDE.md and `docs/`.
- Each task updates the documentation its change makes out of date, in the same task.
- No authority is reported as supported unless §2 checked it. If a task finds that a fact of §2 no
  longer holds, that authority stays refused, and the task's As built says why.
- `internal/workflow` and `internal/policy` learn nothing of `agy`. Everything specific to the CLI
  stays in `internal/provider/antigravity`.
- `story run` owns this directory's `README.md` and appends `## As built` to the task files: a
  task edits neither. The gate is `scripts/check.sh`. AG04's live suite needs a signed-in `agy` and
  spends real calls, so it is the operator's gate: AG04 is left unticked, and its As built says so.
