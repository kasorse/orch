# PL06 — A requeued ticket goes on from its pipeline; a fix the guard stopped is `blocked`

Depends on: PL04.

## Why

PMC-3102 (2026-12-01): the fix run changed `.gitlab-ci.yml`, a protected path, and the ticket ended
`failed`. With the configuration changed there was no way on: a restart does nothing for a finished
ticket, and the ticket moved back to the queue starts a new run from the base branch, whose push
meets the branch of the open merge request. Other tools continue on an explicit signal in the
tracker (Renovate's rebase/retry checkbox, Prow's `/retest`, `argo retry`), and Temporal's
"resumable activity" does not end a workflow on a failure a person can settle.

## What

1. `internal/listener`: `ProtectedPaths(reason)` reads the paths out of the guard's failure reason
   (at most 3), `FixBlocked(paths)` is the note; `claimed → watching` is a legal phase move.
2. `afterFix`: a fix run stopped by the guard on protected paths ends the ticket `blocked` with
   that note, and `pipeline.fixes` is lowered again: the fix was never tried.
3. `process`: before the checkout, `continueWatch` takes a ticket whose last outcome was `failed`
   or `blocked` (or the `retry` of its own GitLab failure), which had a watch and no review, has no
   restart label, and whose merge request is still `opened`, back to `watching` with `judged`
   cleared. Anything else is a new run as before.
4. One scenario: blocked by the guard, requeued, fixed on the same merge request.
5. MVP.md §51.15, CLAUDE.md, README.md.

## As built

2026-12-01. As planned, with these choices:

- The guard's failure is recognised by its rendered message, as `exitFromFailure` recognises a
  provider's: `internal/listener` is pure and cannot import `action`; the scenario fails if the
  message changes.
- Only protected paths are `blocked`. A `policy.paths` failure and a secret scan stop stay
  `failed`; a requeue continues them all the same.
- An edited ticket continues too (the run-resume rule of §51.8 starts a new run for one): with the
  merge request open a new run could not push its branch.
- No new comment says the ticket goes on; the listener's log does.
- No config key: the requeue is the signal.
