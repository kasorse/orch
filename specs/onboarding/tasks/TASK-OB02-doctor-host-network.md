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

## As built

2026-12-03.

- `git`, `runs ignored`, `jira` and `gitlab` are the doctor's own steps in `runDoctor`
  (`internal/app/validate.go`), not in `configChecks`: `run` gains no step. `git` comes first,
  before the config is loaded and its credentials scrubbed; git keeps the full environment
  anyway (CLAUDE.md), so nothing a run would scrub reaches a process git would not get.
- `jira` and `gitlab` are added to the list only with `--network`. Without it they are not
  `skip` lines but absent, as SPEC §1.1 reads them; with it and no section they print nothing,
  like any check that does not apply.
- `gitlab` calls `CheckReadOnly`, not only `TokenSelf`: the same one GET, and it also refuses a
  token with a write scope, which `revise` and the listener would refuse at their start.
- `delivery` needs only `config` (not `git`, as SPEC §1.1's table has it): its secret-scan part
  needs no git. It takes the repository `git` found instead of opening it again; outside one its
  line says the remote was not checked. `runs ignored` is silent outside a repository.
- `check.applies` (`chain.go`) is asked before `needs`: `jira` and `gitlab` with `--network` and
  no section print nothing, even when `dependencies` failed, instead of a `skip`.
- `runs ignored` asks about `.orchestrator/runs/`, with the slash: before the first run the
  directory does not exist, and git matches a directory-only pattern (`.orchestrator/runs/`)
  against a missing path only when the path ends in one.
- `repository.Open` keeps git's stderr in its error, so the `git` warning outside a repository,
  or in one git refuses (another user's: `dubious ownership`), is git's own reason.
- `doctor --network`'s `/myself` and the token record are added to the scope lists of MVP.md §30
  and CLAUDE.md.
- The clients are the listener's (`newListenerJiraClient`, `newListenerGitLab`): the same
  constructors, redaction and `SetGitLabHTTPClient` hook. A Jira 401 names `JIRA_EMAIL` and
  `JIRA_API_TOKEN`, a GitLab 401 `gitlab.api_token_env`'s variable; the test asserts neither
  value is printed.
