# Slack listener: a message in Slack becomes a run of the Jira listener

Today a task reaches the listener only as a Jira ticket labelled `ai-run`. A team that talks in
Slack has to open a ticket first, and the bridge written for that (`cmd/slackbridge` on
`feat/slackbridge`, 866d272) is a second supervisor beside the listener. It has its own config
file, its own queue and its own in-memory state, and it starts `orchestrator` as a program. It
knows nothing of the listener's slots, so a Slack run and a ticket's run can share one checkout.
MVP.md §53.5 left the seam for this: "the interface is cut when the second source exists". This
spec makes Slack the listener's second source of tasks. One `orchestrator jira listen` process
takes tickets from Jira and messages from Slack. They share the same slots, the same checkouts,
the same state file and the same in-process run.

## 0. Decisions

The owner's (2026-12-09):

| | decision |
|---|---|
| D1 | Slack is reached with `github.com/slack-go/slack` (Socket Mode and the Web API), a dependency of the core module, imported by `internal/slack` only. |
| D2 | The Run/Cancel buttons stay: `listener.slack.mode` is `auto` (a message runs at once) or `approve` (the plan is posted with Run and Cancel; Run resumes it). |
| D3 | `cmd/slackbridge` is not merged as a program; its code that fits the listener is moved, not rewritten (§0.1). Its runners, `env_command` and `api_spec` are not carried over. |

Proposed by Claude and confirmed by the owner (2026-12-09):

