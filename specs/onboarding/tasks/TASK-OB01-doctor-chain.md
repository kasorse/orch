---
id: OB01
depends_on: []
---
# OB01 — `doctor`: one chain, two modes; `validate` a synonym; the ok/warn/fail/skip lines

**Size** M

## Goal

SPEC §1.1 checks 2–9, §1.2, §1.3, §1.4: the existing `validate` checks, reported all at once.

## Files

- `internal/app/app.go`: `loadAndValidateConfig` as named steps with prerequisites, walked in
  stop-at-first mode by every command and in record-and-continue mode by `doctor`; `runValidate`
  becomes `runDoctor`; `doctor` and `validate` dispatch to it; usage and help text.
- `internal/app/validate.go`: the delivery and Jev checks as steps.
- `internal/logging`: the check line (`ok|warn|fail|skip`, name, text, `→` remedy) and the
  summary line; golden files.
- Tests: the run mode stops at the first failing step and calls nothing after it; the doctor mode
  reports every independent failure and skips the dependent ones; exit code is the first
  failure's. Scenarios that assert `validate` output are updated.
- Docs: MVP.md §55.1 (new section), §7 (one sentence: `doctor` walks the same chain without
  stopping); README Usage (`validate` → `doctor`); CLAUDE.md fail-fast invariant (one sentence).

## Acceptance

- A config with a missing executable and a host whose bwrap probe fails reports both, exit 2.
- `story run` and `examples/ci` work unchanged.
- `scripts/check.sh` passes.

## As built (2026-12-03)

- The chain is `internal/app/chain.go`: `configChecks()` (config, dependencies, auth, sandbox,
  authorities, provider CLIs) walked by `walkChecks` with `stopAtFirst` true in
  `loadAndValidateConfig` and false in `runDoctor` (`validate.go`), which appends `delivery` and
  `jev model`. The claude and codex modes are one `auth` step, not two: splitting them would have
  changed the order of the original chain (codex's mode is resolved before claude's is applied).
- A missing config file keeps today's message: `orchestrator init` does not exist until OB03,
  which adds the hint.
- The error the doctor returns says only `N of M checks failed (see above)` and unwraps to the
  first failure (exit code, `errors.As`). Scenario tests that read a `validate` failure from the
  error (14, 24, org config, Jira config) read stdout instead.
- `checkProviderCLIs` takes a callback for an unverified CLI instead of the reporter;
  `checkValidateDelivery` returns its line. The validate-only reporter methods (`OrgConfig`,
  `ProviderCLIVersion`, `ConfigSection`, `JevModelServed`) were replaced by `Check` and
  `ChecksDone`.
- A check that does not apply (no real Jev, no routed CLI) prints nothing and is not counted.
- `--story-no-push`, `--claude-auth` and `--codex-auth` are accepted with `doctor` as with
  `validate`.
