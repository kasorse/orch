# Listener tickets: progress in the ticket, a label that picks the stages

Status: **planned** (0 of 4 tasks done; the owner's decisions D1–D4 of 2026-12-04 are in SPEC.md
§0). TODO.md: R9, R10.

| done | task | title | depends on |
|---|---|---|---|
| [ ] | LT01 | `jira.EditComment`, `listener.progress`, the progress texts and state | — |
| [ ] | LT02 | The listener keeps the progress comment: the run's step hook, create, edit, end | LT01 |
| [ ] | LT03 | `listener.labels.stages`: config, `listener.Stages`, the task file, the manual run | — |
| [ ] | LT04 | An answer as the outcome: `Decide`'s row, the answer comment | LT03 |

## Ground rules

- `SPEC.md` is the design; MVP.md gets its sections (§51.17, §51.18) from the tasks as they build
  their parts.
- Without `listener.progress` and `listener.labels.stages` nothing changes: every existing test
  passes unchanged, and an older state and task file load as before.
- The run never learns of Jira: it calls a function from its context. `internal/listener` stays
  pure; HTTP stays in `internal/jira`.
- Each task: its MVP.md/CLAUDE.md/README.md and `docs/`/`orchestrator.example.yaml` part, a tick
  here and in `TODO.md`, `## As built` in its task file. The gate is `scripts/check.sh`.
