# Acceptance: the ticket's tests in another repository, written first, run against the deployed change

Status: approved, 2026-12-09. The owner's decisions O1–O8 (§0) came from the discussion that led
here; the answers to Q1–Q5 are the author's proposals, each confirmed on 2026-12-09. The author's
defaults are §13. Facts about the first user (sku-master and pim-qa) were read from their
repositories and `HnBI/pim/ci` on 2026-12-09.

## Problem

Some changes are proven only by end-to-end tests that live in a repository of their own. For PIM
Core that is `HnBI/pim/pim-qa` (Java 17, Maven, JUnit 5): a sku-master ticket is not merged before
its pim-qa tests are written and green against the sku-master branch deployed on its feature
environment. Today a person writes those tests by hand with the harness skill `pim-qa-tests`.

The listener cannot do it. A ticket names exactly one service (`listener.Service`, two `service:`
labels are an error) and a run works in one repository: "No call reads two repositories"
(MVP.md §48.8), no step has a shell (§38). A second ticket for the tests is not wanted: the tests
are part of the ticket whose behaviour they cover, and "do not merge before it is tested" means
they belong in that ticket's cycle, before its merge request is handed to review.

What already exists and fits:

* the project's CI deploys the merge request's branch: sku-master's pipeline runs
  `deploy:dev:branch` (`HnBI/pim/ci`, `be/common/branch-dev.yml`, `on_success`) to
  `https://<branch slug>-pim-be-internal-eks.eu-west-1.dev.hbi.systems/`, so when the listener's
  pipeline loop (MVP.md §51.15) sees the pipeline green, the change is deployed;
* the pipeline loop's fix run (`reviseRequest.Evidence`) puts program output into a revise run of
  the merge request as fenced data;
* a test command run by Go, never by the model, is the one judge of tests (§38): running the
  end-to-end tests is a command, and needs no shell for the model.

Seen from one ticket, PMC-1522 with the labels `ai-run`, `ai-qa`, `service:sku-master`:

```
today:  run in sku-master → MR → pipeline green → "Code Review"           (no e2e tests)
after:  write: run in pim-qa → tests on PMC-1522-core-qa, compiled
        run in sku-master, the tests' diff as acceptance criteria → MR → pipeline green (deployed)
        check: Go runs the new and changed tests against the deployed branch
          green → MR in pim-qa, both MRs in the comment, "Code Review"
          red   → fix run in sku-master: the failures as data → push → pipeline → check again
          red after max_fixes → "Blocked", the failures named
```

## 0. The owner's decisions and answers (2026-12-09)

Decided in the discussion of 2026-12-09:

| # | decision |
|---|---|
| O1 | The name is `acceptance`: written before the implementation, checked after it. Not a generic pre-step: the listener must know these are tests, to run them after the pipeline and to fix the service, not the tests. |
| O2 | Test first: the tests are written before the service's run, from the ticket; the service's run gets them as acceptance criteria. |
| O3 | Red tests at the check are the service's to fix. The tests are never changed by a fix; a fix run that finds a test contradicting the ticket changes nothing and says why, and the ticket is `blocked` for a person. |
| O4 | Not every ticket: a label picks it (`acceptance.when.labels`). No model decides whether a ticket needs tests. |
| O5 | The check runs only the tests the write step added or changed, by method, never the whole suite and never a whole class: the suite has flaky tests, and new tests usually go into existing classes. |
| O6 | Nothing is added to the tests' repository for the orchestrator (no `AGENTS.md`): what differs from the human workflow is the operator's text, `acceptance.instructions`, given to the write run. |
| O7 | Existing tests may be changed by the write step (the human workflow does it), never weakened: no assertion removed, no matcher widened, no wait or retry added. The review step checks it. |
| O8 | The same ticket in Jira; two merge requests (the service's and the tests'). |

The questions, each answered with the author's proposal, confirmed:

