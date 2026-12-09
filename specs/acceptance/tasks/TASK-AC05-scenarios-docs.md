---
id: AC05
repo: orch
depends_on: [AC04]
jira: none
---
# AC05 — Integration scenarios, MVP.md section, CLAUDE.md invariants

**Size** S

## Goal

Read `specs/acceptance/SPEC.md` first. This task: The cycle of SPEC's PMC-1522 example end to end against fakes, and the documentation.

## Files

- `test/` scenarios with the fake Jira, the fake GitLab (two projects, pipelines) and a fake check
  command (a script that exits by a file): green first time; red then fixed; red past `max_fixes`;
  red-first refused; the fix run's objection; `report` from the check.
- MVP.md: the section completed; CLAUDE.md: the invariants (no call reads two repositories, the
  tests are never changed by a fix, the check is Go's command); README.md: the user-facing part.

## Acceptance

- Every scenario passes; `scripts/check.sh` passes.
- The live check (SPEC §10) is left to the operator, named in the README's status.
