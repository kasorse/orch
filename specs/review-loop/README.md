# Review loop: the listener answers the review threads of its own merge request

Status: **completed** (4 of 4 tasks done, 2026-11-29; the owner's answers D1–D8 of 2026-11-29 are in
SPEC.md §0). Left to the operator: the live check on the corporate GitLab (a thread on a real merge
request; the members API, the order of notes and quick actions inside a quote were not confirmed
by the documentation, SPEC.md §9). Nothing under `bench/` changed. What was built differently from
SPEC.md is in each task's As built; MVP.md §51.16 holds the result.
TODO.md: R8.

| done | task | title | depends on |
|---|---|---|---|
| [x] | RL01 | `internal/gitlab`: threads, a member's role, the token's record; `internal/gitlabnote` | — |
| [x] | RL02 | `listener.review` config, phase `reviewing`, the rules and the notes' texts | — |
| [x] | RL03 | The listener reviews: the pass, the review run, the notes, restart | RL01, RL02 |
| [x] | RL04 | Integration scenarios, MVP.md section, CLAUDE.md invariants | RL03 |

## Ground rules

- `SPEC.md` is the design; MVP.md gets its section from the tasks as they build their parts.
- Without `listener.review` nothing changes: every existing test passes unchanged, and a state
  file without a `reviewing` entry loads as before.
- `internal/gitlab` stays GET only; the one write is `internal/gitlabnote`, a note. `internal/listener`
  stays pure. All three are enforced by tests.
- Each task: its MVP.md/CLAUDE.md/README.md/`orchestrator.example.yaml` part, a tick here and in
  `TODO.md`, `## As built` in its task file. The gate is `scripts/check.sh`.
- The live check is the operator's gate, recorded here in `Status:`.