| # | question | answer |
|---|---|---|
| Q1 | Must the new tests be seen red before the implementation (the human workflow's Step 6.3)? | Yes, `acceptance.red_first: true` by default: after the write run Go runs the check against the environment without the change (`ORCH_ACCEPTANCE_ENV` empty: the shared `dev`); exit 0 there means the tests do not test the change, and the ticket is `blocked` before the service's run. |
| Q2 | After a review run (§51.16) pushes to the service's merge request, is the check run again? | Yes: every green pipeline of the service's merge request is followed by the check. A red check after a review round is said in the merge request, as everything in a review round is; its fix run counts in that round. |
| Q3 | When does the tests' merge request open? | At the write step's push, as a Draft (`-o merge_request.draft`, the push of MVP.md §50.6 with one more option): no new GitLab write, and a person sees the tests at once. Its pipeline runs the tests against the shared `dev` and is `allow_failure` in pim-qa: it decides nothing (§11). |
| Q4 | `ai-restart` on a ticket with an acceptance branch | A branch on the remote is never pushed to by a new run (§50.6), so the write step becomes a revise update run (§54) of the tests' Draft merge request: the earlier tests are kept and may be changed, as the human `prepare-pim-qa.sh` continues an existing branch. A closed one: a new run, which fails on the existing branch until a person deletes it. |
| Q5 | `acceptance.max_fixes` | 2, its own limit beside `listener.pipeline.max_fixes`. |

## 1. Configuration

In the service's run configuration (`config/dev/sku-master/orchestrator.yaml`, or the service's own
`orchestrator.yaml`): the listener reads it, a console run refuses it (`acceptance needs the
listener`).

```yaml
acceptance:                       # absent: today's behaviour, nothing below applies
  when:
    labels: [ai-qa]               # any of them on the ticket; required, non-empty
  project: HnBI/pim/pim-qa        # the tests' repository: under gitlab.allowed_groups; its service
                                  # name is the path's last segment, its run configuration found
                                  # as any service's (own orchestrator.yaml, else listener.configs_dir)
  instructions: acceptance/pim-qa.md   # optional; relative to this file; at most 16 KiB of text
  check:
    command: "sh acceptance/check.sh"  # runs in a worktree of the tests' branch, by Go
    timeout: 30m                  # 1m..2h
  red_first: true                 # Q1
  max_fixes: 2                    # 0..5, Q5
```

* Strict schema. `acceptance` needs `listener.pipeline` (the check follows the green pipeline) and
  `gitlab.api_token_env`; `validate` says so.
* `when.labels` must not be `listener.query.label`, `listener.labels.restart`, a key of
  `listener.labels.stages`, nor start with the service or project prefix (the check of
  `config/listener.go` for the listener's own labels).
* `project` must not be the service's own project.
* The tests' run configuration decides how they are written: models, `test.command` (the write
  run's own gate: compile, `mvn -q test-compile`), `worktree.branch.template` (`{key}-core-qa`).
* `check.command` is the operator's, trusted as `test.command` is, and runs as it does
  (`execution.TestEnv`, the tests' configuration's `test.env_pass`, `test.sandbox`).

## 2. The ticket's cycle

```
claimed → acceptance:writing → running → watching → acceptance:checking → finished
                                             ↑                │ red
                                             └── fix run ─────┘
```

A ticket without a label of `when.labels` (or a service without `acceptance`) goes as today. The
labels are read at the claim; the decision is kept in the entry for the ticket's life (a label
removed later changes nothing until `ai-restart`).

### 2.1 Write

* A listener run (`runTask`, MVP.md §51.7) in the tests' service: its clone, its slot, its
  configuration, the ticket's text as the task. Its branch from the tests' configuration.
* The task gets two more parts, after the ticket:
  * `acceptance.instructions`, as the operator's text (not fenced: it is configuration);
  * Go's rule: "Write or change the end-to-end tests that prove this ticket. Do not change the
    service; you cannot see it. Report every test method you wrote or changed in
    `acceptance_tests`."
* The implement artifact gets a field `acceptance_tests: ["<path>#<method>", …]`, asked for only in
  this run (§3).
* The run ends at the push, which opens the tests' merge request as a Draft (Q3). The entry
  records `acceptance {project, service, branch, sha, mr_iid, tests}`.
* Red first (Q1): Go runs `check.command` with the tests of §3 and `ORCH_ACCEPTANCE_ENV` empty.
  Exit 1 (red) is what is wanted; exit 0 → `blocked`, "the tests pass without the change"; any
  other exit → `failed` with Go's reason (the output's tail stays in the run's logs, never in Jira,
  §7).
* A write run that ends without a push (needs input, failed, nothing written) ends the ticket as
  any run would; the service's run does not start.

### 2.2 The service's run

* As today, with one more part after the ticket: "Acceptance tests (in `<project>`, branch
  `<branch>`; read-only for you; the change must make them pass):" and the tests' diff against
  their base, fenced as data (`action.fence`), bounded by `limits.prompt` (the end is cut).
* Its merge request, its pipeline watched as today (§51.15).

### 2.3 Check

