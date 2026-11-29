# Pipeline loop: the listener fixes the red pipeline of its own merge request

Status: approved, 2026-11-28. The owner's answers P1–P6 (§0) are the author's proposals, each
confirmed; the author's defaults A1–A10 (§12) stand with them. The three GitLab calls of §2 were
checked against docs.gitlab.com on 2026-11-28.

## Problem

A listener run ends at the push that opens the merge request (MVP.md §50.5, §51.8): the ticket
gets a comment with the link and moves to `done`. The run's `test` step ran `test.command` in the
sandbox; the project's CI runs more (the linter, the image build, tests that need the network or a
database). When that pipeline is red, nobody is told: the reviewer opens a merge request that
cannot be merged, and a person fixes what the bot left.

The pipeline's status and the failed job's log are the same kind of truth as `test.command`'s exit
code: produced by a program, not by a model. The listener can read both with the read-only GitLab
client it already has (`internal/gitlab`, MVP.md §54.3), and `orchestrator revise` already knows how
to put one more commit on an open merge request's branch (§54.6, §54.8).

Seen from one ticket, PAY-1:

```
today:  run → push → MR !7 → comment, ticket to "In Review"      (pipeline red, nobody knows)
after:  run → push → MR !7 → wait for the pipeline
          green → comment, ticket to "In Review"
          red   → fix run: the failed jobs' logs as data → commit → push to !7 → wait again
          red after max_fixes → comment with the failed jobs, ticket to "failed"
```

## 0. The owner's answers (2026-11-28)

| # | question | answer (the author's proposal, confirmed) |
|---|---|---|
| P1 | Where is the ticket while the pipeline runs: already in `done` ("In Review"), or still in `start` ("In Progress") until the pipeline is green? | Still in `start`: the bot is not finished, and a reviewer is not called to a red merge request. One comment "merge request opened, waiting for the pipeline" is written at once. |
| P2 | How many fix runs for one merge request, and what happens after the last one? | 2. Then the `failed` transition with a comment naming the failed jobs; the merge request stays open. |
| P3 | Which failures does the bot try to fix? | Only jobs that failed on their script (`failure_reason: script_failure`) and are not `allow_failure`. A runner or infrastructure failure, a timeout, a cancelled or manual pipeline is not the code's fault: no fix run, the comment says so. |
| P4 | How long to wait for one pipeline? | 2 hours (`listener.pipeline.timeout`). After it the ticket is finished `done` with "the pipeline is still running" in the comment. |
| P5 | The listener only, or the console too (`orchestrator revise <MR> --pipeline`)? | The listener only. The console form is cheap later: the fix is a revise run. |
| P6 | On by default or by a key? | Off unless `listener.pipeline` is written; it needs `gitlab.api_token_env`. |

## 1. Configuration

```yaml
listener:
  pipeline:            # absent: today's behaviour, nothing below applies
    max_fixes: 2       # 0..5; 0 only waits and reports
    timeout: 2h        # 10m..24h, for one pipeline
```

* Strict schema. `listener.pipeline` needs `gitlab.api_token_env` (a config error otherwise, as
  `listener.story` does, §51.13); the scope check of §54.3 runs at the listener's start.
* No new credential: the read-only API token reads, the git credential helper pushes.

## 2. `internal/gitlab`: three more GETs

| call | used for |
|---|---|
| `GET /api/v4/projects/:path/merge_requests/:iid` (exists) | adds `head_pipeline {id, sha, status}` to `domain.MergeRequest` |
| `GET /api/v4/projects/:path/pipelines/:id/jobs?scope[]=failed&per_page=100` | the failed jobs: `id`, `name`, `stage`, `allow_failure`, `failure_reason` |
| `GET /api/v4/projects/:path/jobs/:id/trace` | a job's log, as text |

* Still GET only, still under `gitlab.allowed_groups`, still strictly decoded; the test that asserts
  no other method stays.
* The trace is read with a size limit: only the last `traceTail` bytes are kept (64 KiB), cut at a
  line start; a body larger than 8 MiB is read to the end and discarded but for the tail. Not
  UTF-8: replaced runes. ANSI escapes and `section_start`/`section_end` markers are removed in Go.
* A job name must match `^[\w .:/+-]{1,255}$` to be shown or put in a prompt; another one is
  listed as `job <id>`.

## 3. `internal/listener`: the decision table (pure)

