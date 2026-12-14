---
id: AG01
repo: orch
depends_on: []
jira: none
---
# AG01 — `gemini` becomes `antigravity` (`agy`), still refusing every authority

**Size** M

## Goal

Read `specs/antigravity/SPEC.md` first. This task: D1 and SPEC §3's rename, with no change of
behaviour. The adapter still supports no authority: AG02 gives it its call.

## Files

- `internal/provider/client.go`: `Gemini` → `Antigravity` (`"antigravity"`, executable `agy`);
  `SupportedProviders` keeps the order claude, codex, antigravity. `internal/provider/registry.go`
  and its test.
- `internal/provider/gemini` → `internal/provider/antigravity` (package `antigravity`): the same
  refusing `Client` and its tests, with the comments now naming `agy` and this spec.
- `internal/config`: `gemini` named as a provider anywhere (actions, `by_complexity`, translation,
  clarify, `decision.provider`, branch naming) is refused with
  `provider "gemini" was replaced by "antigravity" (specs/antigravity)`, with a test;
  `dependencies.go` names the executable "Antigravity CLI (agy)"; every config test that uses
  `gemini` uses `antigravity`.
- `internal/app` (`providers.go`, `help.go`), `internal/decision/llm/provider.go`: the new name.
- `internal/testutil/fakeexec/harness.go` and `test/integration` (`installFakeProviders`,
  `providerExecutableNames`, every scenario that installs or routes to `gemini`): `agy`. The fake
  still takes the prompt as it does today; AG02 changes it.
- Docs: every mention of Gemini or `gemini` as a provider in MVP.md, CLAUDE.md, README.md,
  `docs/` and `orchestrator.example.yaml` becomes Antigravity / `antigravity` (`agy`), still
  "supports no authority yet"; specs/permissions/SPEC.md §6.4: one line pointing to this spec.
  Specs other than these two are records and stay as they are.

## Acceptance

- `grep -rn -i gemini` over `internal/`, `test/`, `cmd/` finds only the refusal message and its
  test; `scripts/check.sh` passes.

## As built (2026-12-13)

Run `7b192b0d-36e0-4340-8d9f-362217a7efe3` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/antigravity/AG01` on `spec/antigravity` @ 4758e92, commit 78d6743.
Cost $2.15. Implementation summary: Rename gemini provider to antigravity (agy), still refusing authority.
Conflicts with spec/antigravity: none.
