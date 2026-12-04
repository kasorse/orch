# Splitting the three largest files of `internal/app`

TODO.md phase 7, R12. `app.go` (2469 lines), `listen.go` (2079) and `story_run.go` (1792) each hold
several subjects; finding the code of one means scrolling past the others, and every listener
change conflicts with every other. The features that last changed them (R4–R8) are done. This
spec moves code between files of the same package, along boundaries the code already has. Nothing
else changes.

## 0. The owner's decision (2026-12-04)

| | decision |
|---|---|
| D1 | R12 is done now, one file per task, behaviour unchanged. |

## 1. Rules

- Only `git mv`-like moves inside `internal/app`: whole declarations (functions, types, their
  comments) go to new files of the same package. No renaming, no signature change, no new
  abstraction, no edit inside a function body.
- One file per task and commit, so `git log --follow` and a review read it as a move: the diff of a
  task is deletions in the old file and the same lines added in the new ones.
- `TestRunPathsReadNoWorkingDirectory` (`listener_task_test.go`) lists files by name: a file that
  reads the working directory keeps its exemption under its new name, or the call stays where it is.
- CLAUDE.md and MVP.md name a few of these functions with their files (`executeWorkflow` in
  `internal/app/app.go`, `chain.go`); each task updates those references.

## 2. The cuts

| file | stays | new files |
|---|---|---|
| `app.go` | `Run`, `dispatch`, the working directory helpers, `runTask` | `args.go` (`cliArgs`, `parseArgs`, the story-task flag checks), `providers.go` (the credential modes, `checkProviderCLIs`, the API clients and skills, `newRegistry`), `reports.go` (`decisions report/calibrate`, `runs report`), `tail.go` (`session`, `executeWorkflow`, the pre-run test, restore point, baseline, sandbox and worktree helpers) |
| `listen.go` | `listen`, `listenRunner` and its state and slot methods, `run`/`serve`/`poll`/`dispatch`/`process` | `listen_outcome.go` (`execute`, `afterRun`, `write`, `moveTicket`, the comment bodies), `listen_recover.go` (`recover*`, `resume`, `ticketHash`, `previousRun`, `findRun`) |
| `story_run.go` | `storyRun`, `storyRunner`, `run`, `load`, the checks, `approve` | `story_dispatch.go` (the dispatch loop, `fill`, `prepare*`, `launch`, `settle*`, `conclude`), `story_finish.go` (`complete`, the As built, the hints, `stopAll`, `finish`) |

A task may move a helper to the file of its only caller, and says so in its As built.

## 3. Acceptance for every task

`go build ./...`, `go vet ./...`, `gofmt -l .` and `scripts/check.sh` pass; `git diff --stat` shows
the old file shrinking by about what the new ones add (moved lines, the new files' package clause
and imports); no test changes but a file name in an exemption list.
