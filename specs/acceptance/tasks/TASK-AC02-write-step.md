---
id: AC02
repo: orch
depends_on: [AC01]
jira: none
---
# AC02 — The write step: the run in the tests' service, the Draft push, `acceptance_tests`, Go's check of the list, red first

**Size** L

## Goal

Read `specs/acceptance/SPEC.md` first. This task: SPEC §2.1, §3: a claimed ticket that wants acceptance first gets a listener run in the tests'
service; its push opens a Draft merge request; Go checks the listed tests and runs the check
against the environment without the change.

## Files

- `internal/app/listen.go` (`process`): after the claim, `AcceptanceWanted` → the tests' service
  (`listener.ServiceName(project)`), its checkout (`listen_checkout.go`) and its slot; the run with
  the tests' configuration; `Entry.Acceptance` written before it starts.
- `internal/app/listener_task.go`: the task's two more parts (the instructions as the operator's
  text; Go's rule of SPEC §2.1).
- `internal/domain/artifact.go`, `internal/action/implement.go`, `prompts.go`: the implement
  artifact's `acceptance_tests`, asked for only in a write run (golden files for both prompts);
  `recoverField` for it. `tests_added` stays file paths (`diffstat.go` reads them).
- `internal/action/review.go`, prompts: the write run's review gets the list and checks it against
  the diff (a changed test not listed: high).