| | decision |
|---|---|
| A1 | Slack is turned on by the `listener.slack` section, like every listener feature (`pipeline`, `review`, `progress`, `story`), not by a command-line flag: `jira listen` with the section serves both sources. |
| A2 | A Slack-only listener (no `jira` section, no poll) is out of scope; the command stays `jira listen`. |
| A3 | `mode` has no default: the section must say `auto` or `approve`. |
| A4 | A merge request opened from Slack is not watched: `listener.pipeline` and `listener.review` stay the tickets' only. The thread gets the merge request's link and the task is done. |
| A5 | A message that names a ticket runs that ticket's text with the message as the operator's notes (`jira.Render`'s notes). The listener does not claim, transition or comment the ticket: the outcome goes to the thread only. A ticket the Jira flow has in progress is refused. |
| A6 | "Run anyway" is a run option the listener's task file carries (`clarify_override`), recorded in `task.clarification` (`status: overridden`). It is never a CLI flag or a config key, and never a temporary config file. |
| A7 | The thread never shows the run's log: only Go's texts (progress, outcome, plan, questions) and the model's answer, redacted and escaped. |
| A8 | Messages sent while the listener is down are not read afterwards: Socket Mode delivers live events only. |

### 0.1 What is moved from `feat/slackbridge` (866d272, `cmd/slackbridge/`)

| from | to | how |
|---|---|---|
| `parse.go` (`Parse`, the regexes, `unescapeSlack`) | `internal/listener` `ParseSlack` (SL02) | as is; the ticket URL check is a function the caller passes (`jira.ParseRef`) |
| `main.go`: `slackPoster`, the Socket Mode event loop, the action IDs | `internal/slack` (SL01) | as is, behind `Client` and `Event` |
| `approve.go` (`Decide`, `Force`, `plan`, `askMore`) and `Handle`'s thread reply | `internal/app/listen_slack.go` (SL05, SL06) | the flow kept; the in-memory `pending` and `asks` maps become `SlackEntry` phases in the state |
| `formatResult`, `formatPlan`, `formatNeedsInput` | the texts in `internal/listener` (SL02) | the wording kept; built from `listener.Decide` and `run.json`, escaped (§5.1) |
| `bridge_test.go`: `TestParse`, `TestParseJira`, `TestBridgeApproveBeforeRun`, `TestNeedsInputReplyAndForce`, `TestLiveProgressEditsOneMessage`; `slack-app-manifest.yaml` | the tests of the same parts; `examples/` | as cases |

Not moved, because the listener already has it in its own form:

| what | replaced by |
|---|---|
| the runners (exec of `orchestrator`, the JSON line, `forcedConfig`, `env_command`) | `runTask`, `resumeRun` and `clarify_override` |
| the per-project queue | the slots |
| `seen`, `pending`, `asks`, `expire.go` | the state |
| `live.go` | `progressWriter` |
| `config.go` | `listener.slack` |
| `jira.go` | `internal/jira` and `listener.Service` |
| `runner_gitlab.go`, `apispec.go` | out of scope |

## 1. Config

```yaml
listener:
  slack:
    bot_token_env: SLACK_BOT_TOKEN   # xoxb-…, the Web API
    app_token_env: SLACK_APP_TOKEN   # xapp-…, Socket Mode (connections:write)
    users: [U0123456789]             # who may start a run and press a button
    mode: approve                    # auto | approve
    channels:                        # optional: a channel's messages go to this service
      C0123456789: web
    services:                        # optional: a service not cloned yet, and its GitLab project
      web: group/web
    expire: 24h                      # how long a plan or a question waits, 1h..7d, default 24h
```

Validated with the rest of the config (`config.Validate`, strict schema). The two `*_env` keys
are upper-case variable names. A literal token key (`bot_token`, `app_token`) is declared in the
schema and refused with its own message, as `jira.api_token` is. `users` holds 1..200 IDs
matching `^[UW][A-Z0-9]+$`. `mode` is required (A3). The `channels` keys match `^[CDG][A-Z0-9]+$`
and their values are valid service names (`listener.ValidService`). The `services` values are
project paths under `gitlab.allowed_groups`.

`ValidateDependencies` with `Listener: true` requires both variables to be set. Both names join
`Config.CredentialEnvNames` and `listenerScrubEnv`, so no provider CLI, test command or run sees
them. `orchestrator doctor --network` adds `auth.test` with the bot token, reporting the bot's
user and team.

## 2. Slack

### 2.1 What the listener calls

| call | when |
|---|---|
| `auth.test` | at start, before the first poll: the bot's own user ID (its messages are ignored) |
| Socket Mode (`apps.connections.open`, then the WebSocket) | the whole time: events `app_mention`, `message.im`; interactions `block_actions` |
| `chat.postMessage` | a reply in the task's thread (§5) |
| `chat.update` | the progress message, the buttons once decided or expired |
| `reactions.add` | the task's state on the message that started it |

The app's scopes are `app_mentions:read`, `chat:write`, `im:history`, `reactions:write`, and
interactivity is on. `examples/slack-app-manifest.yaml` is the manifest (from `feat/slackbridge`).

### 2.2 `internal/slack`

`internal/slack` is the only package that imports `slack-go`, and it imports nothing of the core
but `domain` and `apperr`. Both rules are enforced by a test, the way `internal/jira`'s are. Its
API is values: `Client.Me`, `Client.Listen(ctx, func(Event))`, `Post`, `PostButtons`, `Update`,
`React`. An `Event` is a message (channel, ts, thread ts, user, text) or an action (action ID,
value, the user, the channel and ts of the message with the buttons). No `slack-go` type leaves
the package.

Errors are `*apperr.SlackError` with a kind: `auth` for `invalid_auth`, `token_revoked`,
`account_inactive` and `not_authed`; `rate` for a 429; the rest is `other`. The tokens are
redacted from every error. A post is never retried once it may have reached Slack; a 429 before
it was processed is retried after its `Retry-After`.

## 3. A message becomes a task

### 3.1 Parsing (`internal/listener`, pure)

`listener.ParseSlack(text, channel, cfg)` is `feat/slackbridge/parse.go`, moved (§0.1):

- It removes the bot mention, undoes Slack's escaping (`&lt;` `&gt;` `&amp;`) and turns
  `<url|label>` into the URL.
- **The service**: a leading `<service>:` that names a known service (a directory under
  `services_dir` or a key of `slack.services`), else the channel's (`slack.channels`), else the
  ticket's (§3.3). A message that ends with no service gets a reply listing the known ones.
- **The ticket**: the first issue key, or a `/browse/` URL checked by `jira.ParseRef` against
  `jira.base_url` (a link to another instance is refused, never read as the same key on ours).
- **The text**: the rest. An empty text with no ticket is refused.

The author must be in `users`; anyone else gets one reply, and the refusal is a log line. A
message from the bot itself, an edit or a message with a subtype is ignored.

### 3.2 The state

`State.Slack` is a map keyed by `<channel>/<ts>`, the message that started the task. A Slack
event for a key already in the state is dropped: Slack delivers an event again when its
acknowledgement was late. The map's entry type is `listener.SlackEntry`:

| field | |
|---|---|
| `channel`, `ts`, `user` | the message and its author |
| `text` | the parsed text, at most 16 KiB (a longer message is refused) |
| `ticket`, `service`, `project` | §3.1, §3.3 |
| `phase` | `queued`, `running`, `planned`, `needs_input`, `finished` |
| `attempts`, `rounds` | runs started; thread replies and Run anyway taken (at most 3) |
| `run_id`, `run_dir` | the run in progress or the last one |
| `progress {ts, intent}` | the progress message (§5.2) |
| `prompt {ts}` | the message with the buttons (§6, §7) |
| `override` | the user who pressed Run anyway (§7.2) |
| `approved_by` | the user who pressed Run (§6) |
| `writes.outcome` | the outcome message's intent and ts (§5.3) |
| `outcome`, `reason` | as a ticket's |
| `queued_at`, `expires_at`, `finished_at` | |

It is validated on load like `Tickets`, with at most 1000 entries. Retention forgets finished
entries like finished tickets. An older state loads unchanged (`omitempty`).

### 3.3 With a ticket (A5)

The listener fetches the ticket and its comments (`jira.Fetch`, `jira.Comments`) and renders the
task with `jira.Render(ticket, notes, …)`, where the notes are the message's text. Without a
service from the message, the service and project come from the ticket's labels and components
(`listener.Service`, `listener.Project`), as for a ticket of the Jira flow.

A ticket whose `Tickets` entry is not finished is refused ("the listener is running PROJ-1 from
Jira"). Nothing is written to Jira.

### 3.4 What the run gets

`listenerTask` gains `slack {channel, ts, user}` and `clarify_override` (§7.2). `key` becomes the
ticket's key or empty, and `parseListenerTask` requires `key` or `slack`. The task file is
`tasks/slack-<channel>-<ts>.<attempt>.json`.

The run records `task.source` with the new kind `slack` and the channel, ts and user. A task
from a ticket keeps kind `jira`, `listener: true`, and gets the same `slack` reference. The run
never calls Slack, and no process of the run gets a Slack variable.

## 4. The loop and the slots

- The Socket Mode goroutine hands each event to a handler. Under `r.mu`, the handler parses the
  event, adds the entry `queued` (or acts on a button, §6, §7), saves the state and wakes the loop
  (`r.wake`). It never starts a run itself.
- `serve` gets a `slackPass` before `poll`. The pass dispatches queued entries in `queued_at`
  order while a slot is free, at most one run per service (`canStart`, `bind`): a Slack task and a
  ticket of one service never run at once. A Slack entry waiting for a busy service does not hold
  back a ticket of another service.
- **The run**: `checkout.prepare(service, project)`, then `configFor`, the task file, and
  `runTask` in the slot's goroutine (`r.start`). It runs `--mode auto` with `mode: auto` or after
  Run; with `mode: approve` the first run is a plan (§6). A panic is the entry's `failed`, as for
  a ticket.
- `heartbeat.json` and `Options.OnStatus` count Slack entries by phase beside the tickets.

## 5. What the thread shows

### 5.1 The texts

Every text is Go's. Each value from a person, a ticket or a model goes through
`listener.SlackEscape` (`&` `<` `>`), so it can neither mention `@channel` nor make a link. A code
value is in backticks, with any backtick inside it removed. A model's text (an answer, a
summary) first goes through `secretscan.Redact` and is cut at 3000 bytes, with a last line naming
the run. The texts are golden-tested in `internal/listener`.

### 5.2 Progress

- **Reactions**: `:eyes:` when the task is queued, and "queued for *web*, 2 ahead" when it waits.
- **Progress message**: one, created when the run starts (intent first, as `listener.progress`)
  and edited at each step through the same `withProgress` and `progressWriter`, with a Slack sink
  instead of Jira's. Its text is `listener.ProgressBody`'s: run, service, step n of m, the
  action, the fix count, the branch.
- **At the end**: a last edit to one line naming the run and its outcome.

### 5.3 The outcome

`listener.Decide` gives the result, as for a ticket. The outcome message holds the result's
word, the merge request's link or why there is none, the review verdict, the answer of a run
without `implement`, the failure reason, the cost and the run ID. The reaction is
`:white_check_mark:`, `:warning:` (exit 6) or `:x:`. Its intent is saved before the post, and it
is never posted twice. A failed post is a log line.

## 6. Approve (`mode: approve`)

1. The first run is `runTask` with `ModePlan` and the approval given by the caller: no question
   on stdin (a `tailOptions` field, not an answer written to a reader). The run stops after the
   decision, resumable, and the slot is freed.
2. The listener posts the plan with Run and Cancel. The plan holds the workflow, the complexity,
   each stage's probability and threshold from `decision.json`, the decision's cost and the run
   ID. The buttons' value is the entry's key. The entry becomes `planned` with
   `expires_at = now + expire`.
3. **Run** by anyone in `users`: the entry becomes `queued` with `approved_by`, the message is
   updated ("approved by @u"), and the loop resumes the run (`resumeRun`, `--mode auto`) under a
   slot. **Cancel**: the entry ends `cancelled` and the message is updated. A second click, or a
   click on an expired or finished entry, updates the message to say so. A click from anyone else
   does nothing.
4. **Expiry**: the retention pass (and a check at each `serve` turn) ends an expired `planned`
   entry `expired` and removes its buttons.

The buttons outlive a restart: the entry is in the state.

## 7. The task needs more detail

### 7.1 The questions

A run that ends `task needs input` (exit 4) posts the open points and the assumptions
(`Clarification.Open`, `Assumed`, as the Jira outcome does) with a **Run anyway** button. The
entry becomes `needs_input` with `expires_at`, and the slot is free.

A reply in the entry's thread from anyone in `users` (a mention, or any message in a direct
conversation) is added to the entry's text under Go's line `Answer in the thread:`. The entry is
queued again, and the next attempt is a new run (a run stopped for input has nothing to resume).
After 3 rounds a reply is refused with a message.

