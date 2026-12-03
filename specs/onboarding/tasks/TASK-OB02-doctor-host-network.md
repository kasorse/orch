---
id: OB02
depends_on: [OB01]
---
# OB02 — `doctor`: git, `.orchestrator/` ignored, `--network` (Jira, GitLab)

**Size** S

## Goal

SPEC §1.1 checks 1, 10, 11, 12.

## Files

- `internal/app`: the `git` and `runs ignored` steps; `--network` parsed for `doctor`/`validate`
  only; the `jira` step (`jira.Client.Myself`) and the `gitlab` step (`gitlab.Client.TokenSelf`:
  active, not revoked), built with the same constructors and redaction as `jira listen`.
- Tests: fake Jira and GitLab servers (`test/integration`): reached only with `--network`; a 401
  is `fail` naming the variable, never its value; no request without the flag.
- Docs: MVP.md §55.1, README Usage.

## Acceptance

- Without `--network` the doctor makes no request it did not make as `validate` before.
- `scripts/check.sh` passes.
