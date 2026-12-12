---
id: SL02
repo: orch
depends_on: [SL01]
jira: none
---
# SL02 — The pure parts: parsing, the entry, the texts

**Size** M

## Goal

Read `specs/slack-listener/SPEC.md` first. This task: SPEC §3.1, §3.2, §5.1 and the texts of
§5.2, §5.3, §6, §7.1, in `internal/listener` (pure: domain and the standard library).

## Files

- `internal/listener`: `ParseSlack` (`feat/slackbridge` 866d272 `cmd/slackbridge/parse.go` moved,
  with `TestParse` and `TestParseJira` as its cases, SPEC §0.1; the ticket URL checked through a function the caller passes, since `jira.ParseRef` lives in
  `internal/jira`); `SlackEscape`; `SlackEntry`, `State.Slack`, its validation and phases; the
  texts, worded as `formatResult`, `formatPlan` and `formatNeedsInput` were: queued, progress (`ProgressBody` in Slack form), outcome per `Decide` result, plan,
  questions, refusals (golden files).
- Docs: MVP.md §51.20 (the message, the entry, the texts).

## Acceptance

- An older `state.json` loads unchanged; a state with `slack` entries round-trips.
- No text carries an unescaped value from a person, a ticket or a model (a test feeds `<!channel>`
  and `<http://x|y>` through every text).
- `scripts/check.sh` passes.

## As built (2026-12-09)

Run `289e5fc0-1917-4101-a83c-9b7d3e1138c8` in orch: completed, 0 fix iterations, tests passed, review pass.
Branch `story/slack-listener/SL02` on `story/slack-listener/SL01` @ bd9bb7f, commit 14e30c1.
Cost $5.50. Implementation summary: Add Slack message parsing, state entries and thread texts to listener.
Conflicts with spec/slack-listener: none.
