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

## As built (2026-12-09)

- `config.AcceptanceConfig` (`internal/config/acceptance.go`) is flat (`Labels`, `Project`,
  `Instructions`, `InstructionsText`, `CheckCommand`, `CheckTimeout`, `RedFirst`, `MaxFixes`) behind
  a strict `UnmarshalYAML` of the nested keys; `TestsService()` is the project's last segment (A2).
  `validateAcceptance` is part of `config.Validate`; besides the bounds of the task it refuses more
  than 16 labels and a label Jira would not take, and requires `check.command`.
- `instructions` is read by `config.Load` (so by `LoadLayered` and every caller): an absolute path,
  a missing file, a directory, more than 16 KiB or text that is not UTF-8 (or holds a NUL) is a
  config error at load, not a `Validate` problem, because the text is needed from the load on.
- The listener's cross-checks are a pure function in `config`, `AcceptanceListenerProblems(a,
  listenerCfg, service, project)`, so each is tested there and names its key. `listen.go` calls it
  through `acceptanceProblem`, in `process` after `configFor`, and ends the ticket `blocked`
  (`endBefore`, no attempt counted). `configFor` itself is unchanged, and the check is made only
  where a ticket's run starts: the fix, review and recovery paths continue a ticket that passed it
  (AC03/AC04 decide what a changed configuration does to them). The ref prefix is refused as a
  label prefix too, as `listener.labels.stages` does. "The service's own project" is the ticket's
  `gitlab:` project or, when the labels name none, a project whose last segment is the service.
  The listener loads the service's file with `config.Load`; one that does not load is left to the
  run, which reports it as before.
- The console refusal is `consoleAcceptance` in `runTask`, right after the fail-fast chain: a run
  is the listener's when it has its task (`listenerIn`) or is its fix or review run (a
  `reviseRequest` carrying the listener's `gitlab` section). `run`, `run --jira`, a story task and
  `orchestrator revise` are refused with a config error (exit 2). `resume` does not check it: it
  cannot tell who started the run, and a run started under such a configuration was the listener's.
  `doctor`/`validate` accept the section.
- `listener.Acceptance` lives in `acceptance.go`, next to the functions; the entry is validated in
  `Entry.validate`. Beyond the task: the tests' service must not be the ticket's own, a plan has no
  entry, at most 64 tests (`MaxAcceptanceTests`), no test twice, `sha` 40 or 64 hex digits, and
  `checking` needs the branch, the `sha` and a test.
- The test path's pattern (not in SPEC §3, which gives only the method's): plain segments of
  letters, digits and `_ . + @ -`, no `.`/`..`, at most 512 bytes, so the `,`-joined value of
  `ORCH_ACCEPTANCE_TESTS` (`AcceptanceTestsValue`) is plain.
- `CheckReason` gives a `report` its Go-written sentence (the exit code or the timeout), so a
  comment never needs the check's output. The comments are `AcceptanceWritten`,
  `AcceptanceRedFirst`, `AcceptanceRed`, `AcceptanceReport` and `AcceptanceDone`, in
  `internal/listener/acceptance.go` (as the pipeline loop's are in `pipeline.go`), not in
  `comment.go`.
- `State.Begin` still forgets the entry at a new cycle; keeping the tests over a retry (SPEC §5) is
  AC04's.
- Docs: MVP.md §51.2 (the section in the service's configuration) and the new §51.19,
  `orchestrator.example.yaml` (with a test that loads its uncommented block), and a pointer and the
  state field in CLAUDE.md.

Run `90155bb0-fc7f-490b-839d-caa1b467497a` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/acceptance/AC01` on `spec/acceptance` @ 795a498, commit ac2f40d.
Cost $5.05. Implementation summary: Add acceptance config, state entry, check verdict and comments.
Conflicts with spec/acceptance: none.
