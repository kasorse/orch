# Slack listener: a message in Slack becomes a run of the Jira listener

Status: **completed** (6 of 6 tasks done)

| done | task | title | repository | depends on | jira | status | branch |
|---|---|---|---|---|---|---|---|
| [x] | SL01 | `listener.slack` and `internal/slack` | orch | — | — | done | `story/slack-listener/SL01` |
| [x] | SL02 | The pure parts: parsing, the entry, the texts | orch | SL01 | — | done | `story/slack-listener/SL02` |
| [x] | SL03 | The run: the Slack source, Run anyway, a plan without a question | orch | SL02 | — | done | `story/slack-listener/SL03` |
| [x] | SL04 | The listener takes Slack tasks (`mode: auto`) | orch | SL03 | — | done | `story/slack-listener/SL04` |
| [x] | SL05 | Approve: the plan, Run and Cancel | orch | SL04 | — | done | `story/slack-listener/SL05` |
| [x] | SL06 | The task needs more detail; the end-to-end scenario | orch | SL05 | — | done | `story/slack-listener/SL06` |

Run it with `orchestrator story run <this directory>` and follow it with `orchestrator story status <this directory>`.
This file is generated and rewritten whenever a status changes: edits are lost, the task files are the source.
