---
id: SL01
repo: orch
depends_on: []
jira: none
---
# SL01 — `listener.slack` and `internal/slack`

**Size** M

## Goal

Read `specs/slack-listener/SPEC.md` first. This task: SPEC §1, §2. Nothing starts the client yet.

## Files

- `go.mod`: `github.com/slack-go/slack` (D1).
- `internal/config`: `listener.slack` (`ListenerSlack`), its validation, the literal token keys
  refused, `ValidateDependencies` (`Listener: true`), `CredentialEnvNames`.
- `internal/slack`: `slackPoster` and the Socket Mode loop of `feat/slackbridge` 866d272
  (`cmd/slackbridge/main.go`) moved behind `Client` (`Me`, `Listen`, `Post`, `PostButtons`,
  `Update`, `React`) and `Event` (SPEC §0.1),
  the error kinds in `internal/apperr` (`SlackError`); a test that it imports only `slack-go`,
  `domain`, `apperr` and the standard library, and one that no other package imports `slack-go`.
- `internal/app`: `listenerScrubEnv` names the two variables; `doctor --network` runs `auth.test`.
- `examples/slack-app-manifest.yaml` (`cmd/slackbridge/slack-app-manifest.yaml`, as is).
- Docs: MVP.md §30 and the start of §51.20 (config, Slack calls); CLAUDE.md (`internal/slack`'s
  isolation); `docs/configuration.md`; `orchestrator.example.yaml`.

## Acceptance

- The client's tests run against an `httptest` Web API and WebSocket server; no token appears in
  any error.
- Without `listener.slack` nothing changes.
- `scripts/check.sh` passes.

## As built (2026-12-09)

Run `25580e16-3261-41b2-bc17-4dbc2a7bfe08` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/slack-listener/SL01` on `spec/slack-listener` @ e537b21, commit bd9bb7f.
Cost $5.87. Implementation summary: Add listener.slack config and the internal/slack client.
Conflicts with spec/slack-listener: none.