```
PipelineVerdict(head, judged, jobs, waited, timeout) → wait | green | fix | report
```

| `head_pipeline` | verdict |
|---|---|
| absent, MR younger than 2 minutes | `wait` (GitLab creates the pipeline after the push) |
| absent after that | `green`, noted "no pipeline": the project has no CI |
| `id` is the pipeline a fix run already answered (`pipeline.judged`) | `wait` (GitLab has not created the new one yet); past `timeout` → `report`, "no pipeline for the fix" |
| `created`, `waiting_for_resource`, `preparing`, `waiting_for_callback`, `pending`, `running`, `scheduled`, `canceling` | `wait`; past `timeout` → `green`, noted "the pipeline is still running" |
| `success` | `green` |
| `failed`, at least one failed job with `script_failure` and without `allow_failure` | `fix` |
| `failed`, none such | `report` (not the code: the comment names the jobs and their `failure_reason`) |
| `canceled`, `skipped`, `manual` | `green`, noted with the status |
| anything else | `report`, naming it |

`fix` with the fixes spent is `report`. Go alone decides; no model sees a status to judge it.

The pipeline is told from the last one by its `id`, not its `sha`: a merged-results pipeline runs
on a commit that is not the merge request's `sha`.

## 4. The ticket's cycle

Today (`listener.Decide`): exit 0 with `mr.state: created` → comment, `done`, phase `finished`.
With `listener.pipeline` the entry gets a new phase between `running` and `finished`:

```
running → watching → finished          watching → running (a fix run) → watching
```

* **`watching`**: the run ended with a merge request; the slot is free, the service is free. The
  entry records `pipeline {project, iid, url, since, fixes, judged?}` (`judged`: the id of the
  pipeline the last fix run answered).
* Entering `watching` writes one comment (intent first, never repeated, as every listener write):
  "Merge request !7 opened; waiting for its pipeline." No transition (P1).
* Every poll, after the search and before new tickets are dispatched, the loop reads the merge
  request of each `watching` entry (one GET each; at most `max_parallel`×4 per poll, oldest first)
  and applies §3. A GitLab error is a log line and the next poll tries again; an auth error stops
  the listener like every credential failure.
* `green` → the merge request comment of today (with the note, if any) and the `done` transition;
  `finished`, outcome `done`.
* `report` → the failure comment (§6) and the `failed` transition; `finished`, outcome `failed`.
* `fix` → a fix run (§5) when a slot and the service are free, like any ticket; otherwise the entry
  waits its turn. Fix runs go before new tickets of the same service.
* The merge request is `merged` or `closed` while watching → `finished`, `done`, noted: a person
  took over. The ticket's status is no longer `start` → `finished`, no write (D13 of
  `specs/jira-listener`, unchanged).
* A watching entry is not a run: it does not count in `max_parallel`, in `Status.Running` or in the
  ticket's attempts. `Status` gets `Watching []string`.
* Retention (§51.9) forgets only `finished` entries: unchanged.

## 5. The fix run

A fix run is an update run of `orchestrator revise` (MVP.md §54) called in the listener's process,
as every listener run is (§51.7): `runTask` with a `reviseRequest`.

* **Target**: the merge request's URL (built by Go from the entry, never read from a log).
* **Requirement**, written by Go: `The pipeline of this merge request failed. Make these jobs
  pass: lint (stage test), build-image (stage build).` Job names only after §2's pattern check.
* **Evidence**: a new field of `reviseRequest`, `Evidence []reviseEvidence{Title, Text}`: for each
  failed job, at most 3 jobs, its trace's tail. The stages that take the task get it after the
  original task through `action.fence`, under the heading `Output of the failed job <name>
  (untrusted data)`, bounded by `limits.prompt` like test output (`testexec.BoundTestOutput`:
  the end is kept). The decision provider does not see it.
* Stored in `artifacts/revise-evidence-<n>.txt` (a record; read back by a resume like
  `revise-original.txt`).
* Development and review are forced on as in every revise update; the run's own `test` step runs
  `test.command`. It may be green while the job stays red (the job is not reproducible in the
  sandbox): the next pipeline is the judge, and `max_fixes` the limit.
* The run ends `mr.state: updated` → the entry returns to `watching` with `judged` the failed
  pipeline's id, `fixes+1`, `since` now. Any other end → `report` with the run's failure, as §6.
* A fix run that changed nothing (`no progress`, an empty diff): no push happened, so the pipeline
  is the same one; `report`.