- `internal/app` (where a run's result is accepted): §3's check of each entry against the run's
  diff and head; a wrong or empty list fails the step.
- `internal/app/deliver.go`: `merge_request.draft` for a write run's push.
- The red-first check: a worktree of the tests' clone at the pushed `sha`, `check.command` by Go
  (`execution.TestEnv`, the tests' `test.env_pass`, `test.sandbox`), `ORCH_ACCEPTANCE_TESTS` set,
  `ORCH_ACCEPTANCE_ENV` empty, `ORCH_TICKET`; exit 1 goes on, 0 is `blocked`, other is `failed`.
- `artifacts/acceptance-tests.json` in the write run's directory.
- Tests: a ticket without the label runs as today; the write run's task and prompts; the list
  refused when a path is not in the diff, a method not in the file, or the list is empty; the Draft
  option on the push; each red-first exit.

## Acceptance

- A write run that ends without a push ends the ticket as any run; no service run starts.
- No call of the write run sees the service's repository.
- `scripts/check.sh` passes.

## As built (2026-12-09)

- The write step is `internal/app/listen_acceptance.go`. `process` decides with `acceptanceFor`
  (the service's configuration loaded again, `listener.AcceptanceWanted` over the head's labels as
  claimed) and runs `writeAcceptance` after the ticket is fetched and rendered and the restart label
  removed, right before the service's run. A ticket whose earlier service run is resumed
  (`previousRun`) skips it: what a resume, a retry and `ai-restart` do with the tests is AC04's.
- The run is marked in its own record, not by a flag of the call: the task file gains
  `acceptance {instructions}` (`tasks/<KEY>.<attempt>.acceptance.json`, validated as UTF-8 of at most
  16 KiB), which `runTask` turns into `task.source.acceptance_write {instructions}` (validated on load
  of `run.json`: only on a listener's Jira task). Investigate, implement and review read it there, so a
  resume asks the same. Investigate gets the two parts too (it takes the task), beyond the task's list.
- The write run's investigate never gets `fetch_repository` (`executeInvestigate` checks
  `Source.WritesAcceptance`): with a `gitlab` section it would otherwise clone any linked project of
  the allowed groups, and the service's is one of them. That is what keeps the service's repository
  out of every call of the write run, beside the tests' clone and configuration.
- The bound of the instructions is one constant, `domain.MaxAcceptanceInstructions` (16 KiB), which
  `config.MaxAcceptanceInstructions` and the `run.json` validation both use.
- The slot: `listenRunner.tests` holds the tests' service for the ticket beside its own `runs` entry
  (`holdTests`/`releaseTests`, `holderLocked` sees both); one slot of `max_parallel`, two services.
  The tests' service busy puts the ticket back in the queue (`endInfra`), as a service named late does.
- `execute` was split into `runCall` (the call and its result) and `afterRun`; `afterRunIn(…, own
  false)` ends a write run that did not open its merge request as any run without recording it as
  the ticket's run (`run_dir` is derived from the ticket's service, and this run is the tests').
  Only a run without a created merge request goes there (`afterWriteRun`), so the tests' Draft is
  never watched or reviewed as the ticket's; one that opened it without a worktree, branch, base or
  commit to check at ends `failed` with Go's reason.
- The ticket's run and the write run both call `runListenerTask`, which is `runTask` unless a test
  sets `listenRunner.runTaskFn`: that is how `process` is tested without a provider.
- The list is read from the last completed implement (`Dispatcher.LastImplementation` after
  `Restore`), so implement is told to list every method of the run, earlier attempts included.
  `checkAcceptanceTests` takes the diff `worktree.base_ref..commit` (`DiffNumstat`) and the files at
  the commit (`ShowFile`); "occurs in the file" is the method's name as a whole word (`containsWord`:
  no ASCII letter, digit or `_` on either side). Beyond the task:
  more than 64 tests or one twice is refused, and the deny list is the tests' configuration's.
- The write step's end has no comment of its own yet (`AcceptanceWritten` is unused): a comment in
  the middle of a cycle needs an intent of its own, and the ticket's cycle writes one outcome comment.
  The tests are in the log line and, at a refusal, in the outcome's comment. Left to AC03/AC05.
- Red first: a failed outcome (any exit but 0 and 1, a timeout, a check that did not start, a
  worktree or sandbox that cannot be made) carries Go's reason in the comment, and the check's
  output goes, redacted, to the write run's `logs/acceptance-red-first.*` instead of the comment
  (SPEC §7 keeps log text out of Jira). Every end after the push counts an attempt. The check's
  worktree is `<run-id>.acceptance` beside the runs' worktrees, under their lock. Under the tests'
  `test.sandbox: bwrap` the check has no network, as `test.command` has none: a check that reaches
  an environment needs `test.sandbox: none` in the tests' configuration (the live check, SPEC §10).
- A write run cut off by the listener's stop is marked interrupted like any run; finding it again in
  the tests' service on restart is AC04's.
- Tests: `listen_acceptance_test.go` (the list's refusals, each red-first exit and the timeout, the
  check's environment, the Draft option, the task file's part, a ticket without the label, the
  tests' slot, a write run without a push ending the ticket, a merge request without a worktree
  ending it failed and unwatched, the red-first refusal's comment, and `process` over bare
  repositories on disk: the write run first in the tests' clone with the tests' configuration and
  `Entry.Acceptance` saved before it, the service's run not started after it, a ticket without the
  label running as today without the tests' clone, a busy tests' service sending the ticket back to
  the queue); `TestExecuteInvestigate_NoFetchInTheAcceptanceWriteRun` in `internal/action`; the
  golden prompts `implement_acceptance` and `review_acceptance`. The end-to-end scenario with a fake
  GitLab and check command is AC05's.
- `scripts/check-changed.sh` (go build and go vet of every package, the tests of the changed ones,
  gofmt) passed in the run. The full `scripts/check.sh` (every package, `test/integration` and
  `test/docs` included) is the orchestrator's test step; the live check against PMC-1522 with
  sku-master and pim-qa (SPEC §10) is left to the operator.

Run `b2bc6a9e-2e90-41d8-9d91-56504657b118` in orch: completed, 1 fix iteration, tests passed, review pass.
Branch `story/acceptance/AC02` on `story/acceptance/AC01` @ ac2f40d, commit ecd4be8.
Cost $14.84. Implementation summary: Keep the service out of the acceptance write run and test its step.
Conflicts with spec/acceptance: none.
