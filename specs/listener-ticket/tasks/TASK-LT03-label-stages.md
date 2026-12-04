---
id: LT03
repo: orch
depends_on: [LT02]
jira: none
---
# LT03 — `listener.labels.stages`

**Size** M

## Goal

Read `specs/listener-ticket/SPEC.md` first. This task: SPEC §2.1, §2.2.

## Files

- `internal/config`: the table and its validation.
- `internal/listener`: `Stages(labels, table)` and the conflict's comment text.
- `internal/app`: the stages read in `process` (conflict → `endBefore` blocked), `stages` in the
  task file (absent when decided), passed to `runTask`.
- Tests: config refusals, `Stages`, the task file round trip, an integration scenario where a
  labelled ticket makes no classification request.
- Docs: MVP.md §51.18, `orchestrator.example.yaml`, `docs/jira.md`.

## Acceptance

- A ticket without such a label runs exactly as before; `scripts/check.sh` passes.

## As built (2026-12-04)

Run `4c7c0241-8e8c-4eed-9c14-2894d6d2ed80` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/listener-ticket/LT03` on `story/listener-ticket/LT02` @ d560b8f, commit 896c03e.
Cost $2.91. Implementation summary: Let a listener label pick a ticket's stages (listener.labels.stages).
Conflicts with spec/listener-ticket: none.
