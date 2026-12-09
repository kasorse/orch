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
- Docs: MVP.md §51.19 (approve); `docs/jira.md`.

## Acceptance

- Only Run resumes a planned run; Cancel, expiry and a second click never start one.
- `scripts/check.sh` passes.
