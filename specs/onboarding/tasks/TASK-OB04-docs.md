---
id: OB04
depends_on: [OB01, OB02, OB03]
---
# OB04 — README as a quickstart, `docs/`, `docs/security.md`

**Size** M

## Goal

SPEC §3.

## Files

- `README.md`: the quickstart page.
- `docs/*.md`: the README's sections, moved; links fixed.
- `docs/security.md`: new, the threat model.
- Every link to a README anchor (`grep -rn 'README.md#' --include=*.md --include=*.go --include=*.yaml`):
  MVP.md, CLAUDE.md, `orchestrator.example.yaml`, `examples/`, `specs/`, error messages in code.
- MVP.md §55.3 (where the user documentation lives); CLAUDE.md (the docs/ folder in one line).

## Acceptance

- No link in the repository points to a README anchor that no longer exists (a check script or
  test over the markdown files).
- The quickstart fits one screen-page: install → `init` → `doctor` → first `run`.
- `scripts/check.sh` passes.
