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

## As built

2026-12-03.

- `internal/scaffold` imports only the standard library (its test imports `config`). `Detect(dir,
  getenv, home, goos)` stats the caches as well as reading the root, since a bind must exist;
  `Render(stacks, Options)` is pure and returns `ErrNoTestCommand` itself, so the refusal names
  the files looked for in one place.
- Binds are written `~/`-relative when under home, so the file is the same for everyone who
  commits it. The Go build cache is `$GOCACHE`, else `$XDG_CACHE_HOME/go-build`, else
  `~/.cache/go-build` (`~/Library/Caches/go-build` on macOS); the table said `~/.cache/go-build`.
- Off Linux the binds are written commented out: `Validate` refuses binds with `sandbox: none`.
- A single stack's checks keep their plain names (`build`, `vet`); `<stack>-<name>` only with
  several, as SPEC §2.1 says.
- The refusal of an existing file happens before anything is read, and the write uses `O_EXCL`:
  a file that appears in between is not overwritten either. `--stdout` skips the refusal (it
  writes nothing) and prints the summary on stderr, so stdout is the config alone.
- The `config` step now says that `orchestrator init` writes a missing config, for every command
  (it was left out of OB01, as `init` did not exist): the message still starts "failed to read
  config file", which `--output json` tests read.
- Golden files: 16 cases (every row, each lockfile, Go with and without caches, Go on macOS, Go
  with Node, `--test-command` with no stack and with a Node stack without `scripts.test`), each
  passing `config.Load` and `config.Validate`; regenerate with `go test ./internal/scaffold
  -update`. The integration test runs `init` itself: no stack refused, `--stdout`, the write, an
  existing file refused unchanged, and `doctor` naming `init` on a missing config.
