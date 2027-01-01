## Purpose

Distribute eligible private work across free hosted capacity and trusted local hosts while preserving owner boundaries and queued work.

## ADDED Requirements

### Requirement: Test Studio first in isolation

The trial SHALL use GitHub’s Scale Set Client first with one private repository, a dedicated label and one scheduler. Before building a routing mechanism, the operator SHALL verify when existing variable changes affect actual placement. Production routes SHALL remain unchanged.

#### Scenario: Studio fills while jobs arrive

- **WHEN** a compatible new job can use safe Studio capacity
- **THEN** it prefers Studio and only new jobs beyond safe capacity may overflow to verified included hosting under enforced spending blocks
- **AND** simultaneous submissions SHALL NOT be assumed to see separate variable values

#### Scenario: Overflow cannot be guaranteed

- **WHEN** placement timing, eligibility or zero cost cannot be proved
- **THEN** report the limitation and wait without paid fallback, moving, cancelling or rerunning queued work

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

Outside the isolated trial, hosted-first Linux routes SHALL prefer compatible free hosted providers using existing usage ordering, holds and pauses, followed by the shared local primary. Zero reserve SHALL require confirmed provider spending blocks. The controller SHALL account for in-flight usage and shared billing once. It SHALL preserve verified writes and existing recovery safeguards.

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

#### Scenario: Five jobs queue together

- **WHEN** Studio-only mode has exhausted hosted allowances and three healthy Studio slots can serve five eligible queued Linux jobs
- **THEN** three jobs can overlap on one label and the remaining two wait until capacity returns
- **AND** all five finish once without intervening variable changes, cancellations or paid fallback

#### Scenario: No safe capacity remains

- **WHEN** Studio-only mode has exhausted hosted capacity and Studio has no available slots
- **THEN** eligible local jobs keep their label and wait for safe capacity
- **AND** future selections that prohibit local work use `zerobill-wait` until an eligible route returns

#### Scenario: A hosted outage affects queued work

- **WHEN** a verified outage changes routing for future jobs
- **THEN** queued jobs retain their labels. The trial never cancels or reruns them. Existing guarded recovery remains available outside the trial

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

The controller SHALL evaluate the native scale set client against verified polling before choosing one scheduler per pool. Both paths SHALL support zero warm runners, enforce owner scope, deduplicate capacity across hosts, respect infrastructure restrictions and serve competing eligible owners fairly. Hosted policy changes SHALL remain independent of capacity activation.

#### Scenario: A native session reconnects after capacity drops

- **WHEN** a scale set reports assigned work including running jobs after a reconnect
- **THEN** the controller reconciles aggregate assignments against active, starting and idle capacity once before requesting starts
- **AND** it preserves accepted jobs, withholds unsafe starts and never activates a parallel polling scheduler

#### Scenario: A pool fails native qualification

- **WHEN** native cold starts, owner isolation, recovery or the efficiency comparison fails
- **THEN** use verified polling only after draining and fencing the old scheduler, or keep the existing deployment if neither qualifies

#### Scenario: Hosted policy rolls back

- **WHEN** hosted-first selection fails the private canary
- **THEN** restore verified previous routes without disabling local admission safeguards or spending protection

#### Scenario: A polling pool receives duplicate or missing events

- **WHEN** a job queues in an unchanged parent run with zero guests and duplicate or missing events
- **THEN** the next successful poll detects demand and at most one start is reserved for that attempt
- **AND** cancelled or superseded attempts cannot authorize a new listener

#### Scenario: One scope stays busy

- **WHEN** both owners have compatible waiting jobs and slots become free repeatedly
- **THEN** after any legacy infrastructure reservations, eligible owners alternate with oldest eligible work first and blocked profiles do not prevent smaller eligible work

### Requirement: Restrict deferred learned sizing to compatible future work

ZeroBill SHALL isolate history by verified workload and environment, evaluate all possible matches before offering a smaller listener and preserve queued and running assignments. Predictions SHALL remain advisory until the operator approves a passing trial.

#### Scenario: A light check shares a label with a build

- **WHEN** a check fits 2 GiB and a build eligible for the same listener needs 4 GiB
- **THEN** the controller refuses a 2 GiB listener on that label even if only the check is visible
- **AND** it excludes any host unable to guarantee the shared requirement

#### Scenario: A workflow changes or observations expire

- **WHEN** a matrix variant changes, identity is ambiguous or comparable history is stale or incomplete
- **THEN** the controller retains a safe approved baseline or withholds admission if none fits
- **AND** it never borrows evidence from another scope or resizes queued or active work

#### Scenario: Learning saves memory but delays jobs

- **WHEN** paired trials reduce committed memory but increase p95 completion time
- **THEN** automatic sizing remains disabled or rolls back to safe fixed sizing for future demand

### Requirement: Route without sufficient learning history

Jobs enrolled in the deferred hosted-first policy SHALL retain hosted-first eligibility and require a verified compatible local baseline until 20 fresh comparable successes support downsizing. Unknown or invalid history SHALL never imply that the smallest guest fits.

#### Scenario: A new workflow has no samples

- **WHEN** hosted allowances are unavailable and Studio's approved 5 GiB baseline fits the workload and host budget
- **THEN** the first job may use that baseline and never requires a learned recommendation to start
- **AND** if no safe baseline fits, the job waits with a reported reason

#### Scenario: A rare job runs on a replacement host

- **WHEN** old samples no longer match the hardware or dependencies and hosted runs lack equivalent measurements
- **THEN** no such sample contributes to the 20 successes and prior safety exclusions still apply

### Requirement: Bound disposable learning history

The controller SHALL retain at most 20 observations per profile, 2,000 profiles and 32 MiB of main learning database per owner. It SHALL bound auxiliary disk use and in-memory reads separately and clean daily and before limits are exceeded.

#### Scenario: A profile expires or the store fills

- **WHEN** samples reach 90 days or an incoming observation would exceed a limit
- **THEN** expired evidence cannot influence sizing, inactive profiles expire after 90 days and least recently observed profiles are evicted as needed
- **AND** a duplicate attempt neither extends retention nor consumes a second slot

#### Scenario: An interrupted write leaves history unavailable

- **WHEN** storage cannot recover a complete valid history or lacks space for safe writes
- **THEN** the controller reports degraded learning and uses only verified safe routes without clearing existing exclusions or interrupting accepted jobs
- **AND** a concurrent memory failure still requires an independent exclusion write or an immediate block on affected local starts if the write fails

### Requirement: Trial decisions before activation

Shadow mode SHALL report sample age, commitments, reasons, proposed slots, actual slots and routes without mutating routing, notifications, recovery, registrations or guests. Promotion SHALL require measured improvement, local workload protection, zero interrupted jobs and zero paid minutes.

#### Scenario: A trial harms interactive work

- **WHEN** throughput improves but the AI or 3D regression limit fails
- **THEN** the operator rolls back, retaining safe service for queued labels through drain
