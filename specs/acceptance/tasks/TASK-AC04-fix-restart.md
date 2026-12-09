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

## As built (2026-12-09)

- The fix run is not started in `startFix` itself but in two steps, so that only the loop's goroutine
  starts runs (CLAUDE.md: at most one run per service; dispatch checks the service, claims in Jira,
  then starts, without looking again). The red check makes it due (`dueAcceptanceFix`, in the
  check's goroutine): `fixes + 1`, `fixing`, the checked pipeline as `pipeline.judged`, the ticket
  `watching`, the check's slot given back. The loop's next pass (`watchOne`, the merge request still
  open) starts it (`startAcceptanceFix`) when the check's goroutine has left its slot (`inSlot`), a
  slot is free and no run is in progress in the service, else a later pass. `startCheck` got the same
  `inSlot` guard, for a fix given back to watching while its goroutine still holds the slot. An
  earlier version moved the check's slot to the service from the check's goroutine (`moveSlot`); the
  review found it could put two tickets in one clone and it is gone.
- The check's output waits in memory only (`checkTails`), never in the state; after a restart or with
  `--once` it is read back from the ticket's run, the last check in
  `logs/acceptance-check.{stdout,stderr}.log` after its header line (`keptCheckOutput`). With more
  than one slot the fix's output goes to `logs/<KEY>.<attempt>.acceptance-fix.<n>.log`, apart from the
  pipeline's fix runs, which are numbered after the attempts.
- The entry gained `acceptance.fixing` (only in `checking`, with a fix counted): set from the red
  check until the fix's run ends; while watching it means the fix is due, while running that
  `afterFix` and a restart's resume judge it as an acceptance fix. `startWatch`, the end of a watch
  (`endWatchWith`, a due fix whose merge request closed) and the end of a review round's watch clear
  it. The checked pipeline becomes `pipeline.judged`, so the check after a fix waits for the fix's own
  pipeline instead of checking the old deployment again (a provider outage clears it, as the pipeline
  loop's does).
- "Changed nothing" is a completed run without a commit whose `mr.skipped` is the commit's own
  reason for nothing to commit (`commitNothingChanged`, now a constant in `commit.go`): a change whose
  commit was skipped for another reason (an approval rule, a warning, no message, a changed baseline)
  is `failed` with that reason, not reported as a test contradicting the ticket. The summary is the
  last implement's `summary` (else `summary_short`), scrubbed, in the reason and the comment
  (`AcceptanceUnchanged`). A fix the guard stopped is `blocked` and not counted, as PL06 has it for the
  pipeline's fix.
- The evidence: the check's stdout and stderr, each its last 64 KiB redacted, then cut as a failed
  job's log is (6 KiB); the tests' diff as the service's run had it, its beginning kept
  (`reviseEvidence` gained `Max` and `Head`). The requirement and two review criteria are Go's
  (`listener.AcceptanceFixRequirement`, `AcceptanceFixCriteria`).
- Q2: `watchOne` sends a reviewed ticket's green pipeline to the check too; `endCheck` and the fix's
  ends say the verdict in the merge request (`ReviewAcceptance`, `ReviewAcceptanceUnchanged`,
  `ReviewNotDelivered`) through `endRoundWatchNote`, `endRoundWatch` split so a caller gives the note.
  No review round is counted for the fix.
- Restart: `recoverWriting` (`listen_recover.go`) finds the write run in the tests' service (`findRun`
  with the tests' merge request, so the Q4 update is found too), resumes it or takes its end
  (`recoverWrite`, holding the tests' slot), gives the tests' slot back, and a write step that ends
  well goes on to the service's run with the recorded `tasks/<KEY>.<n>.json` (`serviceTask`,
  `runService`, shared with `process`).
- Retry and `ai-restart`: `acceptancePlan` (`listen.go`). Beyond the task: `continueWatch` carries the
  tests too (a requeued ticket with its merge request open is checked again, its fixes kept, as the
  pipeline loop keeps its own); an earlier cycle's tests apply without the label until `ai-restart`
  (SPEC §2: the decision is kept for the ticket's life); and a write step that pushed and did not
  finish is updated like `ai-restart`'s, since a new run would fail on the existing branch.
- A requeue keeps the earlier tests (second review): `State.Begin` drops the entry's `acceptance`, so
  the claim carries the earlier one into the new entry (`carryAcceptance` in `dispatch`, with its
  service, a due fix cleared), and a ticket sent back before `acceptancePlan` decided (the tests'
  merge request unread, a checkout or Jira read that failed) is decided the same at the next pick.
  Once decided the entry records it at once (`decidedAcceptance`): the kept tests; for Q4's update,
  the tests as `writing` with their last checked commit and list, so a requeue after `ai-restart`'s
  label was removed (the tests' service busy) still updates the merge request; else none. Tests
  carried from another service are dropped when the service is named; `continueWatch` keeps only
  tests to check.
- Q4's update that completes having changed nothing (likely after `ai-restart` without an edit) is no
  longer "delivered nothing": `testsAt` takes the tests at the merge request's head the update started
  from. At the recorded commit the recorded tests are kept, red_first runs again, and the service's
  run starts; if the branch moved (a person's push) the run's list is checked at that head as a
  push's. `recoverWrite` judges such an end the same way after a restart.
- `AcceptanceRewriteRequirement(key, restarted)` says "was restarted" only after `ai-restart`; for a
  write step that pushed and did not finish it says the ticket is taken up again.
- Q4's update run (`rewriteAcceptance`) is a revise update whose task source carries
  `acceptance_write`, so it is asked for `acceptance_tests` and its review checks the list:
  `reviseRequest.acceptanceWrite` (listener only: without the listener's gitlab section `resolveRevise`
  refuses it, rather than dropping it; update mode only) and `run.json` validation accepting
  `acceptance_write` on a revise update that is not a review run. Its list is checked against the
  tests' first `base` to the pushed commit, so the earlier tests count; the branch and iid are the merge
  request's.
- Two seams for tests: `listenRunner.reviseFn` stands in for the revise runs (`runRevise`),
  `listenRunner.resumeFn` for `resumeRun` in a run a restart resumes (`resumeListenerRun`).
- Fixed on the way: `acceptanceTestsPart` read the services directory from the checkout; it uses the
  runner's, as the rest of the check does. The integration test
  `TestListen_APanicInOneRunLeavesTheOtherRunning` raced on a loaded machine (PAY-12 could fail
  while PAY-13 was still checking its service out, seen `claimed`, not `running`): PAY-12's hook now
  panics only once PAY-13's run has begun.
- Tests: `listen_acceptance_fix_test.go` (the fix made due and started on the next pass, its request
  and state; the loop alone starts it - not while the check still holds its slot, nor with the
  service busy - and its log file; after a restart the evidence read from the kept output; a push
  watched and checked on the next pipeline; `max_fixes` spent and 0; the no-change fix with the
  summary, and a change whose commit was skipped failed with its reason; the guard and the provider;
  a restart in each phase: a fix that never began, a fix run found and resumed and judged as an
  acceptance fix, a write run resumed that goes on to the service's run with the recorded task and
  the tests' diff while the tests' slot is free, the Q4 update run found by its merge request, a write
  run not found or decided; a review round's check green, red and with a fix; a retry that keeps the
  tests; `ai-restart` open, closed and unreadable - the unreadable one keeping the tests and updating
  at the next pick; a requeue after the label went still updating; an update that changed nothing
  keeping the tests, or checking the run's list at a moved head; the kept decision; `resolveRevise`
  with `acceptanceWrite`; the diff's evidence), `TestAcceptanceFixAndReviewTexts` (both rewrite
  wordings) and the `fixing` refusals in `internal/listener`, `TestValidateReviseSource_AcceptanceWrite`
  in `internal/persistence`.
- Gates: the test step of these runs is `scripts/check-changed.sh` (`go test ./...`); `go vet`,
  `gofmt -l` and the sharded integration run of the full `scripts/check.sh` are left to the operator,
  with the live check (SPEC §10) and `graphify update .` (CLAUDE.md), which a run cannot make.

Run `6b9a3fc5-95f6-4b0e-b454-6ec9240ef259` in orch: completed, 2 fix iterations, tests passed, review pass.
Branch `story/acceptance/AC04` on `story/acceptance/AC03` @ 4d6f800, commit fb58f44.
Cost $21.73. Implementation summary: Add the acceptance fix run, restart, retry and ai-restart update.
Conflicts with spec/acceptance: none.
