# Splitting the largest files of `internal/app`

Status: **in progress** (1 of 3 tasks done; the owner's decision of 2026-12-04 is in SPEC.md §0).
TODO.md: R12.

| done | task | title | depends on |
|---|---|---|---|
| [x] | AS01 | `app.go` → `args.go`, `providers.go`, `reports.go`, `tail.go` | — |
| [ ] | AS02 | `listen.go` → `listen_outcome.go`, `listen_recover.go` | AS01 |
| [ ] | AS03 | `story_run.go` → `story_dispatch.go`, `story_finish.go` | AS02 |

## Ground rules

- Moves only (SPEC §1); behaviour, names and tests unchanged.
- Run after `specs/listener-ticket` lands, which edits `listen.go` and `app.go`: a move under a
  feature branch's edits is a conflict for nothing.
- Each task: the CLAUDE.md/MVP.md references to moved code, a tick here and in `TODO.md`, `## As
  built` in its task file. The gate is `scripts/check.sh`.
