# The Antigravity CLI (`agy`) as a provider

Status: **completed** (4 of 4 tasks done)

| done | task | title | repository | depends on | jira | status | branch |
|---|---|---|---|---|---|---|---|
| [x] | AG01 | `gemini` becomes `antigravity` (`agy`), still refusing every authority | orch | — | — | done | `story/antigravity/AG01` |
| [x] | AG02 | The call: agent, settings, deny list, the result; all four authorities | orch | AG01 | — | done | `story/antigravity/AG02` |
| [x] | AG03 | Usage, activity, failure kinds, and MCP | orch | AG02 | — | done | `story/antigravity/AG03` |
| [x] | AG04 | The live suite for `agy` | orch | AG03 | — | done | `story/antigravity/AG04` |

Run it with `orchestrator story run <this directory>` and follow it with `orchestrator story status <this directory>`.
This file is generated and rewritten whenever a status changes: edits are lost, the task files are the source.
