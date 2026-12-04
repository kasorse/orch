# Listener tickets: the run's progress in the ticket, a label that picks the stages

TODO.md phase 7, items R9 and R10. Today the listener says nothing on a ticket between its claim
and its outcome: a person watching a ticket in progress sees the status and nothing else, for as
long as a run takes. And every ticket goes through the decision: a team cannot say "only explain"
or "fix it without an investigation" except by writing it in the text, which the decision may not
follow. This spec adds one comment the listener keeps up to date while the run goes, and a label
that chooses the stages, as `run --stage` does.

## 0. The owner's decisions (2026-12-04)

| | decision |
|---|---|
| D1 | One progress comment, posted when the run starts and edited as it goes; the outcome comment stays as it is today, a separate comment written by the same code. |
| D2 | Opt-in: `listener.progress: true`. Without the key nothing changes. Only the ticket's run (and its resume) reports; the pipeline's fix runs and the review rounds do not. |
| D3 | `listener.labels.stages` maps a label to a stage set. A set without development (research, investigation) is a question: its answer goes to the ticket as a comment and the ticket is done. `review` or `testing` without development is refused by the config (in a fresh checkout there is nothing to review or test). |
| D4 | Two labels with different sets on one ticket: the ticket is not run; it ends `blocked` with a comment naming both labels, as two service labels do today. |

## 1. The progress comment (R9)

### 1.1 What the ticket shows

```
[orchestrator] In progress: run 20261204-101500-ab12cd in payments, attempt 1 of 3.
Step 3 of 5: implement (fix 1 after test). Branch: fix/PAY-31.
Updated 2026-12-04 10:31 UTC.
```

The first line has the marker (or none with `listener.signature: false`, and the id joins the
entry's `comments`, as every unsigned comment does). The step is the workflow's index and length
and the action; a fix is the implement that follows a failed test or review, counted as the run
counts them (`fix_iterations`). The branch appears once the worktree exists. Nothing a model wrote
is in it: every value is Go's (the run ID, the service, the action, counts, the branch name, which
the run already checked).

When the run ends, the comment is edited once more to one line, `[orchestrator] Run <id> ended:
<the outcome's word>; see the comment below.`, and the outcome comment follows as today. An
interrupted run (the listener stopping) leaves the last step's text; its resume edits it again.

### 1.2 When it is written

- **Create**: when the ticket's run is about to start (`process`, after the task file is written,
  phase `running`), and when an earlier run of the ticket is resumed. An entry that already has a
  progress comment in this cycle edits that one: one comment per cycle, across attempts and
  restarts.
- **Edit**: at each step's start, and at the end (§1.1). An edit that would not change the text is
  not sent.
- The creation follows the listener's write rules: `progress.intent` saved before the POST, the id
  after the 201; an intent without an id (the POST may have reached Jira) is never posted again in
  the cycle, and that cycle has no progress comment. An edit is a PUT of the same comment, safe to
  repeat: no intent.
- A failed create or edit is a log line; it never changes the run or the outcome. An
  authentication failure is handled as every Jira call's (`isAuth`).

### 1.3 How the listener learns a step started

