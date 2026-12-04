---
id: LT04
repo: orch
depends_on: [LT03]
jira: none
---
# LT04 — An answer as the outcome

**Size** S

## Goal

Read `specs/listener-ticket/SPEC.md` first. This task: SPEC §2.3.

## Files

- `internal/listener`: `RunOutcome.Answered`, `Decide`'s row (`CommentAnswer`, `done`, counted),
  `Answer(escape, ...)` with the 24 KiB cut.
- `internal/app`: the answer read from the run (the dispatcher's final answer), redacted, in the
  comment; no watch or review for it.
- Tests: `Decide`, the body (golden, the cut), the integration scenario (an `ai-explain` ticket
  ends done with the answer, redacted).
- Docs: MVP.md §51.18 and §51's outcome table, `docs/jira.md`.

## Acceptance

- `scripts/check.sh` passes.

## As built (2026-12-04)

Run `78350b8d-20c9-4316-9a51-8513a05ed405` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/listener-ticket/LT04` on `story/listener-ticket/LT03` @ 896c03e, commit d75c767.
Cost $2.09. Implementation summary: Answer a ticket whose run has no development and mark it done.
Conflicts with spec/listener-ticket: none.
