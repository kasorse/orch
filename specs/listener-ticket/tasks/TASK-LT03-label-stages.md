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
