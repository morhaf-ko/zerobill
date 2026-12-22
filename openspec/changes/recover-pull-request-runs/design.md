## Which workflow ran

GitHub documents `GITHUB_SHA` for `pull_request` as the last merge commit of the
pull request merge branch. The run's `head_sha` is the pull request head, and
neither REST nor GraphQL reports the merge commit for a run. Checked against live
API responses:

- The pull request's `merge_commit_sha` is replaced when the target branch moves,
  so it can stop naming the commit the run used, including between our
  cancellation and rerun.
- `pull_requests[].base.sha` can lag the actual parent of the merge commit.
- `pull_requests` reflects the current pull request and is empty once it closes.

ZeroBill compares the file at `head_sha` with the file on the target branch. When
both sides of a merge hold the same file, the merge holds it too. Every stage
repeats the check, because a newer push must also stop the rerun: an old run could
otherwise cancel the new one through its concurrency group.

The remaining gap is a target branch that held a different version when the run
started and matches again now, or a pull request retargeted since. Live job names,
labels and assignment are still checked before each request, and the new labels are
verified after the rerun.

## Dependent jobs

The original rule exists because the failed-jobs rerun also schedules dependents,
which could repeat work or start on a fixed, paid runner. A job cannot start before
the jobs it needs finish, so while the needed job is queued its dependents have done
nothing. Two risks remain:

- Cancelling the needed job can start a dependent whose condition uses `always()`,
  `cancelled()`, `failure()` or an expression such as `!success()`. Without a status
  function GitHub applies `success()`, so the dependent is skipped.
- After the rerun, a dependent can start on a runner ZeroBill did not verify.

A dependent is therefore allowed when it has no such status function and uses the
same routing variable as the affected job. It is also allowed when its condition is
a plain `&&` conjunction with a `github.event_name == '...'` term for another event,
because it never runs. Conditions with alternatives, grouping or function arguments
are not evaluated and block recovery. The rules cover transitive dependents.

GitHub adds dependents to the attempt when the needed job is cancelled. Their names
are saved with the cancellation intent so a restart recognizes them. They must be
completed as cancelled or skipped, with no runner and no steps.
