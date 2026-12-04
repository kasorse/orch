# Exit codes and CI

| code | meaning |
|---|---|
| 0 | completed, and what was asked was delivered |
| 1 | a run that cannot be used, an unexpected error |
| 2 | configuration, dependency, usage, credentials, the delivery checks |
| 3 | a provider failed |
| 4 | the workflow failed or a limit stopped it (a red test, budget, no progress, `task needs input`) |
| 5 | cancelled |
| 6 | completed, but needs a person: no merge request was opened (and nobody said no), or `review` failed |

`run`, `resume` and `review` without a terminal need `--mode auto` (or `plan`, `accept-edits`)
and refuse at once otherwise. With `--output json` stdout carries exactly one line
(`run_id`, `status`, `exit_code`, `branch`, `commit`, `mr`, `review_verdict`, `cost_usd`,
`report`, …) and everything else goes to stderr:

```
orchestrator run --jira "$JIRA_KEY" --mode auto --output json > result.json
orchestrator review --base "$CI_MERGE_REQUEST_DIFF_BASE_SHA" --head "$CI_COMMIT_SHA" --mode auto --output json
```

The `Dockerfile` in the repository root builds an image with git, bubblewrap and a pinned claude
CLI (no image is published), and [`examples/ci/`](../examples/ci/) has a `.gitlab-ci.yml` with an
implement job and a review job; in CI use `--claude-auth api`. See `MVP.md` §4 and §50.10.
