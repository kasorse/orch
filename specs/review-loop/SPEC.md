# Review loop

The listener ends a ticket at the open merge request (or its green pipeline, specs/pipeline-loop).
What a reviewer then writes in the merge request reaches nobody: a person has to run
`orchestrator revise` by hand. This spec makes the listener read the merge request's threads and
answer them with update runs, until the merge request is merged or closed.

## 0. The owner's decisions (2026-11-29)

| | decision |
|---|---|
| D1 | The ticket is moved by `listener.transitions.done` as today (the owner's `done` is Code Review). The listener then follows the merge request until it is merged or closed. No timeout. |
| D2 | Who may ask: a member of the project with the Developer role or above, except the usernames in `listener.review.denied`. (First asked for: a deny list only. Chosen after the risk was named: a comment is a task for a run that edits code.) |
| D3 | All the threads that ask go into one run, after `settle` (10m) without a new note. Plain comments outside a thread are not read. |
| D4 | `max_rounds: 3` runs per merge request; after them one note in the merge request, and the loop ends. |
| D5 | Nothing of the review is written to Jira. |
| D6 | The listener answers in the threads of the merge request. |
| D7 | An unclear comment: the questions go to the reviewer in the merge request, as one note for the round. |
| D8 | The notes are written with `gitlab.token_env`, the token git pushes with, which then needs the `api` scope. No new key. |
| D9 (2026-12-02) | The run may dispute a thread: a change that would not do what the thread wants, or would break the merge request, is not made; the objection goes to the reviewer, and a reply that insists is carried out (§6.1). First seen on a comment that asked to remove a CI workaround the merge request's branch still needed. |
| D10 (2026-12-02) | An objection is a reply in the thread it disputes, not one note for the round, and the threads it does not dispute are carried out in the same run. First seen on !1315: the CI thread was rightly disputed, and the UAT thread was left undone with it. |

## 1. Configuration

```yaml
listener:
  review:
    denied: [ci-bot]   # default none; GitLab usernames, compared case-insensitively
    settle: 10m        # 0s..24h
    max_rounds: 3      # 1..10
```

`listener.review` without `gitlab.api_token_env` is a config error. At the listener's start the
record of `gitlab.token_env` is read (`GET /personal_access_tokens/self`): not active, revoked or
without the `api` scope is a config error; its `user_id` is the listener's own user.

## 2. What is read (GET, the read-only token)

- `GET /projects/:id/merge_requests/:iid`: the state.
- `GET /projects/:id/merge_requests/:iid/discussions?per_page=100&page=N`: up to 5 pages. Kept: a
  discussion that is not `individual_note` and has a `resolvable` note; of its notes those that are
  not `system`: `id`, `author {id, username}`, `body`, `created_at`, `position {new_path, new_line,
  old_path, old_line}`. The thread is resolved when every resolvable note is. Notes are ordered by
  id by the client. A body is cut at 4 KiB and loses its control characters; an id, a username or
  a date that does not parse makes the whole answer invalid.
- `GET /projects/:id/members/all/:user_id`: `access_level`; 404 is "not a member".

## 3. What is written (POST, `gitlab.token_env`)

`internal/gitlabnote`, the only package that sends anything but GET to GitLab:

- `POST /projects/:id/merge_requests/:iid/discussions/:discussion_id/notes` `{"body": …}`
- `POST /projects/:id/merge_requests/:iid/discussions` `{"body": …}`

Only for a project under `gitlab.allowed_groups` and a thread id of hex digits; 201 is success;
sent once, never retried, no redirect followed. The token never appears in an error.

## 4. The phase `reviewing`

`running|watching → reviewing` when `done` is written for a ticket with a merge request (the write
itself is unchanged); `reviewing → running` for a review run; `reviewing → finished` when the merge
request is not `opened`, the rounds are spent, or `listener.review` is gone. The entry keeps

```
review {project, iid, seen, rounds, upto, threads, notes[{thread?, text, state}]}
```

`seen` is the id of the newest note a round answered; `upto` and `threads` describe the round in
progress; `notes` are the notes of the last round with their write state. A reviewing ticket
holds no slot, is not picked from the queue, and is not forgotten by the retention pass.

## 5. What starts a round

Pure (`listener.ReviewThreads`): a thread that is not resolved and whose newest note has an id
above `seen`, is not by the listener's user and not by a denied username. Then, in `app`, the
author's role must be Developer (30) or above. The round starts when every such newest note is at
least `settle` old, a slot and the service are free, and `rounds < max_rounds`.

## 6. The review run

An update run of `orchestrator revise` on the merge request, as the pipeline loop's fix run. The
requirement is Go's sentence and the threads (each note as `@author: body`, a thread's end kept
within 1500 bytes, at most ten threads and 7 KiB; the rest wait). The review criteria are one line
per thread. Threads are the task text; the trust boundary is the role of the last author.

