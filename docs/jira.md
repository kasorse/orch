# Jira: a ticket as the task, stories and the listener

### Taking the task from a Jira ticket

```
orchestrator run --jira PMC-2789
orchestrator run --jira pmc-2789 "only the FE part; leave pim-qa alone"
orchestrator run --jira https://yourcompany.atlassian.net/browse/PMC-2789 --mode plan
```

The orchestrator reads the issue once, renders its key and summary, type, parent, a link,
the description and any configured `fields` into plain task text, appends your notes last
(`Operator notes:`), and prints the whole text before deciding anything. From there the run
is exactly a typed `run`. Wiki markup (`{{code}}`, `*bold*`, `#` lists) is passed through
verbatim — models read it fine. A ticket that renders to more than `jira.max_bytes` is
refused, never cut. A moved issue is followed to its new key, with a warning. A URL must be
the issue's `/browse/<KEY>` link on your configured instance; board and search links are
refused.

Add a `jira` section to the config (it is commented out in `orchestrator.example.yaml`):

```yaml
jira:
  base_url: https://yourcompany.atlassian.net   # Data Center: including any context path
  auth: basic                  # basic: Jira Cloud | bearer: Data Center
  email_env: JIRA_EMAIL        # basic only
  token_env: JIRA_API_TOKEN
  fields:                      # optional extra text fields, rendered in this order
    - id: customfield_10035
      label: Acceptance criteria
```

- **Jira Cloud:** create an API token at <https://id.atlassian.com/manage-profile/security/api-tokens>,
  use `auth: basic`, and export your account email and the token:
  `export JIRA_EMAIL=you@example.com JIRA_API_TOKEN=...`.
- **Jira Data Center / Server:** create a personal access token in your Jira profile, use
  `auth: bearer`, leave out `email_env`, and export the token in the variable `token_env`
  names.
- **Custom field ids:** `GET <base_url>/rest/api/2/field` (e.g. `curl -u "$JIRA_EMAIL:$JIRA_API_TOKEN"
  https://yourcompany.atlassian.net/rest/api/2/field`) lists every field with its `id` and
  `name`. Only text fields work; a select, user or number field fails the run with a message
  naming it.

Credentials only ever come from the environment — a `token`, `api_token`, `password`, `pat`
or `email` key in the file is rejected. They are needed only by `run --jira`; a plain `run` and a
`resume` work without them, even with the section configured. A resume never re-reads the
ticket: the task saved when the run started is the task, and the resume header says so
(`Task from PMC-2789, fetched … (not re-fetched)`).

When the ticket cannot be read, nothing is created and no AI is called: bad credentials,
a missing or invisible issue, or a redirect exit 2; Jira being down or answering
unexpectedly exits 3. Details: `MVP.md` §39 and `specs/jira/`.

### Planning and running a story

Some tasks are not one change: they span several services, or are safe only as a sequence of
steps that each leave the system working. A *story* splits such a task into a specification
and ordered tasks; each task is an ordinary run in its own repository.

```yaml
story:
  roots: [..]               # where the service checkouts live, side by side
  max_services: 5
  spec_dir: specs           # in the repository you run the commands in (the story home)
  max_tasks: 12
  max_cost_usd: 20          # optional; the whole story
  max_parallel: 1           # 1..8; ready tasks of different services run at once; --parallel N overrides it
  jira_issue_types: [Epic]  # run --jira on these refuses and points to story plan
```

