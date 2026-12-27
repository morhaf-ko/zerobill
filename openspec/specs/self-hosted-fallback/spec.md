# self-hosted-fallback Specification

## Purpose

Define when ZeroBill routes jobs to a second self-hosted pool.

## Requirements

### Requirement: Use the fallback only as the last resort

The service SHALL select the fallback pool for `CI_RUNNER` and `BOT_RUNNER` only when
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
