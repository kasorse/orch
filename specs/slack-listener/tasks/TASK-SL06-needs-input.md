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
