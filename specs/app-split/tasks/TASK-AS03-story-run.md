---
id: AS03
repo: orch
depends_on: [AS02]
jira: none
---
# AS03 — `story_run.go` → story_dispatch.go, story_finish.go

**Size** S

## Goal

Read `specs/app-split/SPEC.md` first. This task: SPEC §2's row for `story_run.go`, by SPEC §1's rules.

## Acceptance

SPEC §3.

## As built

2026-12-04. Whole declarations moved out of `story_run.go` (1792 lines before, 829 after) into
`story_dispatch.go` (611) and `story_finish.go` (383). No test and no exemption list changed: none
of the moved functions calls `os.Getwd` or `os.Chdir`.

How SPEC §2's row was read:

- `story_dispatch.go`: "the dispatch loop" is `childJob` (with `closeLog`), `childEnd`,
  `dispatchLoop` (with `draining` and `ended`) and `dispatchAll`; then `fill`, `prepare`,
  `prepareDispatch`, `prepareResume`, `launch`, `settle`, `settleEnd`, `settleBlocked` and
  `conclude`.
- `story_finish.go`: `complete`, `writeAsBuilt`, `asBuilt`, "the hints" (`hints`,
  `hintMissingMR`, `runFailureHints`, `fixCauseHint`, `blockedHints`), `stopAll` and `finish`.
- Moved under SPEC §2's only-caller rule to `story_dispatch.go`: `slots` (called by
  `dispatchAll`), `nextReady` and `liveCostUSD` (by `fill`), `executionsCostUSD` (by
  `liveCostUSD`), `missingMR` (by `conclude`), `openLog` (by the two `prepare*`),
  `pickSettledRun`, `noteUnreadable`, `runCostUSD`, `mapRunStatus` and `runDetail` (by `settle`).
- Moved under the same rule to `story_finish.go`: `readMR` (by `complete`), `heldByStop` (by
  `stopAll`), `listSome` (by `fixCauseHint`), `fileExists` and `implementSummary` (by functions of
  that file only).
- Everything else stays in `story_run.go`, `reconcile`, `applyRetry`, `checkLiveRuns`,
  `withoutMR`, `loadRun`, `pickStoryRun`, `foundRunDir`, `readBranch` and `reportUnreadable`
  included.

References: CLAUDE.md and MVP.md name no `story_run.go` declaration with its file, so neither
changed. Older specs and task files that name `story_run.go` are left as the record of their time.

Gates: `scripts/check-changed.sh` and the `gofmt` check passed in the implement session. `go build
./...`, `go vet ./...` and the full `scripts/check.sh` were not run there as commands of their own.
`git diff --stat` was not run; the line counts above stand in for it. `graphify update .` was not
run. `TODO.md` is not in the run's worktree, so its R12 entry is left to the operator.

### The run (story, 2026-12-04)

Run `f1c64add-9024-47f9-92b3-74872e39e71c` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/app-split/AS03` on `story/app-split/AS02` @ 7f5a9a7, commit cd5cb01.
Cost $1.44. Implementation summary: Split story_run.go into dispatch and finish files.
Conflicts with spec/app-split: none.
