---
id: AC04
repo: orch
depends_on: [AC03]
jira: none
---
# AC04 — The fix run, restart, retry and `ai-restart`

**Size** M

## Goal

Read `specs/acceptance/SPEC.md` first. This task: SPEC §4, §5, Q2, Q4: a red check starts a revise update run of the service's merge request; the
cycle survives a restart; a retry keeps the tests; `ai-restart` updates the tests' Draft merge
request.

## Files

- `internal/app/listen_pipeline.go` (`startFix`, `afterFix`): the acceptance fix with Go's
  requirement and the evidence (the check's tail, the tests' diff), `acceptance.max_fixes`; a fix
  that changed nothing → `blocked` with the run's summary; back to `watching` after a push.
- `internal/app/listen_review.go`: after a review run's green pipeline the check runs again; its
  verdict is said in the merge request (`reviewed(e)`), its fix counts in the round (Q2).
- `internal/app/listen_recover.go`: a write run resumed as any run; a check cut off runs again.
- `internal/app/listen.go`: a retry after the write step starts at the service's run with the
  recorded tests; `ai-restart` with an open tests' merge request → the write step is a revise update
  of it (Q4), with a closed one → a new run.
- Tests: `max_fixes` spent → `blocked`; the no-change fix → `blocked`; restart in each phase;
  retry; `ai-restart` both ways; a review round's check.

## Acceptance

- Acceptance fixes do not count in `listener.max_attempts` nor in `listener.pipeline.max_fixes`.
- `scripts/check.sh` passes.