1. **Plan.** Name the services in the task, e.g. `orchestrator story plan "Partial refunds:
   billing stores the amount, gateway accepts it"`, or take the task from a ticket with
   `story plan --jira PAY-1` (the ticket's components name services too); `--repo NAME` names
   them explicitly. Go finds the checkouts under `story.roots` (no model call), one read-only
   call surveys each of them, and one tool-less call proposes the tasks. Go checks the answer
   and writes `specs/<slug>/` (`README.md`, `SPEC.md`, `tasks/TASK-<ID>-….md`). If the answer
   is a single task, nothing is written and the command that runs it is printed.
2. **Review.** The spec is yours: read it, edit the tasks (their `## Acceptance` items become
   review criteria), commit it. Each service keeps its own `orchestrator.yaml`, which governs
   its tasks.
3. **Run.** `orchestrator story run specs/<slug>` is the approval. Go orders the tasks from
   their `depends_on`, shows the plan and asks once at a terminal; then each task runs as
   `orchestrator run` in its repository, in a worktree on `story/<slug>/<ID>`, stacked on the
   branch of the same-repository task it needs, or, when it needs several tasks of one
   repository, on `story/<slug>/spec`, the story's own branch (Go creates it in each
   repository at the first start), where Go merges their commits first. Your checkouts and
   branches are not touched. `--parallel N` (or `story.max_parallel`, 1 to 8, default 1) runs up
   to N ready tasks at once, each its own run in its own worktree; with more than one, each
   task's output goes to `.orchestrator/stories/<slug>/logs/task-<ID>.<attempt>.log` and the
   console gets one line per start and end. Only tasks of different services run at once: a ready
   task waits while another task of its service runs, and the slot goes to the next service. When
   a task is done Go appends `## As built` to its file and updates the spec's `README.md`. A
   failure stops the story after the tasks already running end; run `story run` again to resume
   it, or `--retry <ID>` to start a failed task over on a new branch. For each task that did not
   pass, the output names the step, the reason and the red test or failed review that led to it,
   and one line lists the ready tasks the stop kept from starting. A task whose run completed
   without a commit (a failing review, a secret warning) blocks the story until you commit in
   its worktree or drop the work. A task whose parents do not merge cleanly on the spec branch
   is `conflict`: Go lists the files and the story blocks until you merge the parents' branches
   on `story/<slug>/spec` yourself (in a worktree of it) and run `story run` again.
   `story status specs/<slug>` prints the table.
4. **Merge.** Each task's branch is pushed and opens one merge request (the children run under
   `--mode auto`, so `story run`'s confirmation is your yes), targeting the branch of the task it
   needs, or `story/<slug>/spec`, which `story run` pushes. A branch is named by its repository's
   rules (`worktree.branch`), `story/<slug>/<ID>` only the fallback. Merge in order, rebasing the
   stack yourself after a review; `story status` shows each merge request.

With `jira.create` (`issue_type`, `link: parent|field`, `labels`, `components`; for the listener,
`link_by_type` links the children of, say, a planned Story by an issue link instead of a parent) and a story
planned from a Jira issue, `story run` creates one child issue per task after you approve,
once: a request that may have reached Jira is never repeated, and an interrupted creation
stops the next start until you set `jira: <KEY>` (or `none`) in the task file. Details:
`MVP.md` §48 and `specs/story/`.

### Running the Jira listener (`orchestrator jira listen`)

The listener takes the Jira tickets labelled `ai-run` and runs each as an ordinary worktree run in
its service's checkout (MVP.md §51, design record `specs/jira-listener/`): one at a time, or up to
`listener.max_parallel` at once, at most one per service (MVP.md §51.14). The run is a call inside the listener's own process, not a child process
(`specs/embed/`): the listener's process environment is the one thing it shapes, once, at start
(the Jira variables are removed from it after the Jira client is built). Add the `listener` and
`gitlab` sections to its configuration file
(`orchestrator.example.yaml` has them, commented), export `JIRA_EMAIL`, `JIRA_API_TOKEN`,
`GITLAB_TOKEN` and the provider's credential, and start it in a working directory:

```bash
orchestrator jira listen --config orchestrator.yaml        # poll until SIGTERM
orchestrator jira listen --config orchestrator.yaml --once # one poll and its ticket, then exit
orchestrator jira listen --claude-auth login               # every run uses the CLI's login
```

