---
id: SL04
repo: orch
depends_on: [SL03]
jira: none
---
# SL04 — The listener takes Slack tasks (`mode: auto`)

**Size** L

## Goal

Read `specs/slack-listener/SPEC.md` first. This task: SPEC §3.3, §4, §5, §8 (`running`,
`queued`), §9, for `mode: auto`.

## Files

- `internal/app/listen_slack.go`: the client started in `listen` after `auth.test`; the event
  handler (allowlist, parse, the ticket of §3.3, the entry queued, `r.wake`); `slackPass` in
  `serve` before `poll`; `processSlack` (checkout, `configFor`, the task file, `runTask` in a
  slot); the outcome message with its intent; reactions.
- `internal/app/listen_progress.go`: the writer's sink for a Slack message beside Jira's.
- `internal/app/listen_recover.go`: Slack entries `running` and `queued`.
- `internal/app/listen_status.go`, `listen_retention.go`: Slack entries counted and forgotten.
- `test/integration`: a fake Slack (Web API and WebSocket); SPEC §11's scenarios for `auto`, the
  shared slot, the restart, the outsider, the scrubbed environment, and no request without
  `listener.slack`.
- Docs: MVP.md §51.20 (the loop, the slots, the restart), §53.5; README.md, `docs/jira.md`.

## Acceptance

- A Slack task and a ticket of one service never run at once.
- A step never waits on Slack (the progress writer is not on the run's goroutine).
- `scripts/check.sh` passes.

## As built (2026-12-09)

Run `518f74fb-f3e3-4d6b-ab92-61881b58867e` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/slack-listener/SL04` on `story/slack-listener/SL03` @ fa3c1be, commit 78e26fc.
Cost $11.77. Implementation summary: Run Slack tasks in the Jira listener's slots with mode auto.
Conflicts with spec/slack-listener: none.
