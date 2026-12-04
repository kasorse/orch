# Onboarding: `doctor`, `init` and the user documentation

Status: **done** (4 of 4 tasks done, OB01–OB03 2026-12-03, OB04 2026-12-04; the `bench/` tests run outside the sandbox 2026-12-04, none skipped; the owner's decisions D1–D9 of 2026-12-03 are in
SPEC.md §0). TODO.md: P2, P1, P5 (R11).

| done | task | title | depends on |
|---|---|---|---|
| [x] | OB01 | `doctor`: one chain, two modes; `validate` a synonym; the ok/warn/fail/skip lines | — |
| [x] | OB02 | `doctor`: git, `.orchestrator/` ignored, `--network` (Jira, GitLab) | OB01 |
| [x] | OB03 | `init`: detect the stack, write a config that passes `Validate` | — |
| [x] | OB04 | README as a quickstart, `docs/`, `docs/security.md` | OB01, OB02, OB03 |

## Ground rules

- `SPEC.md` is the design; MVP.md gets §55 from the tasks as they build their parts.
- `run`, `resume`, `review`, `revise`, `story` and `jira listen` keep the fail-fast chain exactly:
  every existing scenario passes unchanged except the ones that assert `validate`'s output.
- `init` writes one file and never overwrites; `doctor` writes nothing.
- Each task: its MVP.md/CLAUDE.md/README.md/`orchestrator.example.yaml` part, a tick here and in
  `TODO.md`, `## As built` in its task file. The gate is `scripts/check.sh`.
