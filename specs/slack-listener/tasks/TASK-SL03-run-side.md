---
id: SL03
repo: orch
depends_on: [SL02]
jira: none
---
# SL03 — The run: the Slack source, Run anyway, a plan without a question

**Size** M

## Goal

Read `specs/slack-listener/SPEC.md` first. This task: SPEC §3.4, §6 step 1, §7.2: what the run
needs. No Slack call; the listener does not use it yet.

## Files

- `internal/domain`: `TaskSourceSlack`, `TaskSource.Slack {channel, ts, user}`;
  `ClarityOverridden`, `Clarification.OverriddenBy`.
- `internal/app/listener_task.go`: `slack`, `clarify_override`; `key` or `slack` required;
  `listenerTaskSource` for both kinds.
- `internal/classification`: `ClarifyLoop` gets the override; an unclear re-check then proceeds
  with status `overridden`.
- `internal/app`: a run in `ModePlan` whose caller gives the approval in advance (a
  `tailOptions` field; `review` in `app.go`, the plan branch in `tail.go`), reachable only from
  `runTask`'s in-process callers.
- `internal/report`: `decisions calibrate` counts `overridden` as unclear.
- Docs: MVP.md §49 (`overridden`), §37 (a planned listener run resumes), CLAUDE.md (run
  artifacts: `task.source.slack`, `overridden_by`).

## Acceptance

- `run` has no flag for the override; a config cannot set it.
- A run with `clarify_override` and an unclear task completes its decision; without it the same
  task stops `task needs input` as today.
- `scripts/check.sh` passes.
