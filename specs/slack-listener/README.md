# Slack listener: a message in Slack becomes a run of the Jira listener

Status: **draft** (0 of 6 tasks done; A1–A8 of SPEC §0 wait for the owner)

| done | task | title | repository | depends on | jira | status | branch |
|---|---|---|---|---|---|---|---|
| [ ] | SL01 | `listener.slack` and `internal/slack` | orch | — | — | — | — |
| [ ] | SL02 | The pure parts: parsing, the entry, the texts | orch | SL01 | — | — | — |
| [ ] | SL03 | The run: the Slack source, Run anyway, a plan without a question | orch | SL02 | — | — | — |
| [ ] | SL04 | The listener takes Slack tasks (`mode: auto`) | orch | SL03 | — | — | — |
| [ ] | SL05 | Approve: the plan, Run and Cancel | orch | SL04 | — | — | — |
| [ ] | SL06 | The task needs more detail; the end-to-end scenario | orch | SL05 | — | — | — |

Run it with `orchestrator story run <this directory>` and follow it with `orchestrator story status <this directory>`.
This file is generated and rewritten whenever a status changes: edits are lost, the task files are the source.
