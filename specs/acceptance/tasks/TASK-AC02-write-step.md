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
