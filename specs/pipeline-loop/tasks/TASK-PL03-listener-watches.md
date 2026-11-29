---
id: PL03
depends_on: [PL01, PL02]
---
# PL03 — The listener watches: the poll, the first comment, `green`/`report`, restart

**Size** M

## Goal

SPEC §4, §7: a run that opened a merge request enters `watching`; each poll reads the pipeline and
ends the ticket `done` or `failed`. `fix` is treated as `report` until PL04.

## Files

- `internal/app/listen_pipeline.go` (new): enter `watching` after the run (the comment, intent
  first), the watch pass in the loop, `green`/`report` writes, a merged or closed merge request,
  `listener.pipeline` removed.
- `internal/app/listen.go`: `afterRun` and `recover` branch to it; the scope check at start.
- `internal/app/listen_status.go`, `embed.go`: `Status.Watching`.
- Tests: with a fake GitLab client; restart with a `watching` entry; a GitLab error leaves the
  entry watching.
- Docs: MVP.md §51 (the cycle), README, CLAUDE.md (the listener invariant, run artifacts).

## Acceptance

- A watching ticket holds no slot and no service.
- No write to Jira is repeated after a restart between its intent and its answer.
- `scripts/check.sh` passes.

## As built (2026-11-28)

- `internal/app/listen_pipeline.go`: `startWatch` (from `afterRun`, when the outcome would have been
  the merge request comment), `watchPass`/`watchOne` (in `serve`, before the poll), `endWatch`.
  The end goes through the existing `write`, with the comment's body handed over in `outcome.body`:
  no second copy of the intent-first writes.
- The run that opened the merge request is counted as an attempt when the watch starts, not when it
  ends.
- The note of an end is kept in the entry's `reason`, so a restart between the outcome and its
  writes still has it; the failed jobs are not kept, and a comment written after such a restart
  lists them only if the pipeline is still failed.
- The watch pass runs when the loop polls, so not while every slot is taken (SPEC §4 said "every
  poll"): a `shortcut:` comment in the code says when to give it its own timer.
- A merge request `locked` (being merged) ends the watch like `merged` and `closed`.
- `recover` needs no branch: a watching entry is picked up by the first pass.
- `Status.Watching` in `app.ListenStatus`, the public `Status` and `heartbeat.json` (`watching`);
  `examples/embed` exports `listener_watching`.
- The fix run is PL04: until then a failed pipeline with a fixable job is reported.
