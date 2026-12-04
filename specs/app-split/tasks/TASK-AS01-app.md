---
id: AS01
repo: orch
depends_on: []
jira: none
---
# AS01 — `app.go` → args.go, providers.go, reports.go, tail.go

**Size** S

## Goal

Read `specs/app-split/SPEC.md` first. This task: SPEC §2's row for `app.go`, by SPEC §1's rules.

## Acceptance

SPEC §3.

## As built

2026-12-04. Whole declarations moved out of `app.go` (2475 lines before, 1146 after) into
`args.go` (304), `providers.go` (318), `reports.go` (215) and `tail.go` (557). No test and no
exemption list changed: none of the moved functions calls `os.Getwd` or `os.Chdir`.

How SPEC §2's row was read:

- `args.go`: "the story-task flag checks" is `checkStoryTaskFlags`. `checkNotAStory`, the story
  task's input and target checks (`readStoryTask`, `storyTaskSource`, `checkStoryTarget`) and
  `defaultConfigPath` stay in `app.go`.
- `providers.go`: with the named declarations go the helpers that sit among them, `urlHost`,
  `apiKey`, `apiPrices`, `apiHost` and `providerCLIRange` (the last two are called from
  `chain.go`).
- `tail.go`: "worktree helpers" is `checkWorktree`, `checkWorktreeFor`, `warnDirtyWorktreeRun` and
  `worktreeRel`; `configPattern` and `newSession` go with them, and `tailOptions` and
  `needsPreRunTest` with the tail.
- Everything the row does not name stays in `app.go`, `runOptions`, `limitsView`, `runObserver` and
  the review screen's functions included. No helper was moved under SPEC §2's only-caller rule.

References updated: `executeWorkflow` in CLAUDE.md and MVP.md §37 now names
`internal/app/tail.go`.

Gates: `scripts/check-changed.sh` (build, vet, the tests of `internal/app`, gofmt) passed in the
implement session; the full `scripts/check.sh` is the run's test step. `git diff --stat` was not
run there; the line counts above stand in for it. `TODO.md` is not in the run's worktree, so its
R12 entry is left to the operator.

### The run (story, 2026-12-04)

Run `a4e9389b-4f9e-48a0-a83c-a6ff0f5cb9c2` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/app-split/AS01` on `spec/app-split` @ 7191806, commit 2fd4092.
Cost $2.10. Implementation summary: Split app.go into args, providers, reports and tail files.
Conflicts with spec/app-split: none.
