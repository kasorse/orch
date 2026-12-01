# Pipeline loop: the listener fixes the red pipeline of its own merge request

Status: **completed** (6 of 6 tasks done, PL06 2026-12-01; PL01–PL05 2026-11-28; spec approved 2026-11-28, owner's answers
P1–P6). Left to the operator: the live check on the corporate GitLab (a real merge request with a
red pipeline; `failure_reason` and the trace's form were taken from the documentation only).
Nothing under `bench/` changed. What was built differently from SPEC.md is in each task's As built;
MVP.md §51.15 holds the result.
TODO.md: R7.

| done | task | title | depends on |
|---|---|---|---|
| [x] | PL01 | `internal/gitlab`: `head_pipeline`, failed jobs, the trace's tail | — |
| [x] | PL02 | `listener.pipeline` config, phase `watching`, the verdict table, the comments | — |
| [x] | PL03 | The listener watches: the poll, the first comment, `green`/`report`, restart | PL01, PL02 |
| [x] | PL04 | The fix run: `reviseRequest.Evidence`, the prompts, back to `watching` | PL03 |
| [x] | PL05 | Integration scenarios, MVP.md section, CLAUDE.md invariants | PL04 |
| [x] | PL06 | A requeued ticket goes on from its pipeline; a fix the guard stopped is `blocked` | PL04 |

## Ground rules

- `SPEC.md` is the design; MVP.md gets its section from the tasks as they build their parts.
- Without `listener.pipeline` nothing changes: every existing test passes unchanged, and a state
  file without a `watching` entry loads as before.
- `internal/gitlab` stays GET only and imports only `domain`, `apperr` and the standard library;
  `internal/listener` stays pure. Both are enforced by the existing tests.
- Each task: its MVP.md/CLAUDE.md/README.md/`orchestrator.example.yaml` part, a tick here and in
  `TODO.md`, `## As built` in its task file. The gate is `scripts/check.sh`.
- The live check (a real red pipeline on the corporate GitLab) is the operator's gate, recorded
  here in `Status:`.
