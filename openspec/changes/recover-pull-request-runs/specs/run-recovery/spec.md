## Purpose

Define which stalled workflow runs ZeroBill can cancel and rerun when a pull
request triggered them or when other jobs depend on the stalled job.

## ADDED Requirements

### Requirement: Verify pull request runs before recovery

The service SHALL recover a `pull_request` run only while its commit is the head of
exactly one open pull request from the same repository and its workflow file is
identical to the file on the target branch. It SHALL repeat this verification
before each cancellation and rerun request.

#### Scenario: A same-repository pull request run stalls

- **WHEN** an unassigned job of an eligible pull request run is queued on an
  unavailable self-hosted label and a hosted replacement is verified
- **THEN** the service cancels the run and reruns its failed jobs once, and a
  restart repeats neither request

#### Scenario: The pull request cannot be matched

- **WHEN** the pull request comes from a fork, is closed, has a newer head commit,
  or is one of several for the branch
- **THEN** the service sends no request and reports the reason

#### Scenario: The run uses pull_request_target

- **WHEN** a `pull_request_target` run stalls
- **THEN** the service sends no request

#### Scenario: The workflow cannot be verified

- **WHEN** the workflow file differs from the target branch or either file cannot
  be read
- **THEN** the service sends no request

### Requirement: Keep dependent jobs idle and on the verified route

The service SHALL recover a run with jobs that directly or transitively need an
affected job only when each dependent either excludes the run's event, or uses the
affected job's routing variable and cannot start because of the cancellation.

#### Scenario: A dependent only runs on a schedule

- **WHEN** a dependent's condition requires the `schedule` event and the run has
  another event
- **THEN** the dependent does not block recovery, including after GitHub adds it
  to the attempt as a cancelled job

#### Scenario: A dependent could run after cancellation

- **WHEN** a dependent's condition uses `always()`, `cancelled()`, `failure()`
  or `success()` without excluding the run's event
- **THEN** the service sends no request

#### Scenario: A dependent uses another route

- **WHEN** a dependent that can run uses a fixed label or another variable
- **THEN** the service sends no request

#### Scenario: A dependent has progressed

- **WHEN** a dependent is queued, running, assigned to a runner, successful or failed
- **THEN** the service sends no further request and keeps the record for the operator
