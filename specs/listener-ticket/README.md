# Listener tickets: the run's progress in the ticket, a label that picks the stages

Status: **stopped** (0 of 4 tasks done)

| done | task | title | repository | depends on | jira | status | branch |
|---|---|---|---|---|---|---|---|
| [ ] | LT01 | `jira.EditComment`, `listener.progress`, the progress texts and state | orch | — | — | stopped | `story/listener-ticket/LT01` |
| [ ] | LT02 | The listener keeps the progress comment | orch | LT01 | — | pending | — |
| [ ] | LT03 | `listener.labels.stages` | orch | — | — | pending | — |
| [ ] | LT04 | An answer as the outcome | orch | LT03 | — | pending | — |

Run it with `orchestrator story run <this directory>` and follow it with `orchestrator story status <this directory>`.
This file is generated and rewritten whenever a status changes: edits are lost, the task files are the source.