* The pipeline loop's `green` verdict on a ticket with `acceptance` goes to the check instead of
  `done`, only for a pipeline that succeeded or waits only on manual jobs (`manual`: a branch
  environment's on_stop, as sku-master's `delete:dev:branch`, leaves every pipeline so): green by the
  verdict's table alone otherwise (`canceled`, `skipped`, no pipeline, still running past the timeout) may mean nothing was deployed,
  so the ticket ends `report` with the pipeline's status and no check runs. A pipeline that is
  `report` ends the ticket as today: no check.
* Go makes a worktree of the tests' clone at the recorded `sha` and runs `check.command` there,
  holding a slot of the tests' service, with (all plain values, checked by pattern):

  | variable | value |
  |---|---|
  | `ORCH_ACCEPTANCE_TESTS` | the tests of §3, `<path>#<method>` joined by `,` |
  | `ORCH_ACCEPTANCE_ENV` | the service's merge request source branch (`PMC-1522-srp-attributes`); the command derives the environment from it |
  | `ORCH_TICKET` | the ticket's key |

* Exit codes, Go's table:

  | exit | verdict |
  |---|---|
  | 0 | `green` |
  | 1 | `red`: the tests failed |
  | anything else, or past `check.timeout` | `report`: the check could not judge (no environment, no results, a build error); no fix |

* `green` → the comment with both merge requests and the list of tests, the `done` transition;
  then the review loop as today, on the service's merge request. The tests' merge request stays a
  Draft: a person marks it ready.
* `red` → a fix run (§4) while `max_fixes` lasts, else `blocked` with the failed tests named.
* `report` → `failed`, the reason in the comment, no log text (§7).

## 3. The tests to run

* The write run's model reports them (`acceptance_tests`); Go does not parse test code, which keeps
  it language-free.
* Go checks each entry and refuses the run's result (the write step fails, `failed`) when one is
  wrong: `<path>` is a file the run's diff changed, under the repository, not denied; `<method>`
  matches `^[A-Za-z_][A-Za-z0-9_]{0,127}$` and occurs in that file at the run's head. An empty list
  is wrong too: nothing to check.
* The review step of the write run gets the list with the diff and checks it against it (a test
  changed and not listed is a missed requirement, high).
* The list is stored in the entry and in the run's `artifacts/acceptance-tests.json`; the comment
  and the tests' merge request show it.
* The command turns `<path>#<method>` into its runner's form. For pim-qa:
  `pmc-test-module/src/test/java/api_tests/x/FooTests.java#bar` → `api_tests.x.FooTests#bar`, joined
  per class with `+` for Surefire's `-Dtest`.

## 4. The fix run

* The pipeline loop's fix run (§51.15, a revise update run of the service's merge request), with:
  * **Requirement** (Go's): "The acceptance tests of this ticket failed against the deployed branch:
    <tests>. Change the service so that they pass. The tests are not yours to change. If a failing
    test contradicts the ticket, change nothing and explain why."
  * **Evidence**: the check's output tail (64 KiB, the pipeline loop's bound and redaction), and the
    tests' diff, both fenced as untrusted data.
* It ends `mr.state: updated` → `watching` (the pipeline deploys the fix) → check again. It ends
  without a change → `blocked`, with the run's summary as the reason: the run judged the test, a
  person decides (O3).
* Fix runs count in `acceptance.max_fixes`, not in `listener.max_attempts` (as the pipeline loop's,
  A8 there).

## 5. State and restart

* `Entry.Acceptance`: `{project, service, branch, sha, mr_iid, tests, phase (writing|checking),
  fixes}`. Strictly validated on load; `StateVersion` unchanged: an older state has none, an older
  binary refuses a state with it.
* A restart resumes a write run like any run (`recoverRunning`); a check cut off is run again (it
  writes nothing).
