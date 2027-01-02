# compatible-job-routing Specification

## Purpose

Distribute eligible private work across free hosted capacity and trusted local hosts while preserving owner boundaries and queued work.

## Requirements

### Requirement: Finish one private Linux pilot without changing routes

The pilot SHALL use one scheduler, verified polling and one private Linux test repository with zero standby VMs. It SHALL preserve existing routes, spending blocks and free hosted fallback. It SHALL NOT use paid fallback, cancel jobs to reroute them or require new credentials.

#### Scenario: A pilot job completes

- **WHEN** a pilot job finishes
- **THEN** the operator verifies which runner ran that job and records its queue, guest startup, job start, finish and cleanup times

#### Scenario: Capacity runs out

- **WHEN** jobs queue and no safe slot is free
- **THEN** they stay queued on their label until capacity returns
- **AND** no route changes, paid fallback or cancellation moves them

### Requirement: Qualify a workload before expanding access

The operator SHALL examine recent runs by event and verify every consumer of the routing variable before enrollment. An unsupported trigger, deployment or reusable workflow SHALL keep its working route.

#### Scenario: A manual check passes but routine work differs

- **WHEN** a manual check passes but a pull request sharing the variable cannot be verified
- **THEN** the controller SHALL NOT take over that variable and the operator SHALL require evidence from a compatible active workflow before expanding access

### Requirement: Scope routes by owner and workload

ZeroBill SHALL keep one writer per owner, isolate state, access and billing by scope, and enroll only verified private compatible routes. Public repositories SHALL be excluded from managed registration, recovery and writes. Existing defaults, restrictions and pauses SHALL survive enrollment.

#### Scenario: An organization and a personal account share hardware

- **WHEN** both owners request work and a physical slot is free
- **THEN** only one pending or live registration may own it, with the personal listener scoped to one repository or the organization listener restricted to approved trusted repositories
- **AND** other scopes cannot inherit the workspace, credentials or writable caches

#### Scenario: A repository changes visibility or owner

- **WHEN** a queued private job loses its verified scope before registration
- **THEN** the controller withdraws eligibility and refuses new registration or recovery for that scope

#### Scenario: Studio-only rollout has no matching capacity

- **WHEN** Studio-only mode is selected and infrastructure and enrolled unsigned Apple jobs wait with no matching capacity
- **THEN** infrastructure waits on `zerobill-wait` for verified free hosted capacity and Apple work waits on its dedicated Studio label
- **AND** neither may spill into general Linux or paid hosted capacity

### Requirement: Prefer verified free capacity for enrolled Linux jobs

Outside the pilot, hosted-first Linux routes SHALL prefer compatible free hosted providers using existing usage ordering, holds and pauses, followed by the shared local primary. Zero reserve SHALL require confirmed provider spending blocks. The controller SHALL account for in-flight usage and shared billing once. It SHALL preserve verified writes and existing recovery safeguards.

#### Scenario: A provider approaches exhaustion

- **WHEN** a hosted-first route has one allowance exhausted after pending claims and another compatible tier has verified included capacity
- **THEN** the next successful reconciliation selects the available tier for future jobs despite an existing hold on the exhausted provider

#### Scenario: Billing data cannot support a decision

- **WHEN** usage is stale, incomplete, unbounded or lacks spending protection
- **THEN** no new hosted decision or rerun relies on that provider
- **AND** failed required reads block writes and surface any stale route

#### Scenario: A slot cannot guarantee a job’s memory

- **WHEN** a job requires at least 4 GiB and any matching Studio slot cannot guarantee it at full concurrency
- **THEN** the controller rejects shared enrollment for that route

#### Scenario: No safe capacity remains

- **WHEN** Studio-only mode has exhausted hosted capacity and Studio has no available slots
- **THEN** eligible local jobs keep their label and wait for safe capacity
- **AND** future selections that prohibit local work use `zerobill-wait` until an eligible route returns

#### Scenario: A hosted outage affects queued work

- **WHEN** a verified outage changes routing for future jobs
- **THEN** queued jobs retain their labels. The pilot never cancels or reruns them. Existing guarded recovery remains available outside the pilot

### Requirement: Tell unknown usage from exhaustion

Missing, stale, incomplete or unbounded usage SHALL be treated as unknown. An allowance SHALL be called exhausted only on fresh, complete usage. Neither state SHALL permit new hosted work on that provider. The operator SHALL check provider state and any Studio hold with the existing checks.

