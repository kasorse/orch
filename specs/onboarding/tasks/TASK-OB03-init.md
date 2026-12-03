---
id: OB03
depends_on: []
---
# OB03 — `init`: detect the stack, write a config that passes `Validate`

**Size** M

## Goal

SPEC §2.

## Files

- `internal/scaffold` (new, standard library and `config` for the test only): `Detect(dir, env,
  home, goos)` → stacks; `Render(stacks, opts)` → bytes. Pure: reads files of `dir`, starts no
  process.
- `internal/app`: the `init` command, `--test-command`, `--stdout`, the refusal of an existing
  file (exit 2, nothing written), the printed summary; usage and help text.
- Tests: SPEC §2.3, golden files under `internal/scaffold/testdata/`.
- Docs: MVP.md §55.2; README Usage; `orchestrator.example.yaml` header (one line: `orchestrator
  init` writes a starting config).

## Acceptance

- Every golden output passes `config.Load` and `config.Validate`.
- `init` in a directory with `orchestrator.yaml` changes nothing and exits 2.
- `scripts/check.sh` passes.
