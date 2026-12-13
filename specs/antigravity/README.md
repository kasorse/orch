# The Antigravity CLI (`agy`) as a provider

Status: **planned** (0 of 4 tasks done; the decisions D1–D7 of 2026-12-13 are in SPEC.md §0).
TODO.md: P15.

| done | task | title | depends on |
|---|---|---|---|
| [ ] | AG01 | `gemini` becomes `antigravity` (`agy`), still refusing every authority | — |
| [ ] | AG02 | The call: agent, settings, deny list, the result; all four authorities | AG01 |
| [ ] | AG03 | Usage, activity, failure kinds, and MCP | AG02 |
| [ ] | AG04 | The live suite for `agy` | AG03 |

## Ground rules

- `SPEC.md` is the design; MVP.md gets §56 and its changes to §38.2, §41 and §44.3 from the tasks
  as they build their parts.
- No authority is reported as supported unless SPEC §2 checked it.
- Everything specific to `agy` stays in `internal/provider/antigravity`.
- Each task: its MVP.md/CLAUDE.md/README.md and `docs/`/`orchestrator.example.yaml` part, a tick
  here and in `TODO.md`, `## As built` in its task file. The gate is `scripts/check.sh`; AG04's
  live suite is the operator's.
