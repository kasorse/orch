---
id: RL02
depends_on: []
---
# RL02 — `listener.review` config, phase `reviewing`, the rules and the notes' texts

**Size** M

## Goal

SPEC §1, §4, §5, §6 (the texts), §7 (the notes): everything that needs no I/O.

## Files

- `internal/config/listener.go`, `validator.go`: `ListenerReview`, defaults, bounds, the cross-check.
- `internal/listener/state.go`: `PhaseReviewing`, `ReviewWatch`, `NoteWrite`, validation, transitions.
- `internal/listener/review.go` (new): `ReviewThreads`, `ReviewSettled`, `ReviewRequirement`,
  `ReviewCriteria`, the notes' texts.
- Docs: MVP.md §51.2, `orchestrator.example.yaml`.

## Acceptance

- A state file without `review` loads as before; a `reviewing` entry needs its review and service.
- No note text has a line that starts with `/`, whatever a model wrote.
- `scripts/check.sh` passes.

## As built (2026-11-29)

- The state type is `ReviewWatch`: `listener.Review` was taken by a comment helper.
- `ReviewCriteria` was added during RL04: `revise` makes one criterion of every line of a
  requirement, which for threads would have been one per note. `reviseRequest.Criteria` carries them.
- `reviewing → watching` is a legal transition too: a review run's push is watched after the notes
  are sent, from `reviewing`.