* A retry of the ticket after the write step keeps the tests (the entry's `sha`) and starts at the
  service's run. `ai-restart` starts again at the write step (Q4).
* `acceptance` removed from the configuration while an entry is in it: the ticket goes on without
  it (the check is skipped, `done` as today).

## 6. Jira and GitLab writes

* Comments are Go's templates (`internal/listener/comment.go`): the write step's end ("tests
  written: N methods, branch …"), the check's verdict, the final one with both merge requests.
  Everything through the existing wiki escaping; test names by §3's pattern.
* The tests' merge request is opened by the write run's push (§50.6) with `merge_request.draft`;
  its description is the run's report, as any listener merge request's.
* The tests' merge request is not watched by the pipeline loop nor the review loop (§11).

## 7. Security

* The check's output is untrusted, like test output: fenced, bounded, redacted
  (`internal/secretscan`) before it is stored or sent; never in a Jira comment.
* `check.command` runs with the secrets `acceptance.check.env_pass` names (for pim-qa: the dev
  database password and the QA RBAC key); `test.env_pass` refuses credentials (hardening §6.2), so
  the check has its own list, which the write run's `test.command` never gets. Their values are
  replaced in the check's output before it is stored or given to a fix run. Without a sandbox, the tests the model wrote can read them: the same exposure as
  `test.command` today (ai-orchestrator's CLAUDE.md).
* The two repositories never meet in one call: the write run sees the tests' repository and the
  ticket; the service's run and the fix run see the service and the tests' diff as text.
* No new GitLab write: the Draft merge request is a push option of the push that exists.

## 8. Limits and cost

A ticket with acceptance costs at most: one write run, one service run, `listener.pipeline.max_fixes`
pipeline fix runs and `acceptance.max_fixes` acceptance fix runs, each bounded by its own
configuration's `limits.max_cost_usd`; plus `(1 + max_fixes)` checks (no model) and one red-first
check. One check iteration takes a pipeline (build, deploy) plus the check.

## 9. The first user: what goes into ai-orchestrator (not orch)

* `config/dev/pim-qa/orchestrator.yaml`: `test.command` compiles; `worktree.branch.template:
  "{key}-core-qa"`; no credential in `test.env_pass` (the check's go in the service's `acceptance.check.env_pass`); the sku-master database
  MCP kept (test data).
* `config/dev/sku-master/orchestrator.yaml`: the `acceptance` block; `acceptance/pim-qa.md` (the
  human workflow's differences: no Step 6.3 by hand and no `curl`, the `ai-` tags' values, never
  weaken a test, prefer not to change shared client classes and list them when changed, the test
  cases in the merge request instead of the user's confirmation); `acceptance/check.sh` (the
  environment from `ORCH_ACCEPTANCE_ENV`, the Surefire selection from `ORCH_ACCEPTANCE_TESTS`, exit
  1 only for failed tests, 2 for no results).
* The image: JDK 17 (not newer: Lombok) and Maven; the secret in `k8s/dev/api/config.yaml`.

## 10. To confirm on the live system

* The feature environment is reachable from the listener's pod.
* `deploy:dev:branch` ends after the rollout, not before it (else the check needs a readiness wait
  in `check.sh`).
* The time of one sku-master pipeline to the deploy (one check iteration).

## 11. Not covered

* Review threads on the tests' merge request; its pipeline (pim-qa's test jobs are
  `allow_failure: true`, so it says nothing the check has not).
* A model deciding whether a ticket needs acceptance tests; a Jira field as the condition.
* Running tests that use a changed shared class (the human workflow's Step 7.2): flaky, O5.
* More than one acceptance repository per service; a front-end feature environment (`QA_ENV_FE`).
* An Epic's children (`listener.story`): a child is a ticket and may carry the label; nothing
  more.

## 12. Tasks

| task | title | depends on |
|---|---|---|
| AC01 | `acceptance` config, validation, the entry, the verdict table, the comments | — |
| AC02 | The write step: the run in the tests' service, the Draft push, `acceptance_tests`, Go's check of the list, red first | AC01 |
| AC03 | The service's run with the tests' diff; the check after the green pipeline | AC02 |
| AC04 | The fix run, restart, retry and `ai-restart` | AC03 |
| AC05 | Integration scenarios (fake GitLab, a fake check command), MVP.md section, CLAUDE.md invariants | AC04 |

## 13. The author's defaults

| # | default |
|---|---|
| A1 | `acceptance` lives in the service's run configuration, not in `listener`: it is per service. |
| A2 | The tests' service is the project path's last segment; its configuration is found as any service's. |
| A3 | Exit 1 alone is "tests red"; every other failure of the check is not the service's fault and gets no fix. |
| A4 | The model lists the tests; Go only checks the list against the diff (no parser per language). |
| A5 | The tests' diff reaches the service's run as fenced data, never as a checkout of the other repository. |
| A6 | The check holds a slot of the tests' service: two checks never run at once in one clone. |
| A7 | No log text in Jira; the test names are. |

## 14. Ground rules for the tasks

- Without `acceptance` in a service's configuration nothing changes: every existing test passes
  unchanged, and a state file without an acceptance entry loads as before.
- No call reads two repositories (MVP.md §48.8): the tests reach the service's run as text.
- `internal/listener` stays pure; `internal/gitlab` stays GET only.
- Each task: its MVP.md/CLAUDE.md/README.md/`orchestrator.example.yaml` part and `## As built` in
  its task file. The gate is `scripts/check.sh`.
- The live check (PMC-1522 with sku-master and pim-qa, §10) is the operator's gate.
