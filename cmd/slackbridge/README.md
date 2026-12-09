# slackbridge

Mention the bot in Slack (or DM it) with a task. It runs the orchestrator, then answers in the
thread with the result and the merge request link.

```
@orchestrator web: fix the date filter on the orders page
```

It is a program of the orchestrator's module (`cmd/slackbridge`): it starts `orchestrator` as a
program and reads only its `--output json` line (MVP.md §50.10), checking its `v`. From the core
it imports only the Jira client (`internal/jira`, the one `run --jira` uses), the ticket type and
the secret rules (`internal/secretscan`); nothing in the core imports it, and no other package
imports the Slack library (`imports_test.go`).

## How a message is handled

1. **Author:** must be in `allowed_users`, otherwise the bot refuses.
2. **Project:** the `name:` prefix, else the channel's project (`channels`), else `default_project`.
3. **Queue:** one run per project at a time. The others wait, and the thread says how many are ahead.
4. **Run:**
   - `runner: local` runs `orchestrator --mode auto --output json run "<task>"` in `local.dir`.
     The task is one argv element and never reaches a shell. `env_command` is evaluated first,
     for example to get an AI gateway key.
   - `runner: gitlab` triggers the project's pipeline with `ORCH_TASK`, `ORCH_SLACK_CHANNEL` and
     `ORCH_SLACK_TS`, then polls it.
5. **Reply:** status, workflow, MR link (or why there is none), cost and run id. On a failure
   it adds the tail of the log.

## Jira tickets

A ticket can be anywhere in the message: `PROJ-15230`, its `https://…/browse/PROJ-15230` URL, or
just `15230` at the start (with `jira.default_project_key: PROJ`). A URL must be on `jira.base_url`
(checked by the core's `jira.ParseRef`): a link to another instance is refused, not read as the
same key on ours. Without a `jira:` section the URL goes to `run --jira` as written, and the
orchestrator checks it against its own `jira.base_url`. Everything else in the message
goes to the orchestrator with the ticket as extra instructions and context:

```
15230 the item endpoint returns {id, location, items[]}; reuse the table from the Orders page
```

The project, in order: a `<project>:` prefix, the channel's project, then the ticket. The bridge
reads the ticket's components, labels and `[tags]` in its summary and picks the project whose
`jira_match` lists one of them, then `default_project`. It posts what it chose (`PROJ-15230 … →
web`). The orchestrator reads the full ticket itself (`run --jira`), so its config
needs a `jira:` section, and `JIRA_EMAIL`/`JIRA_API_TOKEN` must be in the run's environment.

## API spec

With `api_spec` the bridge downloads the OpenAPI document into its cache
(`<user cache dir>/slackbridge/<project>/openapi.json`) when the copy is older than `max_age`,
before each task. Then it looks for endpoints the task or its ticket names
(`shop/orders/item/query`, `{{…}}`, `/api/v1/…`) and adds their request and response types to the
task. The decision and clarify steps cannot read files, so this is how every step sees the
contract. The document is never put in the repository: a worktree run would not see it, and an
untracked file would make the run refuse a dirty tree.

## Approve before run

Set `approve: true` on a `local` project. The bridge first runs
`orchestrator --mode plan run "<task>"`, posts the chosen workflow with **Run** and **Cancel**
buttons, and on **Run** queues `orchestrator --mode auto resume <run-id>`, so the approved plan is
the one that runs. Any user in `allowed_users` may click; a second click is refused. Pending
plans live in memory: after a restart, start the task again. The app needs interactivity on
(the manifest has it).

## The task needs more detail

When the orchestrator stops with `task needs input` (exit 4), the bridge posts its questions. A
reply in the thread is added to the task, which is planned again. **Run anyway** runs it with a
temporary copy of the orchestrator config whose `policy.clarify.threshold` is 0.01. The copy lives
outside the repository, so it adds the original config file to `security.protected_paths`: the
guard keeps protecting it as it would protect the config the run was started with.

## The CI job

`runner: gitlab` triggers the project's pipeline with `ORCH_TASK` (never starting with `-`),
`ORCH_JIRA` (a key or a /browse/ URL, when the message named one), `ORCH_SLACK_CHANNEL` and
`ORCH_SLACK_TS`. The job is the project's own; pass the variables quoted, as single arguments,
never through `eval`:

```yaml
orchestrator:
  rules:
    - if: $CI_PIPELINE_SOURCE == "trigger" && $ORCH_TASK
  script:
    - set -- run
    - if [ -n "$ORCH_JIRA" ]; then set -- "$@" --jira "$ORCH_JIRA"; fi
    - orchestrator --mode auto --output json "$@" "$ORCH_TASK"
```

## Setup

1. Go to api.slack.com/apps, then **Create New App → From a manifest**, and paste
   `slack-app-manifest.yaml`.
2. Under **Basic Information → App-Level Tokens**, create a token with `connections:write`.
   That gives `SLACK_APP_TOKEN` (`xapp-…`).
3. Click **Install to Workspace**. That gives `SLACK_BOT_TOKEN` (`xoxb-…`).
4. Copy `slackbridge.example.yaml` to `slackbridge.yaml` and fill in your user ID and the projects.
5. Run it:

```sh
cd cmd/slackbridge
go build -o slackbridge .
export SLACK_BOT_TOKEN=xoxb-… SLACK_APP_TOKEN=xapp-…
./slackbridge -config slackbridge.yaml -check   # config + Slack auth, then exit
./slackbridge -config slackbridge.yaml
```

Socket Mode needs no public URL, so the bridge runs on a laptop or on any VM.

## Run as a macOS service

`run-service.sh` reads both Slack tokens from the login Keychain and starts the bridge;
`deploy/com.orch.slackbridge.plist` is a LaunchAgent for it: it starts at login and is restarted
when it exits (30 s apart). Install once:

```sh
security add-generic-password -U -a "$USER" -s slack-orch-bot -w "xoxb-…"
security add-generic-password -U -a "$USER" -s slack-orch-app -w "xapp-…"
cd cmd/slackbridge && go build -o slackbridge .
sed "s#__HOME__#$HOME#g" deploy/com.orch.slackbridge.plist > ~/Library/LaunchAgents/com.orch.slackbridge.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.orch.slackbridge.plist
```

| | |
|---|---|
| log | `tail -f ~/Library/Logs/slackbridge/slackbridge.log` |
| status | `launchctl print gui/$(id -u)/com.orch.slackbridge \| grep state` |
| restart (after a rebuild or a config change) | `launchctl kickstart -k gui/$(id -u)/com.orch.slackbridge` |
| stop | `launchctl bootout gui/$(id -u)/com.orch.slackbridge` |

A restart drops plans waiting for Run and questions waiting for a reply: they live in memory.

## Security

- **Slack text is untrusted task text:** it gets no more authority than a typed task (MVP.md §38).
- **Only `allowed_users`** can start a run.
- **Tokens:** read from the environment only. The config file holds variable names.
- **Changes reach a branch only through the orchestrator's own merge request** (§50). Merging stays with a person.
- **Log tails reach the whole channel,** not only `allowed_users`: the live progress and a failed
  run's tail are the orchestrator's stderr, which can quote the repository and test output. They
  pass the core's secret rules (`secretscan.Redact`) and the bridge's own token shapes first; map
  a project only to channels whose members may read its code.

## Tests

```sh
go test -race ./cmd/slackbridge/
```

`scripts/check.sh` runs them with the rest of the module. They cover message parsing, config validation, the argv of a local run, `env_command`, a fake
orchestrator, a fake GitLab, the allowlist, de-duplication, the per-project queue and approve before run.
