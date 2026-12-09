# Acceptance: the ticket's tests in another repository, written first, run against the deployed change

Status: **built, waiting for the operator's gates** (approved 2026-12-09), 3 of 5 tasks ticked (AC01,
AC02, AC03, 2026-12-09); AC04 and AC05 are built (their As built) and wait for the operator's full
`scripts/check.sh` (`go vet`, `gofmt -l`, the sharded integration run), which their runs' test step
(`scripts/check-changed.sh`) does not make. Left to the operator as well: the live check of SPEC.md
§10 (PMC-1522 with sku-master and pim-qa: the feature environment reachable from the listener's pod,
`deploy:dev:branch` ending after the rollout, the time of one check iteration) and `graphify update .`.
The owner's decisions O1–O8 and answers Q1–Q5 (the author's proposals, confirmed) are in SPEC.md §0.
TODO.md: R13 (no `TODO.md` in this checkout).

| done | task | title | depends on |
|---|---|---|---|
| [x] | AC01 | `acceptance` config, validation, the entry, the verdict table, the comments | — |
| [x] | AC02 | The write step: the run in the tests' service, the Draft push, `acceptance_tests`, Go's check of the list, red first | AC01 |
| [x] | AC03 | The service's run with the tests' diff; the check after the green pipeline | AC02 |
| [ ] | AC04 | The fix run, restart, retry and `ai-restart` | AC03 |
| [ ] | AC05 | Integration scenarios (fake GitLab, a fake check command), MVP.md section, CLAUDE.md invariants | AC04 |

## Ground rules

- `SPEC.md` is the design; MVP.md gets its section from the tasks as they build their parts.
- Without `acceptance` in a service's configuration nothing changes: every existing test passes
  unchanged, and a state file without an acceptance entry loads as before.
- No call reads two repositories (MVP.md §48.8): the tests reach the service's run as text.
- `internal/listener` stays pure; `internal/gitlab` stays GET only.
- Each task: its MVP.md/CLAUDE.md/README.md/`orchestrator.example.yaml` part, a tick here and in
  `TODO.md`, `## As built` in its task file. The gate is `scripts/check.sh`.
- The live check (PMC-1522 with sku-master and pim-qa, SPEC.md §10) is the operator's gate.
