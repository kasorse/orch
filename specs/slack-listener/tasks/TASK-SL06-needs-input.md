---
id: SL06
repo: orch
depends_on: [SL05]
jira: none
---
# SL06 — The task needs more detail; the end-to-end scenario

**Size** M

## Goal

Read `specs/slack-listener/SPEC.md` first. This task: SPEC §7 and §8 (`needs_input`), and the
summary sections only the whole feature makes true.

## Files

- `internal/app/listen_slack.go`: `askMore`, `Force` and `Handle`'s thread reply from
  `feat/slackbridge` 866d272, on `SlackEntry` phases (SPEC §0.1); the questions with Run anyway; a reply in the thread (allowlist,
  the `Answer in the thread:` block, at most 3 rounds); Run anyway's task file with
  `clarify_override`; with `mode: approve`, both plan again.
- `test/integration`: SPEC §11's needs-input scenarios (`TestNeedsInputReplyAndForce`'s cases); one end-to-end scenario: a message, a
  question, a reply, a plan, Run, a merge request in the thread.
- Docs: MVP.md §51.19 complete; CLAUDE.md's listener paragraph and run artifacts; README.md.

## Acceptance

- An override run's `task.clarification` has `status: overridden` and `overridden_by`.
- `scripts/check.sh` passes.

## As built (2026-12-09)

Run `b5f9a55f-0e03-4c85-85d7-ff73743009a4` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/slack-listener/SL06` on `story/slack-listener/SL05` @ 23d641e, commit fbb9150.
Cost $6.25. Implementation summary: Add Slack needs-input flow: questions, thread replies, Run anyway.
Conflicts with spec/slack-listener: none.
