---
id: AC01
repo: orch
depends_on: []
jira: none
---
# AC01 — `acceptance` config, validation, the entry, the verdict table, the comments

**Size** M

## Goal

Read `specs/acceptance/SPEC.md` first. This task: SPEC §1, §2.3's exit table, §5, §6's texts: everything pure. Nothing runs yet (AC02).

## Files

- `internal/config/config.go` (and a new `acceptance.go` beside it): `acceptance {when.labels,
  project, instructions, check {command, timeout}, red_first, max_fixes}`, strict; defaults
  `timeout: 30m`, `red_first: true`, `max_fixes: 2`; bounds 1m..2h and 0..5; `when.labels`
  non-empty; `project` a `<group>/<path>`; `instructions` relative to the file, read at load, at
  most 16 KiB. A console run with `acceptance` is refused (`acceptance needs the listener`).
- `internal/app/listen.go` (`configFor` and its callers): the cross-checks that need the listener's
  config: `acceptance` needs `listener.pipeline` and `gitlab.api_token_env`; `project` under
  `gitlab.allowed_groups` and not the service's own; `when.labels` not the query label, the restart
  label, a key of `listener.labels.stages`, nor starting with a service or project prefix. A
  failure ends the ticket `blocked` with the reason, as a missing config does.
- `internal/listener/state.go`: `Entry.Acceptance {project, service, branch, sha, mr_iid, tests,
  phase (writing|checking), fixes}`, `MaxAcceptanceFixes`, strict validation on load.
- `internal/listener/acceptance.go` (new): `AcceptanceWanted(labels, when)`; `CheckVerdict(exit,
  timedOut) → green | red | report`; `TestID` parse and pattern (`<path>#<method>`); the comments
  (write step's end, red-first refusal, check red/report, the final one with both merge requests).
- Tests: every row of the exit table; `TestID` accepts and refuses; the label cross-checks; state
  round trip and an invalid entry refused; an older state loads.
- Docs: MVP.md §51 (a new section, the configuration in §51.2), `orchestrator.example.yaml`.

## Acceptance

- Without `acceptance` every config and state loads as before.
- Each cross-check of SPEC §1 is a config error naming the key.
- `scripts/check.sh` passes.
