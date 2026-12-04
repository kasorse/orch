# Listener tickets: the run's progress in the ticket, a label that picks the stages

Status: **completed** (4 of 4 tasks done)

| done | task | title | repository | depends on | jira | status | branch |
|---|---|---|---|---|---|---|---|
| [x] | LT01 | `jira.EditComment`, `listener.progress`, the progress texts and state | orch | — | — | done | `story/listener-ticket/LT01` |
| [x] | LT02 | The listener keeps the progress comment | orch | LT01 | — | done | `story/listener-ticket/LT02` |
| [x] | LT03 | `listener.labels.stages` | orch | LT02 | — | done | `story/listener-ticket/LT03` |
| [x] | LT04 | An answer as the outcome | orch | LT03 | — | done | `story/listener-ticket/LT04` |

Run it with `orchestrator story run <this directory>` and follow it with `orchestrator story status <this directory>`.
This file is generated and rewritten whenever a status changes: edits are lost, the task files are the source.