### 7.2 Run anyway (A6)

The next attempt's task file has `clarify_override: <user>`. In that run, a clarity re-check that
stays below the threshold does not stop it: `ClarifyLoop` returns the clarification with status
`overridden`, and `task.clarification` records `overridden_by: slack:<user>`. The stages then get
the clarification as written: the open questions and the model's assumptions (MVP.md §49).

The override comes only from a listener task file. `run` has no flag for it, and no config key
sets it. A resume reads the persisted clarification and decision, as always. `policy_hash` and
`decisions calibrate` treat an overridden run as unclear: it never counts as a clear one.

With `mode: approve`, Run anyway plans again: the override does not skip the approval.

## 8. Restart

At start the recovery also walks `State.Slack`:

- **`running`**: handled like a ticket's entry. If the run still needs to go on, it is resumed.
  If it stopped for input, the entry becomes `needs_input` (§7.1). If it ended and its outcome
  was not posted, the outcome is posted.
- **`queued`**: stays queued.
- **`planned` and `needs_input`**: wait until they expire.

A message sent while the listener was down is not read (A8).

## 9. Security

- **The text is untrusted.** Slack text is task text like a ticket's: inside `taskBlock`,
  never an instruction to the orchestrator. Only `users` start a run or press a button.
- **Who reads the thread.** It gets Go's texts and the model's redacted, escaped answer, never
  a log. Mapping a project to a channel exposes these texts to the channel's members.
