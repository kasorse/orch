---
id: PL02
depends_on: []
---
# PL02 — `listener.pipeline` config, phase `watching`, the verdict table, the comments

**Size** M

## Goal

SPEC §1, §3, §6, §7: everything pure. Nothing polls yet (PL03).

## Files

- `internal/config/listener.go`: `listener.pipeline {max_fixes, timeout}`, strict, defaults 2 and
  2h, bounds 0..5 and 10m..24h, needs `gitlab.api_token_env`.
- `internal/listener/state.go`: `PhaseWatching`, `CanAdvance` (running → watching → running |
  finished), `Entry.Pipeline`, `Writes.Watching`, validation.
- `internal/listener/pipeline.go` (new): `PipelineVerdict` and its table.
- `internal/listener/comment.go`: the watching comment, the "fixed in N extra commits" line, the
  report with the failed jobs.
- Tests: the table row by row; state round trip; an invalid `watching` entry refused.
- Docs: MVP.md §51 (config, phases, comments), `orchestrator.example.yaml`.

## Acceptance

- Without `listener.pipeline` the config and an older state load as before.
- `listener.pipeline` without `gitlab.api_token_env` is a config error naming the key.
- Every row of SPEC §3 has a test.
- `scripts/check.sh` passes.

## As built (2026-11-28)

- `config.ListenerPipeline {MaxFixes, Timeout}` with its defaults and bounds;
  `listenerPipelineProblems` is the cross-check with `gitlab.api_token_env`.
- `listener.PhaseWatching`, `listener.Watch` (`Entry.Pipeline`), `Writes.Watching`,
  `MaxPipelineFixes`. The watch stores no URL and no `sha`: the URL is built from the project and
  the iid, and SPEC §3 compares pipeline ids.
- The verdict is two functions, not SPEC §3's one: `PipelineVerdict(head, judged, waited,
  timeout)` answers `wait`, `green`, `failed` or `report`, and `Fixable(jobs)` picks the jobs a
  fix run is for. The jobs are a second GET, made only for a failed pipeline, so the caller
  (PL03) joins the two and applies `max_fixes`.
- The comments are in `internal/listener/pipeline.go`, next to the table, not in `comment.go`.
- MVP.md gets §51.15, which the next tasks extend; the configuration is in §51.2.
