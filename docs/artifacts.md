# Run artifacts and reading a failure

## Run artifacts

Each `run` persists its state under `.orchestrator/runs/<run-id>/` in the target repository:

```
.orchestrator/runs/<run-id>/
  run.json              # the task (with task.source for run --jira), run status, the
                        # decision, step history (with each AI step's
                        # provider.authority and attempt), limits/iteration counters,
                        # pre_run_ref, head_ref, resume_baseline, resumes, provider_cli
                        # (CLI versions), allow_red_tests, pre_run_test,
                        # secret_scan_baseline, secret_findings (never a value),
                        # commit (the SHA, when you approved the commit at the end),
                        # worktree (path, branch, base_ref, conflicts, removed) and
                        # options.isolation for a worktree run;
                        # per step: usage (tokens, cost, partial), call (prompt size and
                        # cuts, models, API time, tool calls), an implement's diff;
                        # outcome (status, fix iterations, last test and review result,
                        # wall and active time, cost, decision overhead, net change)
                        # branch_naming, mr (the push and the merge request), jira_write,
                        # review_target (an `orchestrator review` run), options.jira_write;
                        # per implement: diff.run_files
  summary.md            # the run's report for a reader, written when the run ends
  report.md             # the reviewer's report and the merge request description
  decision.json         # the full decision trace (see below)
  project_context.json  # exactly the context sent to the decision provider, if any
  workflow.json         # the workflow built from the decision
  ticket.json           # run --jira only: the issue as fetched (a record; never read back)
  artifacts/<NNN>-<action>.json          # structured output per step, and for a model step
                                         # the "prompt" it was sent (a record; never read back)
  logs/<NNN>-<action>.{stdout,stderr}.log  # raw provider/test output per step
  logs/translate.{stdout,stderr}.log       # the translation call, if one was made
  logs/decide-{context,classify}.{stdout,stderr}.log  # LLM decision provider calls
  logs/setup.{stdout,stderr}.log           # worktree.setup, worktree runs only
  logs/branch-name.{stdout,stderr}.log     # the branch-naming call (worktree.branch.from_instructions)
  logs/pre-run-test.{stdout,stderr}.log    # the tests before any change, when red
  logs/<NNN>-test.<check>.{stdout,stderr}.log  # each `checks:` command (pre-run-test.<check>.* before the run)
  logs/<NNN>-implement.verify-<K>.{stdout,stderr}.log  # each verify call of an implement step
```

The quality-loop keys add `checks`, `failed_check` and `failed_tests` to a test result,
`options`, `tree_after`, `verify_calls`, `model_source`, `criteria`, `reviewers` and
`extra_calls` to `run.json`, `models` to `decision.json` and `acceptance_criteria` to the plan
artifact; the field reference is `MVP.md` §44.9.

A review artifact also records what the reviewer was shown: `diff: {bytes, files, shown,
summarized, withheld, truncated}`.

`summary.md` is the place to start after a run: status, wall and active time, cost (a lower
bound when a call was cut off before its final report), tokens, the run's net code change,
then a table of steps (time, API time, cost, tokens, turns, the model that actually
answered, prompt size and what was cut), the tool calls per step, each implement's change
from git against what its artifact claims, and the failures. Every field is explained in
`MVP.md` §43.

`decision.json` answers "why did this run have these stages?": the request and its
translation, who decided (`jev`, `llm`, or `user` with the provider's error), the model
version that answered, the pre-check distribution and chosen depth, both complexity questions
with their picks and whether they agree, every stage's probability, threshold, forced flag and
reason, the workflow, how long each decision step took and what each decision call cost
(`usage`, where the provider reported it).

Every provider call's raw stdout/stderr is persisted this way, whether it succeeds or fails —
not just failures.

Add `.orchestrator/` to the target repository's own `.gitignore` if you don't want this
bookkeeping tracked there.

## Reading a failure

When a provider call fails, `run` exits non-zero (see `MVP.md` §24 for the exact codes) and
prints a self-contained error, e.g.:

```
provider execution failed

provider: claude
action: implement
model: opus
failure: exit (the CLI ran and exited non-zero)
command: claude --print --input-format text --output-format stream-json --verbose --restricted --permission-mode dontAsk --permission-prompts none --strict-mcp-config --setting-sources '' --settings '{"permissions":{"deny":["Read(**/.env)",...]}}' --tools Read,Grep,Glob,Edit,Write --allowed-tools Edit,Write --model opus
prompt: 1832 bytes on stdin
working dir: /home/user/repo
exit code: 1
duration: 2.4s

stdout:
API Error: Connection error.

stderr:
(empty)

full output: .orchestrator/runs/2f3c.../logs/002-implement.stdout.log
```

A decision provider failure reads `decision provider <name> failed: <kind>` — `timeout`,
`connection`, `rate limited`, `unavailable`, `auth`, `bad request` or `invalid response` —
with the HTTP status, the number of attempts and a bounded excerpt of the response (never the
API key). It exits 3, or 2 for `auth`.

A failed `run --jira` fetch names the ticket and what to fix, e.g. `PMC-2789 does not exist,
or the account behind JIRA_EMAIL cannot see it (HTTP 404)` or `Jira rejected the credentials
in JIRA_EMAIL/JIRA_API_TOKEN (HTTP 401)`, never a credential. It exits 2 for credentials, a
missing issue or a redirect, 3 when Jira is down or answers unexpectedly, and creates no run.

- `failure:` says *how* the call failed: `spawn` (couldn't start the executable at all),
  `exit` (ran and returned non-zero), `timeout` (exceeded `execution.timeout`), or `cancelled`
  (SIGINT/SIGTERM). Some provider CLIs — notably `claude --print` — write backend/API errors to
  stdout rather than stderr, so both streams are always shown; a blank stream renders as
  `(empty)` rather than nothing, so you can tell "no output" from "output not captured".
- `stdout:`/`stderr:` are each truncated to their last 4000 bytes in this message. The
  `full output:` line, when present, points at the untruncated file on disk.
- `command:` is the real argv that ran; the prompt is not in it — it goes on stdin, and the
  message says `prompt: N bytes on stdin`. The prompt text itself is never printed or written
  to any log file.

Phase-0 safety stops read like this (all before or instead of the step that would have gone
on):

- `claude 2.2.1 has not been verified ... verified: >=2.1.283 <2.2.0` (exit 2) — see
  [Security model](security.md#security-model).
- `the test command runs under bwrap (test.sandbox: bwrap, the default), but bubblewrap
  cannot create a sandbox on this host` (exit 2) — install the AppArmor profile above, or
  write `test.sandbox: none`.
- `tests fail before any change (pre-run test exited 1; output in …)` (exit 4) — see
  [Tests that already fail](usage.md#tests-that-already-fail).
- `implement added what looks like a secret; the run stops before anything sends it on:
  pkg/cfg.go:12 (aws-access-key-id)` (exit 4) — remove it, exempt a fixture with
  `security.secret_scan.allow_paths`, or switch to `mode: warn`.
