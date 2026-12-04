# Splitting the three largest files of `internal/app`

Status: **completed** (3 of 3 tasks done)

| done | task | title | repository | depends on | jira | status | branch |
|---|---|---|---|---|---|---|---|
| [x] | AS01 | `app.go` → args.go, providers.go, reports.go, tail.go | orch | — | — | done | `story/app-split/AS01` |
| [x] | AS02 | `listen.go` → listen_outcome.go, listen_recover.go | orch | AS01 | — | done | `story/app-split/AS02` |
| [x] | AS03 | `story_run.go` → story_dispatch.go, story_finish.go | orch | AS02 | — | done | `story/app-split/AS03` |

Run it with `orchestrator story run <this directory>` and follow it with `orchestrator story status <this directory>`.
This file is generated and rewritten whenever a status changes: edits are lost, the task files are the source.