The run knows nothing of Jira (MVP.md §51): it reports to a function the listener puts in the
context, as `withResultRecorder` does. `app.runObserver.StepStarted` (which the engine already
calls at each step's start) calls the context's progress function, if any, with a value: run ID,
step index and count, action, fix count, branch. The function only stores the latest value for
the ticket and wakes the ticket's writer; one goroutine per ticket in progress sends the edits, the
newest value only, one request at a time. A slow or failing Jira never delays a step.

### 1.4 Jira

One new request, `PUT /rest/api/2/issue/{key}/comment/{id}` (`jira.Client.EditComment`), only for
an id the listener created and recorded in the entry; the same client, credentials, redaction and
timeouts as `Comment`. MVP.md §30 and CLAUDE.md list it with the listener's other writes.

### 1.5 State

`Entry.Progress {comment, intent}`, `omitempty`: an older state loads unchanged. A new cycle starts
without it, like `comments`.

## 2. A label picks the stages (R10)

### 2.1 Config

```yaml
listener:
  labels:
    stages:
      ai-explain: [investigation]
      ai-research: [research, investigation]
      ai-quick: [development, testing]
```

Validated with the rest of the config: a label matches what Jira allows (no space), is not
`query.label`, `labels.restart`, and does not start with `service_prefix`, `project_prefix` or
`ref_prefix`; the stage names are read like `--stage` (`domain.ParseStageFlag`, aliases allowed);
a set is non-empty and either contains `development` or is a subset of {research,
investigation}. At most 16 labels.

### 2.2 The run

`listener.Stages(labels, table)` (pure, in `internal/listener`) gives the set of the ticket's
labels that are in the table: none is the decided run as today; one is that label's set; several
with the same set is that set; several with different sets is §0 D4's refusal, before the run
(`endBefore`, `blocked`).

The set goes into the task file (`stages`, absent when decided) and to `runTask` as `stages`, so
the run is exactly `run --stage` (MVP.md §40): a manual decision, the clarity question and the
clarify step as for a decided run, no decision provider call. A resume reads the persisted
decision, as always; a new attempt reads the labels again.

### 2.3 An answer as the outcome

A workflow without `implement` ends with the last read-only step's answer (MVP.md §8, the
`answer` printed at the end) and no merge request. The listener's table (`listener.Decide`) gets
one row: exit 0, no merge request, and an answer → the `answer` comment and `done`, counted. The
comment:

```
[orchestrator] Answer (run <id>, stages: investigation):
<the answer>
```

The answer is the model's text: it goes through `secretscan.Redact`, then `jira.Escape` line by
line, and is cut at 24 KiB with a last line naming the run, where it is whole. A run without
`implement` and without an answer is the failure it is today. `listener.pipeline` and
`listener.review` have no merge request to watch: the ticket is done.

## 3. Tests

- `internal/listener`: the progress texts (golden), `Stages` (none, one, same set twice,
  conflict), `Decide`'s new row.
- `internal/jira`: `EditComment` (the request, 200, 401 naming the variables, never a value).
- `internal/config`: `listener.progress`, `listener.labels.stages` accepted and each refusal.
- `test/integration` (the listener's fakes): with `progress`, a run's comment is created once and
  edited at each step and at the end, and the outcome comment follows; a restart that resumes the
  run edits the same comment; an intent without an id posts nothing. Without `progress` no
  request is added. A label set runs the manual stages (no classification request to the fake
  Jev); an answer run comments the answer and transitions to done; two labels block.

## 4. Out of scope

Progress for the pipeline's fix runs and the review rounds (D2); a link to the branch (it exists
on the remote only after the push, and the merge request's link is in the outcome comment); review
criteria from a label; deleting the progress comment; a label that changes the mode or the models.

## 5. Risks

- An answer posted to Jira reaches the ticket's readers, who may not read the repository. The deny
  list keeps secret files out of the step and `secretscan.Redact` the patterns it knows; a secret
  quoted in prose and outside the patterns is not caught (MVP.md §41.8).
- Many edits on a busy ticket notify its watchers in some Jira setups; an edit happens at most once
  per step (12 by default, `limits.max_steps`).

## 6. Ground rules for the tasks

- MVP.md gets §51.17 (progress) and §51.18 (label stages) from the tasks as they build their parts;
  each task also updates its part of CLAUDE.md, `docs/` and `orchestrator.example.yaml`.
- Without `listener.progress` and `listener.labels.stages` nothing changes: every existing test
  passes unchanged, and an older state and task file load as before.
- The run never learns of Jira: it calls a function from its context. `internal/listener` stays
  pure; HTTP stays in `internal/jira`.
- `story run` owns this directory's `README.md` and appends `## As built` to the task files: a task
  edits neither. The gate is `scripts/check.sh`.