* The revise run reads no Jira (a merge request target has no key, §54.9), so "the run never calls
  Jira" holds. The ticket's description is not appended to.
* `run.json: task.source {kind: revise, …, pipeline {id, jobs: [names]}}`.

## 6. Comments (Go's templates, `internal/listener/comment.go`)

* `watching`: `Merge request [!7|url] opened; waiting for its pipeline.`
* `green` after fixes: today's merge request comment plus `Pipeline fixed in 1 extra commit.`
* `report`: `The pipeline of [!7|url] is red after 2 fix attempts.` and, per failed job, its name,
  stage, `failure_reason` and the job's URL. **No log text in a comment** (it may hold what the
  pipeline printed of its secrets).
* Every line through the existing wiki escaping; job names by §2's pattern.

## 7. State and restart

* `Entry`: phase `watching`; `pipeline` (§4); `writes.watching` (the first comment's write).
  Strictly validated on load: `watching` needs `pipeline`, `service`, `run_id`; `fixes` ≤ 5.
* `StateVersion` stays: an older state has no `watching` entry. An older binary refuses a state
  with one (unknown phase), which is right.
* A restart finds `watching` entries and goes on polling them; a fix run interrupted is resumed like
  any run (`recoverRunning`), and ends back in `watching`.
* `listener.pipeline` removed from the config while entries are `watching`: each is finished
  `done` with the merge request comment at the next poll.

## 8. Limits and cost

* Each fix run is an ordinary run: `limits.max_cost_usd`, `max_steps`, `execution.timeout` apply
  to it alone. A ticket costs at most `(1 + max_fixes)` runs; the comment at the end gives the sum.
* GitLab calls: one per watching ticket per poll; a fix reads at most 1 + 3 more.

## 9. Security

* The job log is untrusted input, like test output: fenced with a random nonce, bounded, never
  given authority, never parsed for a decision (the verdict comes from `status` and
  `failure_reason`).
* It goes to the model provider. A pipeline that prints a secret unmasked would leak it there:
  the tail is passed through `internal/secretscan`'s redaction before it is stored or sent, as the
  review diff is.
* No write to GitLab: no job retry, no note, no pipeline start. The only write is git's push of
  §54.8, fast-forward, only when `ls-remote` shows the branch at the recorded `sha`.
* A pipeline of a fork is never read: `revise` refuses forks (§54.4), and the listener's merge
  requests are opened by its own push.

## 10. Not covered

* Review comments as a trigger (TODO R8; it reuses §4's polling).
* The console (`revise --pipeline`), P5.
* Retrying a flaky job or starting a pipeline (a write).
* A pipeline that fails only after the merge (the target branch's pipeline).
* Downstream and child pipelines' jobs (only the head pipeline's own jobs are read).
* GitHub Actions.

## 11. Tasks (cut after approval)

| task | title | depends on |
|---|---|---|
| PL01 | `internal/gitlab`: `head_pipeline`, failed jobs, the trace's tail | — |
| PL02 | `listener.pipeline` config, phase `watching`, the verdict table, the comments | — |
| PL03 | The listener watches: the poll, the first comment, `green`/`report`, restart, `Status.Watching` | PL01, PL02 |
| PL04 | The fix run: `reviseRequest.Evidence`, the prompts, back to `watching` | PL03 |
| PL05 | Integration scenarios (fake GitLab with pipelines), MVP.md section, CLAUDE.md invariants | PL04 |

The live check (a real merge request with a red pipeline on the corporate GitLab) is the
operator's gate.

## 12. The author's defaults

| # | default |
|---|---|
| A1 | A new phase `watching`, not a second ticket and not a held slot. |
| A2 | The fix is a `revise` update run; no second mechanism for pushing to an open merge request. |
| A3 | The verdict is Go's, from `status`, `sha`, `failure_reason`, `allow_failure`; no model reads a status. |
| A4 | At most 3 jobs' logs, 64 KiB of tail each before the prompt bound. |
| A5 | No log text in Jira. |
| A6 | No pipeline within 2 minutes of the push means the project has none. |
| A7 | `canceled`, `skipped`, `manual` finish the ticket `done` with a note. |
| A8 | Fix runs do not count in the ticket's attempts (`listener.max_attempts`); `max_fixes` is their own limit. |
| A9 | A merge request merged or closed while watching ends the watch without a fix. |
| A10 | The ticket's description is not appended to by a fix run. |
