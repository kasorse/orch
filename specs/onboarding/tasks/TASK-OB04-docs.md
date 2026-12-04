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

## As built

2026-12-04.

- The sections moved by a script, by line range, unchanged but for their links: a link to an
  anchor names the file the heading now lives in, a relative path gained `../`. Each file has a
  `#` title and keeps the README's `##`/`###` headings, so every anchor kept its name. Three
  headings that repeated their file's title were dropped (`## Configuration`, `### Exit codes and
  CI`) or renamed (`## Usage` became `## Commands`); four "above/below" references that now cross
  files became links.
- Where the sections went, beyond SPEC §3's list: Prerequisites, Building, "How a workflow is
  decided" (with clarify) and Limitations into `usage.md`; the claude and codex credential
  sections into `configuration.md`; "What is sent to Jev" and "What is sent to Jira" into
  `security.md`.
- `docs/security.md` opens with the new threat model (assets, adversaries, a table of guarantees
  with the mechanism, the MVP.md section and the live check in `test/security`, what is not
  guaranteed); the README's "What is not protected" list merged into "What is not guaranteed".
  The moved sections (the authority table, the guard, the sandbox, extensions, verify) follow as
  the reference.
- The link check is `test/docs` (a test-only package in the root module, so `scripts/check.sh`
  runs it): every relative link in the markdown git lists (tracked and untracked, not ignored)
  names a file that exists, and an anchor a heading of it (GitHub's slugs, code blocks and inline
  code skipped). It found no broken link before the move beyond two inline-code examples, which
  it now skips. Specs that cite "the README" by name (as history) are left as they are; no file
  linked to a README anchor.
- The other references: `orchestrator help` ("More: README.md and docs/"),
  `orchestrator.example.yaml` (two comments), MVP.md §35 and §51 (one each), and CLAUDE.md's rule
  that a task updates `docs/` with the README.
