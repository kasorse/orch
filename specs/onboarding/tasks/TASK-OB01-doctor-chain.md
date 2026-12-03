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
