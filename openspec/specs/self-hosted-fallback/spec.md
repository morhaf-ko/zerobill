# self-hosted-fallback Specification

## Purpose

Define when ZeroBill routes jobs to a second self-hosted pool.

## Requirements

### Requirement: Use the fallback only as the last resort

For the shared `CI_RUNNER` and `BOT_RUNNER` routes, the service SHALL select the fallback only when
the primary self-hosted pool and every hosted tier are unusable. Hosted-only routes
SHALL NOT select it.

#### Scenario: Nothing else has free capacity

- **WHEN** the primary pool is down, the hosted allowances are used up and a fallback
  runner is online
- **THEN** the service writes the fallback label instead of `zerobill-wait`

#### Scenario: Better capacity returns

- **WHEN** the primary pool or a hosted tier becomes usable
- **THEN** the next successful check routes new jobs there

### Requirement: Keep a working fallback selected

The service SHALL keep the fallback usable while one of its runners is online, whatever
the age of its queue, and for a short grace period after the last online observation.

#### Scenario: Jobs queue behind each other

- **WHEN** a job on the fallback label waits longer than the queue timeout while a
  fallback runner is online
- **THEN** the fallback stays selected

#### Scenario: A one-job runner is being replaced

- **WHEN** no fallback runner is registered for less than the grace period
- **THEN** the fallback stays selected

#### Scenario: The fallback machine is off

- **WHEN** no fallback runner has been online for longer than the grace period and no
  other provider is usable
- **THEN** new jobs queue on the fallback label and start when a runner returns

#### Scenario: The fallback is paused

- **WHEN** the operator pauses the fallback and no other provider is usable
- **THEN** new jobs queue on `zerobill-wait`

### Requirement: Move queued runs only to a pool that can start them

Guarded recovery SHALL accept a self-hosted replacement only while it has a runner
online and the run's own pool has had none for the grace period. After a cancellation, the
service SHALL keep the run until a rerun is accepted, using any route usable at that time,
including a pool that starts runners on demand.

#### Scenario: The primary pool dies with jobs queued

- **WHEN** an eligible run waits on the primary label, no primary runner has been
  online for the grace period and the route selects an online fallback
- **THEN** the service cancels the run and reruns it on the fallback

#### Scenario: The primary pool is only busy

- **WHEN** a run waits past the queue timeout while a primary runner is online or was online
  within the grace period
- **THEN** the service moves it to free hosted minutes or leaves it queued

#### Scenario: The route changes after the cancellation

- **WHEN** the chosen pool becomes unusable before the rerun
- **THEN** the service waits for the next usable route, including the original label, and
  reruns there

### Requirement: Keep routing when one run cannot be read

The service SHALL skip a run whose jobs GitHub answers with 404 and SHALL still write
routes.

#### Scenario: GitHub lists a run without its jobs

- **WHEN** GitHub lists a run and answers 404 for its jobs
- **THEN** the service counts it in the queue causes and continues the check

### Requirement: Route listed repositories only to the fallback

For a private repository listed in `fallback_only_repositories` or
`ZEROBILL_FALLBACK_ONLY_REPOSITORIES`, the service SHALL match the name
case-insensitively under the configured owner and SHALL select only the configured
fallback provider for `CI_RUNNER`. Discovery, assignments, recovery and status SHALL
use the same scope. Other routes SHALL retain their provider order.

#### Scenario: Another provider is available

- **WHEN** a listed repository reads `CI_RUNNER` and the fallback is unpaused
- **THEN** the service selects the fallback label whether the fallback is online or offline

#### Scenario: Fallback is paused

- **WHEN** the fallback is paused for a listed repository
- **THEN** the service selects `zerobill-wait` for its `CI_RUNNER`

#### Scenario: Invalid repository assignment

- **WHEN** the fallback is missing, its label overlaps a built-in hosted runner
  label pattern, a Blacksmith runner label, the primary label or the waiting
  label, or a listed repository is also listed as hosted-only
- **THEN** configuration fails validation