### 6.1 Objections (D9)

The review run's `revise` source carries `review: true` (run.json), so a resume keeps it. Then:

- investigation is forced on (`policy.ForceInvestigation`, reason `review run: …`): the plan is
  where a thread is judged, with the code read;
- its prompt, and no other run's, offers `"objections"`: the model checks what each thread relies
  on against the code (every number, limit or fact it states, the cause it gives, whether its change
  achieves its purpose for this merge request; an instruction or convention governs later work, not
  the merge request's branch or commits) and objects to a thread whose fact is wrong, whose change
  would not achieve its purpose here, or that would break the merge request: its place, the evidence
  from the code, what would work instead. Not a matter of taste, and never again for a thread whose
  reviewer answered an objection and still asks. The requirement's sentence says a reviewer can be
  wrong and a thread is checked against the code before it is carried out (it said "change the code
  as the thread asks", and in the first case, a branch limit of 80 where the label allowed 63 bytes,
  the model planned it 2 of 2 times; with this wording it objected 3 of 3, and a sound thread alone
  drew no objection 2 of 2). Capped at 10 of 1000 bytes; any other
  run's are dropped;
- an objection is `{thread, text}` (D10): `thread` is the number the requirement gives the thread
  (`Thread N`, `domain.ReviewThreadLabel`; `revise.threads` in run.json is the round's count), and
  one outside `1..threads` or a second for the same thread is dropped. The plan covers only the
  threads not disputed;
- with every thread disputed the investigate step fails with `task disputed`
  (`domain.FailureTaskDisputed`): nothing is implemented, nothing pushed. Otherwise the run goes on:
  implement and review are given the disputed threads ("Disputed review threads"), and the review's
  criteria leave out theirs (each starts with its `Thread N `). The artifact keeps the objections;
  the listener reads them from it.

Whatever the run came to, each disputed thread gets its objection as a reply of its own
(`Not changed: …`, the objection quoted); a reply there asks again. The other threads get what the
round says to all: `Addressed in <sha>` after a push, else the note of §7, then as a reply in each.

## 7. After the run

| the run | the listener |
|---|---|
| pushed (`mr.state: updated`) | replies `Addressed in <sha>` in each thread, the objection in a disputed one (§6.1); `seen = upto`; with `listener.pipeline` watches the push, else `reviewing` |
| `task needs input` | one note with the open points, quoted; `seen = upto` |
| `task disputed` (§6.1) | a reply in each thread with its objection, quoted; `seen = upto` (unreadable artifact: as "anything else") |
| provider failure | gives the round back (`rounds - 1`, `seen` unchanged) |
| credential, cancel | as for every run |
| anything else | one note: pushed nothing, and why; `seen = upto` |

"One note" is a reply when the round took one thread, else a new thread. A pipeline that stays red
after a review run's push is one new thread naming the jobs; the ticket keeps reviewing. After the
first round nothing is written to Jira and no attempt is counted.

Text Go did not write (the questions, a reason) is cut, secret-scanned and quoted with `> ` on
every line, with a zero-width space after each `@`: no quick action, no mention.

## 8. Restart

Every note has its intent saved before the request; a note with an intent is not sent again. A
review run cut off is resumed like any run, found by the merge request it revises; one that never
began gives its round back.

## 9. Not confirmed by the documentation

- The members endpoint (the page returned 404 when it was read): path, the value 30, the 404 for a
  non-member, and that `read_api` suffices.
- That note ids grow with time, and the order of notes in a discussion (the client sorts by id).
- That a quick action inside a quote is not run, and whether one is run at all for a note created
  through the API. The documentation only says a command "must be entered on a separate line"
  starting with `/`.
- That `GET /personal_access_tokens/self` answers for a project or group access token.

## 10. Out of scope

Plain comments; "request changes" as a trigger; resolving, approving, merging; a run per thread; an
allow list of reviewers; merge requests the listener did not open; the console.

## 11. Risks

- Anyone with the Developer role in the project can make the listener change the merge request.
  The earlier notes of a thread may be written by anyone and are part of the task text.
- A reviewer who answers the questions in the listener's own thread instead of the comment's
  thread gives the next run only that thread.
- A thread whose newest note was refused for the role and is older than `seen` is never read again.
- A merge request left open is read at every poll, for ever.