A ticket names its service with a label `service:billing` (or a component of that name) and, when
the checkout is not there yet, its GitLab project with `gitlab:backend/billing`; with a single
`gitlab.allowed_groups` group the service's name is enough: the project is `<group>/billing`. The reporter
must be one of `listener.query.reporters`; the label alone starts nothing. The outcome is a
comment starting `[orchestrator]` (`listener.signature: false` leaves that line out) and a transition: merge request opened → `done`; an unclear
task, an unknown service or a ticket that is too long → `blocked` (answer in a comment and move
the ticket back to the queue's status); a red run → `failed`; a provider or network failure →
`retry`, without spending one of `max_attempts`. A ticket moved back to the queue after its run
stopped or failed (not for input) continues that run, `resume` under the current configuration,
in its worktree: raise `limits.max_fix_iterations` or fix what failed before you move it. A new
run starts instead when the summary, description or fields were edited since the run started (a
comment alone does not count, it is not read by the resumed run), or when the ticket has the label
`ai-restart` (`listener.labels.restart`), which the listener then removes: its account needs the
permission to edit the issue.

`listener.progress: true` is for one more comment, posted when the ticket's run starts and edited
at each step (the step, the attempt, the branch; nothing a model wrote), so a ticket in progress
says where its run is (MVP.md §51.17, design record `specs/listener-ticket/`). The outcome comment
stays a separate one, after the progress comment's last edit (`Run <id> ended: <outcome>; see the
comment below.`); a restart that resumes the run edits the same comment. The key is off by default,
and the account needs the permission to edit its own comments. A failed write of it is a log line:
the run and its outcome go on as without it.

`listener.labels.stages` lets a label pick the stages, as `run --stage` does (MVP.md §51.18): with
`ai-quick: [development, testing]`, a ticket labelled `ai-quick` is implemented and tested without
an investigation, and no decision provider is asked. A set either has `development` or is only
`research`/`investigation` (a question); `testing` or `review` without development is a config
error. Two such labels with different sets on one ticket block it, with a comment naming both. A
ticket without such a label is decided as before; a resumed run keeps its stages.

**A question is answered on the ticket.** A run without development, whether a label or the decision
chose its stages, opens no merge request: its answer is posted as a comment (`[orchestrator] Answer
(run <id>, stages: investigation):`, then the answer) and the ticket moves to `done`; there is no
pipeline or review to wait for. The answer is a model's text: what looks like a secret is redacted,
wiki markup is escaped, and beyond 24 KiB it is cut with a line naming the run, which has it whole.
Everyone who reads the ticket reads it, also those without access to the repository, and a secret
quoted in prose that matches no known pattern is not caught. A run that leaves no answer ends
`failed`. A ticket moved back to the queue starts a new run that reads the answer with the rest of
the discussion, within `jira.max_bytes`.

With `listener.blockers`, a ticket with an "is blocked by" link (`blockers.link_type`) to one not
in `done_statuses` waits, unclaimed, and is picked by a later poll once its blockers are done
(MVP.md §51.3). With `listener.max_parallel` above 1, each run's progress goes to
`.orchestrator/listener/logs/<KEY>.<attempt>.log` and stderr has one line per start and end.

**An Epic becomes child tickets** with `listener.story` (MVP.md §51.13, design record
`specs/listener-story/`). Label the Epic `ai-run`; name the services with `gitlab:<group>/<path>`
labels (or `service:<name>`, and `ref:<name>` below, with a single allowed group), or let a model
choose them from the allowed groups' projects (a read-only API token in `gitlab.api_token_env`); add
`ref:<group>/<path>` for a repository the work reads from but does not change. The listener moves the Epic to `start`, surveys each reference (a target service is not
surveyed: its child's run studies it), states the requirements it understood and writes them as a
comment on the Epic (`specs/listener-requirements/`). Where a choice has a reasonable default it
takes it, and a question the code may answer is first looked up in the references and the targets
(checked out for it, read only); both are listed on the Epic as decided without asking, for you to
correct. If anything is still unclear it stops: the Epic goes to `blocked` with the numbered
questions and no child is created; answer in a comment and move the Epic back to the queue, and the
next plan reads every round of answers. Otherwise it specifies the tasks from
the requirements, written in the targets' terms (a brief of each target from its `CLAUDE.md`, `AGENTS.md`
and `README.md`, and its code where they fall short: its architecture and business rules), one task per service unless its work is large,
and creates one child per task (`jira.create`), its description the task's own compact text and the plan's contracts it names, in the queue's status with the labels the poll picks,
links the tasks of one service so that each waits for the previous one (`listener.blockers`), and
comments on the Epic, which stays at `start`: moving it to done is yours. The children then run as
any ticket, those of different services in parallel. The listener's own account must be in
`listener.query.reporters`, or it would never pick the children it made. An Epic that already has
children the listener made is `blocked`; `ai-restart` plans it again with new children. Without
`listener.story` an Epic is refused as before. The children's contracts between services are written
from the requirements, not from the services' code, so a front-end child running in parallel with
its back-end child may guess another shape: with `listener.story.queue_children: false` you queue
the second child once the first is merged.

In Docker:

* **The working directory is a volume.** The clones (`listener.services_dir`) and
  `.orchestrator/listener/` (the state, the lock, the task files, the run logs, the Epics' plans)
  must survive a restart; that is how a ticket interrupted by `docker stop` is resumed. Run one
  listener per volume.
* **Probe `.orchestrator/listener/heartbeat.json`.** The listener opens no port; it writes what
  it is doing to that file (`state`: `idle`, `busy`, `backoff` or `stopped`; the last poll, the
  tickets in a slot, the outcomes since the start) at every poll, when a run starts or ends, and at
  least every `poll_interval`. While the listener is alive the file is never older than an hour,
  so a liveness probe is its age: `find .orchestrator/listener/heartbeat.json -mmin -120 | grep -q .`
  (MVP.md §51.9). A service that embeds the listener gets the same value in `Options.OnStatus`.
* **`listener.pipeline` makes a ticket done only when its merge request's pipeline is.** Without
  the key a ticket is done when the merge request is opened. With it (and
  `gitlab.api_token_env`, a read-only token) the ticket stays in the `start` status with one
  comment, the listener reads the pipeline at every poll, and a job that failed on its own script
  gets up to `max_fixes` fix runs: a new commit on the same merge request, made from the end of
  the job's log. A pipeline that stays red, or failed for another reason (a runner, a timeout),
  ends the ticket `failed` with the jobs named in the comment. A fix run stopped because it
  changed a protected path ends it `blocked`, naming the file: settle it (make the change yourself
  or change `security.protected_paths`) and move the ticket back to the queue. A failed or blocked
  ticket moved back while its merge request is open goes on from the pipeline, not from scratch
  (the restart label starts a new run). The run's own tests are still
  `test.command`: a job the sandbox cannot reproduce is fixed blind, and `max_fixes` is the limit
  (MVP.md §51.15). To turn it on:

  1. Create a GitLab token with the `read_api` scope only, for a user who can see the pipelines and
     job logs of the projects under `gitlab.allowed_groups`, and export it:
     `export GITLAB_READ_TOKEN=…`.
  2. Add to the listener's `orchestrator.yaml`:

     ```yaml
     gitlab:
       api_token_env: GITLAB_READ_TOKEN
     listener:
       pipeline:
         max_fixes: 2   # 0..5; 0 only waits and reports
         timeout: 2h    # 10m..24h, per pipeline
     ```

  3. Run `orchestrator validate`, then restart the listener. It checks the token at start and
     refuses one that can write.
  4. Check it on one ticket: after the merge request opens, the ticket gets the comment about
     waiting, and `heartbeat.json` lists it under `watching`. A green pipeline moves it to done; a
     red one starts a fix run, seen as a new commit on the same merge request.
* **`listener.review` answers the review comments on the merge request.** After the ticket is
  done (in your review status) the listener keeps reading its merge request's threads until the
  merge request is merged or closed. A comment in a thread by a project member with the Developer
  role or above starts one more run: a new commit on the same merge request, and a reply in the
  thread (`Addressed in <sha>`). A comment that is not clear enough gets the run's questions as a
  reply instead. Nothing of this goes to Jira, the reviewer resolves the threads, and
  `max_rounds` bounds the runs per merge request (MVP.md §51.16). To turn it on:

  1. `gitlab.token_env`, the token the listener pushes with, needs the `api` scope: a reply in a
     thread is an API write. `gitlab.api_token_env` stays the read-only token (step 1 above).
  2. Add to the listener's `orchestrator.yaml`:

     ```yaml
     listener:
       review:
         denied: [ci-bot]   # usernames whose comments start nothing; the listener's own never do
         settle: 10m        # the newest comment must be this old: a review is answered once
         max_rounds: 3      # 1..10 runs per merge request
     ```

  3. Run `orchestrator validate`, then restart the listener. It refuses to start when the push
     token lacks the `api` scope.
  4. Check it on one merge request: write a comment on a line of the diff (a thread, not a plain
     comment), wait `settle` and a poll, and look for the new commit and the reply.
     `heartbeat.json` lists the ticket under `reviewing`.

  Know the limits: only threads are read, not plain comments; whoever has the Developer role in
  the project can give the listener work; a ticket moved back to the queue is not picked up while
  its merge request is open.
* **`acceptance` writes a ticket's end-to-end tests first, in their own repository, and runs them
  against the deployed change.** It goes in the *service's* run configuration (a run you start by
  hand refuses it) and needs `listener.pipeline`, because the check follows the green pipeline that
  deployed the merge request's branch. A ticket with one of `when.labels` (none: as before) gets:
  1. a run in the tests' repository (`project`, cloned as the service named by its last segment and
     run under its own configuration) that writes or changes the tests and pushes them as a
     **Draft** merge request; the model lists the test methods it wrote, and the listener checks each
     against the diff;
  2. with `red_first`, the check against the shared environment, without the change: tests that
     already pass test nothing, and the ticket is `blocked` before the service is touched;
  3. the service's run, given the tests' diff as read-only text (it never sees the other
     repository), its merge request and pipeline as usual;
  4. after the green pipeline, the check against the deployed branch. Exit 0: done, the comment
     names both merge requests and the tests (the tests' one stays a Draft for you to mark ready).
     Exit 1: a fix run on the service's merge request, with the check's output as data, up to
     `max_fixes`, then `blocked` with the tests named. A fix never changes the tests: a fix run
     that finds a test contradicting the ticket changes nothing and the ticket is `blocked` with its
     explanation, for you to decide. Any other exit, or the timeout: `failed`, no fix.

  ```yaml
  acceptance:                          # in the service's orchestrator.yaml
    when:
      labels: [ai-qa]                  # required; not the queue, restart or stage labels
    project: my-group/my-service-qa    # the tests' repository, under gitlab.allowed_groups
    instructions: acceptance/qa.md     # optional text for the write run, at most 16 KiB
    check:
      command: "sh acceptance/check.sh"  # runs in a worktree of the tests' branch, as test.command does
      timeout: 30m                     # 1m..2h
      env_pass: [QA_DB_PASSWORD]       # the check alone gets these, credentials included
    red_first: true
    max_fixes: 2                       # 0..5
  ```

  The check command is yours and is trusted like `test.command`: it runs in the tests' sandbox and
  environment (their `test.env_pass`) and gets `ORCH_ACCEPTANCE_TESTS` (`<path>#<method>` joined by
  `,`; turn it into your runner's selection), `ORCH_ACCEPTANCE_ENV` (the merge request's source
  branch, empty for the red-first run; derive the environment's address from it) and
  `ORCH_TICKET`, plus the variables of `check.env_pass`: an end-to-end test logs in to the
  environment, so these may be credentials (`test.env_pass` refuses them); the write run's
  `test.command` never gets them, their values are redacted from the check's output, but the tests
  the model wrote can read them, so name only test credentials of a non-production environment.
  Exit 1 must mean only "tests failed": use another code when there are no results
  or the environment is not there. Its output stays in the ticket's run
  (`logs/acceptance-check.*`), never in Jira. Only the listed methods run, never the whole suite.
  `ai-restart` updates the tests' open Draft instead of starting over. Before relying on it, check
  on one ticket that the deployed environment is reachable from the listener and is up when the
  pipeline ends (MVP.md §51.19).
* **Set `listener.retention`** (`720h`, say; at least `24h`). Without it nothing is ever removed:
  the state, the task files, the logs and each service's runs and the worktrees of failed runs
  grow until the volume is full. With it the listener, once a day and while no run is in
  progress, forgets the tickets finished longer ago and removes the runs that old with their
  worktrees; branches and the Epics' plans stay. A forgotten ticket moved back to the queue
  starts as a new one (MVP.md §51.9).
* **Size the container for `max_parallel`**: each slot is a compile and a test run of a service
  (a Go service's compile peaks near 1 GB); the listener checks nothing about it.
* **Give the stop timeout enough for a step to end** (`docker stop --time` or
  `stop_grace_period`): on SIGTERM the listener cancels every run in progress (the provider call
  aborts, the test process is killed) and waits for the calls to return; a SIGKILL before that
  leaves the tickets in the start status for the next start, which resumes them. An Epic's plan cut
  off by a stop is planned again from the start.
* **Check the Jira workflow first.** The `start` transition must be allowed from the status in
  `query.statuses` (it is the only lock: a second listener's claim fails), and `start`,
  `blocked`, `failed`, `done` and `retry` must exist as transitions from the statuses the ticket
  can be in, with no required screen fields the REST call cannot fill.
* **A cloned repository's `orchestrator.yaml` is trusted**, test command and `worktree.setup`
  included, because its group is in `gitlab.allowed_groups`. Allow only groups whose members you
  trust to run code on this machine. A repository without the file runs under
  `<listener.configs_dir>/<service>/orchestrator.yaml`, else `listener.default_config`.
* The GitLab token reaches only git, through a credential helper the listener configures for
  `gitlab.base_url`; it is in no URL, `.git/config`, log or comment, and not in the provider
  CLIs' or the test command's environment. The Jira variables are in no process a run starts.

#### Tasks from Slack (`listener.slack`)

With a `listener.slack` section the same listener also takes tasks from Slack (MVP.md §51.20, design
record `specs/slack-listener/`): mention the bot in a channel, or write to it directly, and the
message becomes a run in the same slots, checkouts and state as the tickets. Create the Slack app
from `examples/slack-app-manifest.yaml` (Socket Mode: the listener connects out and still opens no
port), install it, export its bot token and app-level token, and name them in the configuration
([Configuration](configuration.md) lists every key):

```yaml
listener:
  slack:
    bot_token_env: SLACK_BOT_TOKEN
    app_token_env: SLACK_APP_TOKEN
    users: [U0123456789]       # who may start a run; anyone else gets one reply
    mode: auto                 # a message runs at once; approve: its plan waits for Run
    channels:
      C0123456789: billing     # this channel's messages go to billing
```

With `mode: approve` a message first gets a plan: the run decides its workflow and stops, and the
thread gets the plan (the workflow, the complexity, each stage's probability and threshold, the
decision's cost, the run ID) with **Run** and **Cancel**. Run, pressed by anyone in `users`, resumes
that run in the service's slot as `mode: auto` would have run it, and the plan's message says who
approved it; Cancel ends the task. A second click, or one on a task already decided, expired or
finished, starts nothing and the message says so; a click from anyone else does nothing. A plan
nobody decides within `expire` (24h by default) ends `expired` and loses its buttons. A planned task
outlives a restart: its buttons still work. Only Run starts the planned run; the plan was fixed on
the checkout as it was then, so a long wait resumes on an older base.

A task too unclear to start (the clarity check stays below `policy.clarify.threshold`) gets its
questions in the thread instead of an outcome: the open points, the assumptions the run would make,
and **Run anyway**. Answer by mentioning the bot in the thread (in a direct conversation, just reply
in the thread): your reply is added to the task under `Answer in the thread:` and the task runs
again, as a new run; the questions' message says who answered. A task takes at most 3 answers.
**Run anyway** runs it again with the open points as they are: the run records
`task.clarification.status: overridden` with `overridden_by: slack:<your user ID>`, and nothing else
(no flag, no config key) can do that. With `mode: approve` both lead to a new plan with Run and
Cancel first. Questions nobody answers within `expire` end `expired`, and they outlive a restart.

A message names its service with a leading `billing: …`, else the channel's, else through the
ticket it names (`PAY-12`, or a link to this listener's Jira), whose text the run then takes with the
message as your notes; the listener only reads that ticket, and refuses one the Jira flow has in
progress. A Slack task and a ticket of one service never run at once: the message waits for the
service's run (it gets `:eyes:` and "Queued for *billing*, 1 ahead.") and takes the slot when the run
ends. Its thread gets one progress message, edited at each step, then the outcome: the merge request's
link, or the answer of a question, or why the run did not deliver, with its cost and run ID; the
message gets `:white_check_mark:`, `:warning:` or `:x:`. Nothing goes to Jira, and the merge request
is not watched by `listener.pipeline` or `listener.review`. A task cut off by a stop is resumed when
the listener starts again; a message sent while it was down is not read. Slack refusing a token
stops the listener (exit 2), like Jira's. The tokens never reach a run's processes, and
`heartbeat.json` counts the Slack tasks by phase under `slack`.

The thread shows Go's texts and, for a question, the model's answer with what looks like a secret
redacted: mapping a channel to a service shows them to everyone in the channel.

#### As a library

The listener can also run inside a Go service of your own, as one of its runners, instead of
as the `orchestrator` binary. Import `github.com/kasorse/orch` (the package
`orchestrator`, which exports `Listen`, `Embedded` and the `Status` the listener reports to
`Options.OnStatus`; `go doc` shows what the host must know).
Call `orchestrator.Embedded(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)` first in `main`, so
that the service answers git's credential helper and the verify server when the listener
starts it, then `orchestrator.Listen(ctx, orchestrator.Options{Dir: ..., Config: ...})`. The
process becomes the listener's: it changes the process environment and holds a lock in `Dir`
(a volume), so run one per process and one replica per volume. `examples/embed/` has the smallest
host (`main.go`) and the README for the service on the platform: its `Dockerfile`, CI file,
deployment values, configuration files and the host's duties as a checklist. The design is
`specs/embed/`; the summary is MVP.md §53.
