## Purpose

Define when ZeroBill routes jobs to a second self-hosted pool.

## ADDED Requirements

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

- **WHEN** no fallback runner has been online for longer than the grace period
- **THEN** the service stops selecting it

### Requirement: Recover stalled runs onto the fallback

The service SHALL accept a usable fallback as the replacement for guarded recovery. It
SHALL NOT move runs onto the primary self-hosted pool.

#### Scenario: The primary pool stops with jobs queued

- **WHEN** an eligible run is stalled on the primary label and the route selects the
  fallback
- **THEN** the service recovers the run under the existing recovery checks
