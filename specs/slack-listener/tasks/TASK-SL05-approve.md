---
id: SL05
repo: orch
depends_on: [SL04]
jira: none
---
# SL05 — Approve: the plan, Run and Cancel

**Size** M

## Goal

Read `specs/slack-listener/SPEC.md` first. This task: SPEC §6 and §8 (`planned`).

## Files

- `internal/app/listen_slack.go`: `approve.go`'s flow from `feat/slackbridge` 866d272 (`plan`,
  `Decide`), its maps replaced by `SlackEntry` phases (SPEC §0.1); the plan run (`ModePlan`, approval given), the plan message
  with buttons, the `block_actions` handler (Run, Cancel, second click, outsider), the resume
  under a slot, the expiry.
- `test/integration`: SPEC §11's approve scenarios (`TestBridgeApproveBeforeRun`'s cases) and a restart with a planned entry.
- Docs: MVP.md §51.20 (approve); `docs/jira.md`.

## Acceptance

- Only Run resumes a planned run; Cancel, expiry and a second click never start one.
- `scripts/check.sh` passes.

## As built (2026-12-09)

Run `ea3fd16a-fe45-4348-a8ee-d664a8a0b6cb` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/slack-listener/SL05` on `story/slack-listener/SL04` @ 78e26fc, commit 23d641e.
Cost $5.36. Implementation summary: Add Slack approve mode: plan with Run and Cancel, click, expiry.
Conflicts with spec/slack-listener: none.
