---
id: AC03
repo: orch
depends_on: [AC02]
jira: none
---
# AC03 — The service's run with the tests' diff; the check after the green pipeline

**Size** M

## Goal

Read `specs/acceptance/SPEC.md` first. This task: SPEC §2.2, §2.3: the service's run gets the tests' diff as fenced data; the pipeline loop's
`green` on such a ticket runs the check against the deployed branch and ends the ticket by its
verdict.

## Files

- `internal/app/listener_task.go`: the acceptance part of the service's task (`action.fence`,
  bounded by `limits.prompt`, the end cut), the diff read from the tests' clone between the base and
  the recorded `sha`.
- `internal/app/listen_pipeline.go` (`watchOne`, `endWatch`): `green` with `Entry.Acceptance` →
  phase `checking`; the check holds a slot of the tests' service; `ORCH_ACCEPTANCE_ENV` is the
  service's merge request source branch.
- The check's verdict: `green` → the final comment and `done` (then `reviewing` as today); `red` →
  AC04's fix (until then: `blocked` with the tests named); `report` → `failed`.
- The output's tail: `internal/secretscan` redaction, stored in the ticket's run directory, never in
  a comment.
- `internal/app/listen_status.go`: `Checking []string`.
- Tests: the diff fenced in the service's prompts and absent from the decision call; each verdict's
  comment and transition; a `report` pipeline skips the check; the check's environment variables.

## Acceptance

- Without `acceptance` the pipeline loop behaves as before (its tests unchanged).
- `scripts/check.sh` passes.
