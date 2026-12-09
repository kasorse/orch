# Acceptance: the ticket's tests in another repository, written first, run against the deployed change

Status: **built** (approved 2026-12-09), 5 of 5 tasks done (2026-12-09); the full `scripts/check.sh`
passed on `spec/acceptance` the same day, then again after the follow-ups below. Left to the
operator: the live check of SPEC.md §10 (PMC-1522 with sku-master and pim-qa: the feature environment
reachable from the listener's pod, `deploy:dev:branch` ending after the rollout, the time of one check
iteration) and `graphify update .`. The owner's decisions O1–O8 and answers Q1–Q5 (the author's
proposals, confirmed) are in SPEC.md §0. TODO.md: R13.

Follow-ups of the tasks' reviews (2026-12-09, by hand after the story):

- The check runs only after a pipeline that succeeded: green by the verdict's table alone
  (`canceled`, `skipped`, none, still running) ends the ticket `failed`, no check (SPEC §2.3). A
  `manual` pipeline is checked (v0.5.9): sku-master's ends so on its environment's on_stop jobs.
- An acceptance label with a `listener.labels.stages` label is `blocked` before any run.
- The red-first check and the check load the tests' configuration as a run does: the org layer
  merged, then validated (`loadServiceConfig`).
- A check decided before a restart, its comment not yet written, writes the acceptance comment, not
  the pipeline's (`endDecidedCheck`).
- An acceptance fix that never began before a restart is not counted.
- A review round's acceptance fix that pushed nothing says so in the merge request in its own words
  (`ReviewAcceptanceFixNotDelivered`), not the review run's.
- The write step's end comments once (`AcceptanceWritten`, `writes.written`).
- The red-first worktree is `<run-id>.acceptance`, the check's `acceptance-<KEY>` (no doubled suffix).
- SPEC §2.1: a red-first exit other than 0 or 1 is `failed` with Go's reason, the output in the logs.

Left as is: a check's output is kept in the logs of the ticket's current run (after a fix, the fix
run's), and not kept when no run is known.

| done | task | title | depends on |
|---|---|---|---|
| [x] | AC01 | `acceptance` config, validation, the entry, the verdict table, the comments | — |
| [x] | AC02 | The write step: the run in the tests' service, the Draft push, `acceptance_tests`, Go's check of the list, red first | AC01 |
| [x] | AC03 | The service's run with the tests' diff; the check after the green pipeline | AC02 |
| [x] | AC04 | The fix run, restart, retry and `ai-restart` | AC03 |
| [x] | AC05 | Integration scenarios (fake GitLab, a fake check command), MVP.md section, CLAUDE.md invariants | AC04 |

## Ground rules

- `SPEC.md` is the design; MVP.md gets its section from the tasks as they build their parts.
- Without `acceptance` in a service's configuration nothing changes: every existing test passes
  unchanged, and a state file without an acceptance entry loads as before.
- No call reads two repositories (MVP.md §48.8): the tests reach the service's run as text.
- `internal/listener` stays pure; `internal/gitlab` stays GET only.
- Each task: its MVP.md/CLAUDE.md/README.md/`orchestrator.example.yaml` part, a tick here and in
  `TODO.md`, `## As built` in its task file. The gate is `scripts/check.sh`.
- The live check (PMC-1522 with sku-master and pim-qa, SPEC.md §10) is the operator's gate.

After v0.5.7 (2026-12-09): `test.env_pass` refuses credential-like names (hardening §6.2), so the
check could not get the dev database password SPEC §7 meant it to. `acceptance.check.env_pass` is the
check's own list (credentials allowed, never `test.command`'s; values redacted from its output).
