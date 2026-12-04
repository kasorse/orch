---
id: AS02
repo: orch
depends_on: [AS01]
jira: none
---
# AS02 — `listen.go` → listen_outcome.go, listen_recover.go

**Size** S

## Goal

Read `specs/app-split/SPEC.md` first. This task: SPEC §2's row for `listen.go`, by SPEC §1's rules.

## Acceptance

SPEC §3.

## As built

2026-12-04. Whole declarations moved out of `listen.go` (2124 lines before, 1391 after) into
`listen_outcome.go` (506) and `listen_recover.go` (260). No test and no exemption list changed:
none of the moved functions calls `os.Getwd` or `os.Chdir`.

How SPEC §2's row was read:

- `listen_outcome.go`: "the comment bodies" is `commentText`, `commentBody`, `queueStatus`,
  `scrubText`, `openPoints`, `assumedPoints`, `mergeRequestBody`, `failureBody`, `lastFailure`
  and `reviewLines` (`queueStatus` and `scrubText` are also called from other `listen_*.go`
  files). The `outcome` type goes with them, and `listenRunHook` with `SetListenRunHook`, its
  setter.
- `listen_recover.go`: the named declarations.
- Moved under SPEC §2's only-caller rule: `contained` (called by `execute`) and `transitionName`
  (by `write`) to `listen_outcome.go`, `boolRank` (by `recover`) to `listen_recover.go`.
- Everything else stays in `listen.go`, `configFor`, `writeTask`, `checkoutProblem`,
  `jiraProblem`, `endInfra`, `endBefore` and `endUnclaimed` included.

References: CLAUDE.md and MVP.md name no moved declaration with `listen.go`; MVP.md §53.5's
"supervisor loop of `listen.go`" is still there, so neither changed.

Gates: `scripts/check-changed.sh` and the `gofmt` check passed in the implement session; the full
`scripts/check.sh` is the run's test step. `git diff --stat` was not run there; the line counts
above stand in for it. `graphify update .` was not run. `TODO.md` is not in the run's worktree, so
its R12 entry is left to the operator.

### The run (story, 2026-12-04)

Run `353c7c65-abfb-4ae5-b54b-09bbc856ba27` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/app-split/AS02` on `story/app-split/AS01` @ 2fd4092, commit 7f5a9a7.
Cost $1.31. Implementation summary: Split listen.go into outcome and recovery files.
Conflicts with spec/app-split: none.
