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

## As built (2026-12-09)

- The new code is `internal/app/listen_check.go`. The tests' diff needs the commit the write run
  started from, which the entry did not keep: `listener.Acceptance` gained `base` (validated as a
  commit id, optional so an entry written before it loads), set by `afterWriteRun` beside `sha`.
- The service's run: after the write step `process` builds the part (`acceptanceTestsPart`) and
  writes the ticket's task file again (`writeTaskWith`) with `acceptance_tests {project, branch,
  diff}`, which `runTask` records as `task.source.acceptance_tests` (`domain.AcceptanceTests`,
  validated in the task file and on load of `run.json`: a listener's Jira task, never with
  `acceptance_write`). Investigate, implement and review get it after the ticket and its
  clarification (`action.writeAcceptanceDiff`, `action.fence`); the description stays the ticket's,
  so the decision, the clarify step and the branch name never see the diff. The diff is `git diff
  --no-renames base..sha` (two new read-only `repository` methods, `DiffNames` and `DiffCommits`):
  without renames, so a file on the tests' deny list is left out on both sides and named only;
  redacted by `secretscan`, made valid UTF-8, and cut at its end to `limits.prompt.max_diff_bytes`
  of the service's configuration and never above 256 KiB (`domain.MaxAcceptanceDiff`), which keeps
  the task file under its 2 MiB read limit beside an ordinary ticket. A diff that cannot be read ends
  the ticket `failed` before the service's run (`endBefore`, no attempt counted). The task's
  `limits.prompt` is applied by the listener, not by the stage prompts, so a resume gives the run the
  same text.
- The check: `watchOne`'s `green` on an entry in its `checking` phase (outside a review round) calls
  `startCheck`. A new ticket phase, `listener.PhaseChecking` (`watching` → `checking` → `finished`,
  `reviewing`, `watching` or `running`; it needs the pipeline, the service and the entry checking),
  marks the check in progress, so the pipeline pass does not pick the ticket while it runs and the
  status can list it. The check is a `startRun` in the tests' service (a slot, and the tests'
  service held for its length; no slot or a busy service is a later pass). The red-first check's body
  became `runCheckAt`, shared by both checks; the check's worktree is `acceptance-<KEY>`.
  `ORCH_ACCEPTANCE_ENV` is the merge request's `source_branch` from the same GitLab read that judged
  the pipeline; the key, the branch and each test are checked by pattern first
  (`checkValuesProblem`). A seam, `listenRunner.checkFn`, stands in for the check in tests.
- The verdict ends the ticket through `endWatchWith`, `endWatch` split so a caller gives the
  comment's body: `green` the merge request comment, the pipeline line and `AcceptanceDone` (the
  tests' merge request linked by its iid, or its branch when not known), `done` and, with
  `listener.review`, `reviewing`; `red` `AcceptanceRed` and `blocked`; `report` `AcceptanceReport` and
  `failed`, the reason Go's (`CheckReason`, or why the check could not start). A green pipeline with a
  note (`canceled`, `skipped`, `manual`, no pipeline) is `green` to the pipeline loop, so it is checked
  too, as SPEC §2.3 says.
- Beyond the task: the service's configuration is read again at the check; without `acceptance` the
  ticket ends `done` as before (SPEC §5's removal). A check cut off by the listener's stop decides
  nothing; `recoverChecking` takes the ticket back to `watching`, forgetting an outcome nothing of
  which was written, so the green pipeline runs the check again (SPEC §5); an outcome whose comment or
  transition was begun is written to its end by the watch. The output's tail is 64 KiB of each stream
  (`gitlab.TraceTail`, the pipeline loop's bound), redacted before the tail is taken, appended to the
  ticket's run (`logs/acceptance-check.{stdout,stderr}.log`, a header line per check); when the
  ticket's run is not known (after a fix run reset it) it is not kept, and a log line says so.
- Fixed on the way: a ticket that ended in a slot (a fix run's `endWatch`) was counted twice in the
  status's outcomes, once by `endWatch` and once when the slot was freed; `endWatchWith` now leaves
  the count to the slot.
- Not done here: the check after a review round's green pipeline (Q2) - a review round's watch ends
  as before, unchecked - and the fix run of a red check, which are AC04's to place; the comment at the
  write step's end (`AcceptanceWritten`) is still unused (AC05). The live check (SPEC §10) is the
  operator's.
- Tests: `listen_check_test.go` (each verdict's comment and transition with no output in it, the
  output kept in the run, the check's arguments and environment, a `report` pipeline and a removed
  section skipping it, the tests' slot and the status's `checking`, a branch refused by pattern, a cut
  check recovered and run again, an outcome begun written to its end, the diff's deny list and cut,
  the service's task file with the diff and without it in the description), `TestPrompts_AcceptanceDiff`
  in `internal/action`, `TestPhaseChecking` in `internal/listener`, `TestDiffNamesAndDiffCommits` in
  `internal/repository`. The full `scripts/check.sh` is the orchestrator's test step.

Run `b0913c66-569b-4852-b411-19d59bc900a5` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/acceptance/AC03` on `story/acceptance/AC02` @ ecd4be8, commit 4d6f800.
Cost $10.82. Implementation summary: Give the service run the tests' diff and check them after the pipeline.
Conflicts with spec/acceptance: none.
