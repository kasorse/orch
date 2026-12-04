# Delivery: the commit, the branch and the merge request

### Committing the result

When a run that implemented something completes, `run` (and `resume`) shows what changed
and offers to commit it on the current branch:

```
Changes:
   M fixture.go

Commit message:
  Fix Add to use +

  Orchestrator-Run: 3f2a9c1e-...

Commit to main? [y]es / [N]o / [e]dit message:
```

Nothing is committed without an explicit `y`; `e` lets you replace the first line. The
message is the implementation's one-line `summary_short` (prefixed with the ticket key for
`run --jira`), with no model call; when the model left it out, you are asked to type the
message (empty skips the commit). The commit stages everything the run changed (untracked
files included, ignored files and `.orchestrator/` left out), uses your git identity and
runs your hooks; if it fails, the changes stay staged and the error is printed. A failing
review verdict or a likely secret (`secret_scan.mode: warn`) is shown as a warning above
the question. `run.json` records the commit as `commit`.

It is not offered with `--mode auto`, when the run started on uncommitted changes (they
would end up in the same commit), or when git's config or hooks or a protected path
changed since the run started (`git commit` runs those hooks). See `MVP.md` §42.

`auto_commit: true` in the config commits without the question, in every mode including
`--mode auto` but not `--mode manual` (which still asks), after the same checks. It does not commit when there is a warning (a failing
review, a likely secret) or no `summary_short` to use as the message, nor when the change
matched a `policy.paths` rule with `approval: manual`; it says why and the changes stay in
the working tree. Interactively, the question lists those rules and their files first.

### Taking the result from its branch (worktree runs)

A workflow with `implement` runs by default in its own git worktree under
`$XDG_STATE_HOME/orchestrator/worktrees/` (`~/.local/state/...`), on a branch that starts at
your current HEAD. `orchestrator run --inplace` (or `execution.isolation: inplace`) runs in your
working tree instead, with the commit question above and no push; `run --worktree` overrides an
`inplace` config. Your working tree, index and branch are never touched by a worktree run, so
you can keep working (uncommitted changes are not part of the run; the run warns when there are
some).

The branch is named when the worktree is created: by what your CLAUDE.md, AGENTS.md or
CONTRIBUTING.md say about branch names when `worktree.branch.from_instructions` is set, else by
`worktree.branch.template` (`{id}`, `{key}`, `{slug}`, `{date}`), else `orchestrator/<run-id>`.

When the run completes it ends with a chain: **commit** on that branch, **push** of the branch to
`delivery.remote` (default `origin`), a **merge request** to the branch the run started from
(`delivery.target_branch` when HEAD is detached), and the worktree is removed. The push itself
opens the merge request, with GitLab's push options (title: the commit header, description:
`report.md`): the orchestrator holds no GitLab token and has no API client, and your own git
credentials do the push. With `--mode auto` nothing is asked (the commit still follows the
`auto_commit` rules: not with a warning, a missing `summary_short` or a `policy.paths` rule with
`approval: manual`); in every other mode you are asked before each step, the default is no and a
no stops the chain:

```
Commit to feature/PAY-12-use-plus-in-add? [y]es / [N]o / [e]dit message: y
Push feature/PAY-12-use-plus-in-add to origin? [y]es / [N]o: y
Open a merge request feature/PAY-12-use-plus-in-add → master? [y]es / [N]o: y
Committed 3f2a9c1 to feature/PAY-12-use-plus-in-add: fix: PAY-12 Use + in Add
Merge request !12: https://gitlab.example.com/group/app/-/merge_requests/12
```

The commit message is written by Go: a Conventional Commit type the model proposed from a closed
list, the Jira key, the `summary_short`, and the `Orchestrator-Run` and `Orchestrator-Decision`
trailers. `report.md` in the run directory (status, passed stages, tests, review, what needs
attention) is the merge request description, titled by the repository's instructions (read
with the branch name, `worktree.branch.from_instructions`), else `<KEY>: <summary>` for a Jira
task, followed by the project's `.gitlab/merge_request_templates/Default.md` from the base commit
(its `/assign_reviewer` line sets the reviewers); it escapes everything a model or a ticket
wrote. The push is not repeated and never forced, and a branch that already exists on the
remote is never pushed to. If the push or the merge request fails, or `--mode auto` did not
commit, the run says why, keeps the branch (and the worktree when there is no commit), prints
the command to finish by hand and exits 6. A remote that is not GitLab fails at the push (push
options). Before the worktree is created the run checks that the remote exists, a target is known
and `security.secret_scan.mode` is not `off` (a push publishes the tree); the message names
`--inplace` as the way out. A story whose config says `story: {push: false}` ends each task at the
commit on its branch: no push, no merge request, no remote needed, exit 0, and the command to push
it printed; the story stacks its tasks on the local branches and, once every task is done, lands the
result on the branch it was started from (a fast-forward, or a merge Go makes; git refuses rather
than overwrite your local changes, and the story then exits 6 until a later `story run` lands it),
committing the story's README and As built there when the spec lives in that repository.

If your branch moved on and the merge would conflict, the run says so and lists the files
(`git merge-tree`, git ≥ 2.38); you resolve it with git. A failed or stopped run keeps its
worktree for `resume`, which continues there. `worktree.setup` (for example `npm ci`) runs once
in a fresh worktree before any step, in the test sandbox but with the network. Old worktrees are removed with
`orchestrator runs clean` (branches are never deleted). With `jira.write` (`comment`,
`transition`) a run of a Jira task comments on the issue and moves it after the merge request
was opened; a failure there is a warning. See `MVP.md` §47 and §50.
