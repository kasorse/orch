---
id: RL04
depends_on: [RL03]
---
# RL04 — Integration scenarios, MVP.md section, CLAUDE.md invariants

**Size** M

## Goal

The loop end to end against the fakes, and the documentation of the whole feature.

## Files

- `test/integration/listen_review_test.go` (new); the fake GitLab API serves discussions and
  members and takes notes (`revise_test.go`); `listenOptions.review`.
- MVP.md §51.16, §30; CLAUDE.md; README.md (with the steps to turn it on); TODO.md R8.

## Acceptance

- A Developer's thread ends as a new commit on the same merge request and a reply that names it.
- `scripts/check.sh` passes.

## As built (2026-11-29)

- Two scenarios: the comment answered on the same merge request (a guest's comment ignored first,
  the same note not answered twice, the merge ending the reviewing), and the listener refusing to
  start without the `api` scope. Not end to end: the unclear comment, the spent rounds and the red
  pipeline after a review run, which the unit tests of `internal/app` cover with fakes.
- The live check on the corporate GitLab is left to the operator (README `Status:`).
