---
id: AG03
repo: orch
depends_on: [AG02]
jira: none
---
# AG03 — Usage, activity, failure kinds, and MCP

**Size** M

## Goal

Read `specs/antigravity/SPEC.md` first. This task: the rest of §1.7 (usage, a partial call,
activity, the failure kinds) and §1.5 (MCP: `SupportsMCP`, so implement gets the verify tools and
`replace`, and investigate gets `fetch_repository`).

## Files

- `internal/provider/antigravity/stream.go`: `domain.Usage` from `result.usage` (the mapping of
  §1.7), a partial one from the finished steps when there is no `result`; `Call` (models, tool
  calls); `Request.Activity` from the `ACTIVE` tool steps; `Request.Stream` as the others do.
- The failure kinds: `FailureAuth` and `FailureRateLimit` from the `AGY_ERROR:` line and the plain
  stderr lines. Take the exact strings from the CLI (`strings` on the binary, a call while signed
  out, the docs' `NON_RETRYABLE_QUOTA_EXCEEDED`) and record in this task's As built where each one
  came from. A string that could not be seen stays `FailureExit`, and the As built names it.
- `internal/provider/antigravity/client.go`: `SupportsMCP() true`; `Extensions.MCPConfig` → the
  agent's `mcpServers` list (stdio only, a URL server fails the call naming it); `MCPTools` →
  allow rules, and no `mcp(*)` deny when there are any (§1.5). Golden tests of the agent file and
  the settings with the verify server.
- `test/integration`: an implement with `actions.implement.verify` routed to `antigravity` through
  the fake: the fake `agy` finds the `orch` server in the agent file it was given (via
  `--add-dir`) and the allow rules in `--settings`. It does not run the server.
- Docs: MVP.md §56 (usage, activity, failures, MCP), §44.3 (verify on `antigravity`: through
  `call_mcp_tool`); `docs/configuration.md`, `docs/security.md`.

## Acceptance

- A run routed to `antigravity` records `usage` and `call` in `run.json` like the other providers;
  `scripts/check.sh` passes.

## As built (2026-12-13)

Run `0fb746b5-058b-47a7-bee7-36a04ba9095a` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/antigravity/AG03` on `story/antigravity/AG02` @ 648b7c2, commit faf1e52.
Cost $5.54. Implementation summary: Report usage, activity, failure kinds and MCP on the agy adapter.
Conflicts with spec/antigravity: none.