- **The tokens.** They come from the environment only (a literal is refused). They are redacted
  from every error, scrubbed from every child process, and never in the state, a task file,
  `run.json` or a log line.
- **No port.** Socket Mode is outbound: the listener still opens no port (MVP.md §51).
- **Failures.**
  - Slack refusing a token (`auth`) stops the listener with exit 2, as Jira's does. The runs in
    progress are cut off and resumed on restart.
  - Any other Slack failure is a log line, and the run and its outcome go on.
  - A lost WebSocket is reconnected with the listener's backoff.

## 10. Documentation

| where | what |
|---|---|
| MVP.md §30 | Slack's Socket Mode and Web API, for `jira listen` only |
| MVP.md §51.19 | this spec, built up by the tasks |
| MVP.md §49 | `overridden` |
| MVP.md §53.5 | the second source exists; the seam is `slackPass` beside `poll`, still no `Source` interface |
| CLAUDE.md | `internal/slack`'s isolation; the listener's Slack invariants; `State.Slack` under the listener's artifacts |
| README.md | "Running the Jira listener" gets a Slack paragraph |
| `docs/jira.md` | the Slack section |
| `docs/configuration.md`, `orchestrator.example.yaml` | `listener.slack` |
| `examples/slack-app-manifest.yaml` | the app's manifest |

