---
id: AG02
repo: orch
depends_on: [AG01]
jira: none
---
# AG02 — The call: agent, settings, deny list, the result; all four authorities

**Size** L

## Goal

Read `specs/antigravity/SPEC.md` first. This task: SPEC §1.1–§1.4, §1.6, the result rules of §1.7
(not usage or activity), §1.8, D6, D7. After it, `antigravity` supports `none`, `web`, `read` and
`edit`, without MCP (`SupportsMCP` stays false until AG03).

## Files

- `internal/provider/antigravity/client.go`: `buildArgs` (§1), the call directory
  (`os.MkdirTemp("", "orch-agy-*")`, removed on return), the agent file (§1.2, the values as JSON
  strings), the settings (§1.3, the `orch-*` entries of `os.TempDir()` listed at call time), the
  prompt as one stream-json `user` line on stdin (§1), `Supports` for the four authorities,
  `Execute`. The argv and the agent file are golden-tested per authority. Nothing of the prompt is
  in argv or in an error's `Args`.
- `internal/provider/antigravity/deny.go`: §1.6, with tests: a matching ignored file, a matching
  directory not entered, a symlink not followed, `.git` skipped, more than 2000 rules refused.
  Reuse `projectctx`'s matching (add an exported matcher over a pattern list there if
  `DenyMatcher` does not fit, without changing its behaviour).
- `internal/provider/antigravity/stream.go`: the `result` rules of §1.7 (required; status;
  `denied_actions`; empty response; `Output`), with tests over recorded lines like F2's.
- `internal/provider/antigravity/version.go`: `VersionVerifier`, `>=1.5.30 <1.6.0`, as codex's.
- `internal/config`: `effort` accepted for `antigravity` (the shared `EffortLevels`);
  `extensions.user_settings` (or `user_settings_actions`) covering an action routed to
  `antigravity` refused (D6).
- `internal/app`: `doctor` runs `agy login --status` for a config that routes to `antigravity` and
  reports it as a check (exit 0 signed in, else a failed check with the hint `agy login`).
- `internal/testutil/fakeexec`: the fake `agy` reads the prompt from the stream-json line on
  stdin, routes on its `ACTION:` line, and writes `init`, one `step_update` and a `result` with the
  answer; `FAKE_ARGS_DIR` and `FAKE_ENV_DIR` as for the others.
- Tests that used `gemini`/`antigravity` as the provider that cannot enforce an authority
  (`internal/config/authorities_test.go`, `test/integration/scenario14_authority_test.go`,
  `doctor_test.go`, …) switch to codex with `none` or `web`. One integration scenario runs a
  workflow with implement and review routed to `antigravity` through the fake and completes.
- Docs: MVP.md §38.2 (the enforcement on `agy`), §41 (the version range), a new §56 "The
  Antigravity CLI" with §1.1–§1.4, §1.6, §1.8 and the limits D3–D7; CLAUDE.md (the adapter list,
  and the boundary of SPEC §1.2 in "Least authority"); `docs/configuration.md`,
  `docs/security.md`, `docs/usage.md`; `orchestrator.example.yaml` (an `antigravity` route,
  commented out).

## Acceptance

- `config.ValidateAuthorities` accepts every route to `antigravity`; `scripts/check.sh` passes.

## As built (2026-12-13)

Run `ccf312dd-186b-4cea-b784-aa0771e0a5b8` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/antigravity/AG02` on `story/antigravity/AG01` @ 78d6743, commit 648b7c2.
Cost $7.20. Implementation summary: Run agy calls as per-authority agents; antigravity supports all four.
Conflicts with spec/antigravity: none.
