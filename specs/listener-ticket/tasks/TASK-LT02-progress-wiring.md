---
id: LT02
repo: orch
depends_on: [LT01]
jira: none
---
# LT02 — The listener keeps the progress comment

**Size** M

## Goal

Read `specs/listener-ticket/SPEC.md` first. This task: SPEC §1.2, §1.3.

## Files

- `internal/app`: the context's progress function (`withProgress`, called by
  `runObserver.StepStarted`); the per-ticket writer (latest value only, one request at a time);
  create with its intent in `process` and in the resume path; the end edit before the outcome
  comment; nothing without `listener.progress`.
- `test/integration`: SPEC §3's listener scenarios for progress.

## Acceptance

- Without `listener.progress` the fake Jira sees exactly the requests it sees today.
- A step never waits on Jira (the writer is not on the run's goroutine).
- `scripts/check.sh` passes.
