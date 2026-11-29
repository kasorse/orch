---
id: PL01
depends_on: []
---
# PL01 — `internal/gitlab`: `head_pipeline`, failed jobs, the trace's tail

**Size** S

## Goal

SPEC §2: the merge request's head pipeline, the failed jobs of a pipeline, the tail of a job's
log. Nothing calls them yet (PL03).

## Files

- `internal/domain/mergerequest.go`: `MergeRequest.Pipeline *Pipeline {ID, Status}`;
  `PipelineJob {ID, Name, Stage, AllowFailure, FailureReason}`.
- `internal/gitlab/pipeline.go` (new): `FailedJobs(project, pipelineID)`, `JobTrace(project,
  jobID)`; the tail (64 KiB, cut at a line start, valid UTF-8, ANSI escapes and section markers
  removed); `client.go`: `head_pipeline` decoded into `MergeRequest.Pipeline`.
- Tests: an `httptest` server per call; the tail of a long log; a job name outside the pattern;
  the GET-only and import boundary tests unchanged.
- Docs: MVP.md §54.3 (the three calls), CLAUDE.md's `internal/gitlab` line.

## Acceptance

- A merge request without `head_pipeline` decodes with `Pipeline == nil`; every existing test
  passes unchanged.
- A project outside `allowed_groups` is refused before any request, for both new calls.
- A trace larger than the tail keeps its end only and never more than 64 KiB.
- `scripts/check.sh` passes.

## As built (2026-11-28)

- `domain.Pipeline {ID, Status}` on `MergeRequest.Pipeline` (`json:"-"`: `run.json` does not change)
  and `domain.PipelineJob`; `gitlab.FailedJobs`, `gitlab.JobTrace`, `gitlab.JobURL`
  (`internal/gitlab/pipeline.go`).
- No 8 MiB bound on a trace (SPEC §2 named one): the body is streamed to its end with only the
  last 64 KiB held, and the attempt's 30 s timeout is the bound.
- The trace is not cut "at 64 KiB before cleaning, then at a line": a tail that filled the buffer
  drops its first, partial line after the escapes are removed.
- `getWithHeader` and `once` take the tail size; every other call passes 0 and keeps the 1 MiB
  refusal.
- The three calls were checked against docs.gitlab.com (2026-11-28); the page does not list
  `failure_reason`'s values (`script_failure` and `stuck_or_timeout_failure` appear in examples),
  nor the trace's content type. The live check is the operator's.