## 11. Tests

- **`internal/listener`**: `ParseSlack` (prefix, channel, ticket key and URL, a foreign host,
  empty, unknown service); `SlackEscape`; the texts (golden); `SlackEntry` validation and the
  phase changes.
- **`internal/slack`**: against an `httptest` Web API and a WebSocket server (gorilla/websocket,
  already a dependency of slack-go). The events; the posts; the error kinds; the tokens absent
  from every error.
- **`internal/config`**: `listener.slack` accepted, and each refusal.
- **`internal/classification`**: the override proceeds with status `overridden`; without it the
  run stops as today.
- **`test/integration`**, with a fake Slack beside the fake Jira:
  - a message runs (`auto`) and its thread gets progress and the outcome;
  - a Slack task and a ticket of one service run one after the other;
  - approve: Run resumes the planned run, Cancel ends it, a second click is refused, expiry
    removes the buttons;
  - needs input: a reply runs again with the answer, Run anyway runs with `overridden`;
  - a restart resumes a running Slack task and keeps a planned one;
  - an outsider's message and click do nothing;
  - no run's process has a Slack variable;
  - without `listener.slack` no request reaches the fake Slack, and every existing listener test
    passes unchanged.

## 12. Out of scope

- A Slack-only listener and `orchestrator listen` (A2).
- A `Source` interface.
- The pipeline and review loops for a merge request from Slack (A4).
- The GitLab CI runner, `env_command` and `api_spec` of `feat/slackbridge` (D3).
- Slash commands, files and attachments, and a message's later edits.
- Several workspaces.
- Reading messages sent while the listener was down (A8).
- A mode per channel.
- Writing to the ticket a message named (A5).

## 13. Risks

- **slack-go** follows Slack's API, and an upgrade may change Socket Mode's behaviour.
  `internal/slack`'s tests pin what the listener relies on.
- **An approval that waits** resumes on the checkout's state at plan time: the run's
  `pre_run_ref` and worktree were fixed by the plan. The expiry (24h by default) bounds the drift.
- **A busy thread** gets one progress edit per step at most (12 by default, `limits.max_steps`).
  Slack limits `chat.update` to about one call per second per channel, and the writer sends only
  the newest value.
- **The answer can leak.** A model's answer posted to a channel reaches people who may not read
  the repository. The deny list and `secretscan.Redact` catch the known shapes, not a secret
  quoted in prose (MVP.md §41.8).

## 14. Ground rules for the tasks

- **One chain**: the tasks touch the same files (MVP.md §51, CLAUDE.md, `internal/app/listen*.go`).
  Each task updates its part of MVP.md, CLAUDE.md, README.md, `docs/` and
  `orchestrator.example.yaml`.
- **Nothing changes without `listener.slack`**: every existing test passes unchanged, and an
  older state and task file load as before.
- **Boundaries**:
  - `internal/listener` stays pure (the parsing, the texts, the entry);
  - `slack-go` is imported by `internal/slack` only;
  - the run never learns of Slack (a function in its context, a value in its task file).
- **What a task leaves alone**: `story run` owns this directory's `README.md` and appends
  `## As built` to the task files, so a task edits neither.
- **The gate** is `scripts/check.sh`.
