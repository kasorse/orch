---
id: AC05
repo: orch
depends_on: [AC04]
jira: none
---
# AC05 — Integration scenarios, MVP.md section, CLAUDE.md invariants

**Size** S

## Goal

Read `specs/acceptance/SPEC.md` first. This task: The cycle of SPEC's PMC-1522 example end to end against fakes, and the documentation.

## Files

- `test/` scenarios with the fake Jira, the fake GitLab (two projects, pipelines) and a fake check
  command (a script that exits by a file): green first time; red then fixed; red past `max_fixes`;
  red-first refused; the fix run's objection; `report` from the check.
- MVP.md: the section completed; CLAUDE.md: the invariants (no call reads two repositories, the
  tests are never changed by a fix, the check is Go's command); README.md: the user-facing part.

## Acceptance

- Every scenario passes; `scripts/check.sh` passes.
- The live check (SPEC §10) is left to the operator, named in the README's status.

## As built (2026-12-09)

- `test/integration/listen_acceptance_test.go`, six scenarios: green the first time; red, then
  fixed; red past `max_fixes` (with `max_fixes: 0`, so the first red check blocks); red first
  refused; the fix run's objection (a fix that changed nothing, `blocked` with its summary); a check
  that cannot judge (exit 2, `failed`, no fix). Each asserts the Jira status and comments (the tests
  named, never a line of the check's output), the state entry, the runs in each repository and what
  the check was given.
- The fake GitLab is two projects, not one fake with two names: the service is the bare repository the
  pipeline scenarios use; the tests' `pim-qa` is a second bare repository served over https by
  `git http-backend` (`net/http/cgi`, a TLS `httptest` server) behind a CONNECT proxy that a
  `GIT_CONFIG_GLOBAL` file names (with `http.sslVerify false` and the commit identity). The reason:
  the listener checks a named project's clone against `gitlab.base_url`, which must be https, scheme
  included (`listener.SameProject`), so the `file://` origin the other scenarios use cannot stand in
  for it, and `git remote get-url` expands `insteadOf`. Nothing in the production code changed for
  it. Without `git-http-backend` installed the scenarios skip, saying so.
- The fake GitLab API serves merge requests by iid only, so only the service's !1 is in it: no
  scenario reads the tests' merge request (it is read only for `ai-restart`, which AC04's unit tests
  cover).
- The check is `sh <dir>/check.sh`: it appends `tests|env|ticket` to `check.log` and exits with the
  number in `<dir>/exit`, which the scenario sets before each poll.
- Docs: MVP.md §51.19 got the cycle, the three rules, the scenarios and the live check; CLAUDE.md an
  invariant bullet (no call reads two repositories, the tests are never changed by a fix, the check is
  Go's command) and the fixture note; `docs/jira.md` the user-facing part (README.md links it).
- Gates: the run's test step is `scripts/check-changed.sh` with the scenarios passing; the full
  `scripts/check.sh` (`go vet`, the sharded integration run), the live check (SPEC §10) and
  `graphify update .` are left to the operator, so the task stays unticked in the README.

Run `537879d7-613a-4dae-9ffe-52fb621feecf` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/acceptance/AC05` on `story/acceptance/AC04` @ fb58f44, commit 94cba80.
Cost $7.98. Implementation summary: Add acceptance integration scenarios and complete docs.
Conflicts with spec/acceptance: none.
