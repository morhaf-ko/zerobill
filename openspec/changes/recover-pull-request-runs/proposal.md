## Why

A `pull_request` job queued on a self-hosted label keeps that label when the pool
goes away. ZeroBill moves the routing variable to a hosted label, but the queued
job stays stuck until someone cancels and reruns it. Two rules block recovery:
pull request runs are never eligible, and any job that needs a stalled job blocks
its run, even one that only runs on a schedule.

## What changes

- Recover `pull_request` runs from open same-repository pull requests when the
  workflow file matches the target branch.
- Allow dependent jobs that stay idle during cancellation and reuse the verified
  route, or whose condition excludes the run's event. This applies to every
  supported event.
- Recognize allowed dependents that GitHub adds to the attempt on cancellation.

## Capabilities

### New capabilities

- `run-recovery` covers pull request verification and dependent jobs in guarded
  workflow recovery.

## Impact

`internal/discover` verifies the workflow, `internal/apply` guards the requests and
saves the dependent job names in the recovery record, and `docs/reference.md`
describes the contract. No configuration or token scope changes.