#### Scenario: No hosted provider is available while Studio is held

- **WHEN** every hosted provider is unknown, exhausted or otherwise ineligible and Studio is held for AI work
- **THEN** the hold stays, no guest starts and new selections use only the pool label, or `zerobill-wait` where local work is prohibited
- **AND** the operator records unknown usage as unknown, never as exhausted, and does not assume that a route change moves queued jobs

#### Scenario: A failed read leaves a hosted label in place

- **WHEN** a required usage read fails while a variable holds a hosted label
- **THEN** no write occurs and the existing warning says that the route can still reach that provider

### Requirement: Select Studio as the only local CI host

Explicit Studio-only mode SHALL accept only the pinned Studio identity and its own dispatch state. It SHALL preserve owner boundaries, lease checks, drain and freeze semantics. It SHALL exclude infrastructure from local demand and SHALL NOT contact Casa or require its capacity report. Existing two-host and Casa-only modes SHALL retain their defaults and restrictions.

#### Scenario: Studio reports after startup

- **WHEN** Studio-only mode starts or Studio reboots
- **THEN** no work is offered until authenticated Studio evidence guarantees the job minimum
- **AND** a verified Studio profile can qualify without the legacy Casa memory ceiling

#### Scenario: Invalid host configuration

- **WHEN** Studio-only mode lacks the Studio pin, includes another host, conflicts with another mode or opens another mode’s dispatch state
- **THEN** the controller refuses startup without writing state or issuing a lease

### Requirement: Confine a Casa-only controller to one dedicated repository

The controller SHALL offer work without Studio only when the operator sets the explicit Casa-only option that is off by default. That option SHALL accept exactly one pinned host, Casa, and exactly one owner with one private repository on a dedicated label. The controller SHALL NOT list the owner's other repositories, and SHALL refuse an infrastructure label, since the operator keeps infrastructure jobs off that host. Casa SHALL meet every guarantee, lease, drain and freeze rule of a shared pool.

#### Scenario: A legacy two-host deployment has an infrastructure reservation

- **WHEN** a fallback-only infrastructure route requires Casa
- **THEN** the controller preserves its pause rule and reserves infrastructure demand before offering shared jobs

#### Scenario: Casa runs the dedicated repository's job

- **WHEN** the option is set, Casa has shown its guarantee since the controller started and the repository has a verified queued job
- **THEN** Casa gets the only offer, without a Studio report or an inventory of the owner's repositories

#### Scenario: A two-host config loses a host

- **WHEN** the default two-host mode is selected and Studio's or Casa's certificate is missing from the config
- **THEN** the controller refuses to start and never falls back to one host

#### Scenario: Dispatch state is reused under the other setting

- **WHEN** a controller opens state that was initialized for another host mode
- **THEN** it refuses to start, sends nothing and leaves the state unchanged

### Requirement: Discover demand from zero

The controller SHALL discover demand by verified polling with one scheduler per pool. It SHALL support zero warm runners, enforce owner scope, deduplicate capacity across hosts, respect infrastructure restrictions and serve competing eligible owners fairly. Hosted policy changes SHALL remain independent of capacity activation.

#### Scenario: Hosted policy rolls back

- **WHEN** hosted-first selection fails a private canary
- **THEN** restore verified previous routes without disabling local admission safeguards or spending protection

#### Scenario: A polling pool receives duplicate or missing events

- **WHEN** a job queues in an unchanged parent run with zero guests and duplicate or missing events
- **THEN** the next successful poll detects demand and at most one start is reserved for that attempt
- **AND** cancelled or superseded attempts cannot authorize a new listener

#### Scenario: One scope stays busy

- **WHEN** both owners have compatible waiting jobs and slots become free repeatedly
- **THEN** after any legacy infrastructure reservations, eligible owners alternate with oldest eligible work first and blocked profiles do not prevent smaller eligible work

### Requirement: Trial decisions before activation

Shadow mode SHALL report sample age, commitments, reasons, proposed slots, actual slots and routes without mutating routing, notifications, recovery, registrations or guests. Promotion SHALL require measured improvement, local workload protection, zero interrupted jobs and zero paid minutes.

#### Scenario: A trial harms interactive work

- **WHEN** throughput improves but the AI or 3D regression limit fails
- **THEN** the operator rolls back, retaining safe service for queued labels through drain
