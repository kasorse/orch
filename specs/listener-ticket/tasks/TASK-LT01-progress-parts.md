---
id: LT01
repo: orch
depends_on: []
jira: none
---
# LT01 — `jira.EditComment`, `listener.progress`, the progress texts and state

**Size** S

## Goal

Read `specs/listener-ticket/SPEC.md` first. This task: SPEC §1.1, §1.4, §1.5: the parts LT02 wires together.

## Files

- `internal/jira`: `EditComment(ctx, key, id, wiki)` — PUT, 200, an id that is not a number refused
  before the request; tests as `Comment`'s.
- `internal/config`: `listener.progress` (bool, default false).
- `internal/listener`: `Progress` (the value of §1.3), `ProgressBody(escape, p, signed)` and
  `ProgressEnded(...)`, golden texts; `Entry.Progress {comment, intent}`.
- Docs: MVP.md §51.17 (the comment, its rules), §30's Jira list, CLAUDE.md's listener scope,
  `orchestrator.example.yaml` (`listener.progress`), `docs/jira.md`.

## Acceptance

- An older state file loads unchanged; `scripts/check.sh` passes.
