---
id: PL05
depends_on: [PL04]
---
# PL05 — Integration scenarios and the changed invariants

**Size** S

## Goal

End to end against the fake Jira, the fake GitLab (with pipelines, jobs and traces) and the fake
CLIs: green at once; red, fixed, green; red after `max_fixes`; an infrastructure failure reported.

## Files

- `test/integration`: the fake GitLab's pipeline endpoints, the four scenarios.
- MVP.md: the section that summarises the feature; CLAUDE.md invariants and Out of scope; README;
  TODO.md R7 ticked.

## Acceptance

- The four scenarios pass; `scripts/check.sh` passes.
- The live check on the corporate GitLab is left to the operator and recorded in the README's
  `Status:`.

## As built (2026-11-28)

- `test/integration/listen_pipeline_test.go`, three scenarios, not four: green after a wait; red,
  fixed on the same merge request, green; red for a reason that is not the script, reported. "Red
  after `max_fixes`" is a unit test (`TestListenPipeline_FixesSpentIsReported`), as a second fix
  run would only repeat the first.
- The fake GitLab API of the revise scenarios serves `head_pipeline`, a pipeline's jobs and a job's
  trace; the fake remote's hook names the project from `merge-requests.project` when the file is
  there, so the merge request URL a run records is the remote's own project.
- MVP.md §51.15 is the feature's section (the cycle, the table, the fix run, not covered), §54.3
  the three calls, §54.7 the evidence; README, CLAUDE.md and `orchestrator.example.yaml` updated;
  TODO.md R7 ticked.
- The live check is the operator's (README `Status:`).
