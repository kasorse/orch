---
id: RL03
depends_on: [RL01, RL02]
---
# RL03 — The listener reviews: the pass, the review run, the notes, restart

**Size** L

## Goal

SPEC §4–§8 in `internal/app`.

## Files

- `internal/app/listen_review.go` (new): the start check of the token, `reviewPass`/`reviewOne`,
  `startRound`, `afterReview`, `endRound`, `postNotes`, `endRoundWatch`.
- `internal/app/listen.go`: `write` ends a done ticket with a merge request in `reviewing`;
  `afterRun`, `recoverRunning`, `findRun` branch; `serve` calls the pass.
- `internal/app/listen_pipeline.go`: a watch after a review run writes nothing to Jira and counts
  no attempt.
- `internal/app/listen_status.go`, `embed.go`, `examples/embed`: `Status.Reviewing`.
- `internal/app/revise.go`: `reviseRequest.Criteria`.
- Unit tests with fakes.

## Acceptance

- A reviewing ticket holds no slot; a review run is no attempt and writes nothing to Jira.
- A note with an intent is never sent again.
- `scripts/check.sh` passes.

## As built (2026-11-29)

- "The first outcome is behind it" is `reviewed(e)`: `review.rounds > 0` or a round in progress.
  The pipeline code asks it in four places instead of carrying a second flag in the state.
- The pass reads every reviewing merge request at every poll, unbounded (a `shortcut:` comment
  says when to bound it), and like the pipeline pass it does not run while every slot is taken.
- A push is answered before its pipeline is watched; a listener killed between the two leaves the
  ticket `reviewing` and that one pipeline unwatched.
- The log file of a review run (`max_parallel` above 1) is `<KEY>.<attempts+round>.log`, which a
  pipeline fix's log may share; both append.
- No unit test starts a real review run (`startRound` with a checkout): RL04's scenario does.
