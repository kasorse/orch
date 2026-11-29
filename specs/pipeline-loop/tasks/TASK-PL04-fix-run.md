---
id: PL04
depends_on: [PL03]
---
# PL04 — The fix run: `reviseRequest.Evidence`, the prompts, back to `watching`

**Size** M

## Goal

SPEC §5, §9: `fix` starts a revise update run with the failed jobs' logs as fenced, bounded,
redacted data; the run's push returns the entry to `watching`.

## Files

- `internal/app/revise.go`, `app.go`: `reviseRequest.Evidence`, `artifacts/revise-evidence-<n>.txt`,
  read back by a resume; `task.source.revise.pipeline`.
- `internal/action`: the evidence block in the stage prompts (golden files).
- `internal/app/listen_pipeline.go`: the fix run in a slot, its outcomes, `max_fixes`.
- Tests: the prompt holds the log inside a fence and no decision call sees it; a fix that changed
  nothing reports; `max_fixes` spent reports.
- Docs: MVP.md §54 (evidence), §51 (the fix run), CLAUDE.md.

## Acceptance

- The job log never reaches the decision provider, a Jira comment, `state.json` or a log line.
- A fix run is not counted in the ticket's attempts.
- `scripts/check.sh` passes.

## As built (2026-11-28)

- **The evidence is part of the task text**, not a fenced block of its own with an artifact file
  (SPEC §5): `reviseRequest.Evidence` is appended by `reviseEvidenceText` after the original task,
  so every stage gets it inside `action.taskBlock`'s delimited block with no prompt change, a
  resume reads it back with the task, and `run.json: task.description` records it. The cost: the
  decision provider and the clarify step see it too, which SPEC §5 said they would not. No golden
  file changed and `internal/action` was not touched.
- Each piece is redacted with `secretscan.Redact` and cut to its last 6 KiB (`maxReviseEvidence`),
  not bounded by `limits.prompt`.
- **The run takes the listener's `gitlab` section and client** (`reviseRequest.gitlab`, `client`):
  a service's configuration (often `listener.default_config`) has no `gitlab.api_token_env`, and
  without this every fix run would fail its dependency check. Only `resolveRevise` sees them.
- No `task.source.revise.pipeline` field: the requirement names the jobs.
- `afterFix` decides from `run.json` (`completed` with `mr.state: updated`), not the exit code.
  A fix cut by its provider goes back to watching with `judged` cleared, which SPEC §5 did not
  have; a fix run that never began (a stop between the entry and the run) does the same.
- At a fix's start the entry's `run_id` is cleared, and `findRun` finds the fix run by the merge
  request it revises; a watching entry therefore need not have a run (the state rule of PL02 was
  relaxed).
- Unit tests cover the outcomes of a fix run and the evidence text; the start of a fix run is
  covered end to end in PL05.
