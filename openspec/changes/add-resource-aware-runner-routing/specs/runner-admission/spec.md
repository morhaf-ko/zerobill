## Purpose

Let hosts lend idle resources to CI and reclaim them without interrupting jobs.

## ADDED Requirements

### Requirement: Give local work priority on Studio

Studio SHALL reserve zero memory for CI. Its total target SHALL be the smaller of three, the safe CPU slot count and the number of whole 5 GiB guests that fit after OS margin, VM overhead and projected local growth. Count each existing guest once, including guests starting or draining. Severe pressure or an exclusive AI or 3D request SHALL set the target to zero immediately.

#### Scenario: Memory limits the total

- **WHEN** CPU permits three and the total safe CI budget is 15, 10, 5 or less than 5 GiB
- **THEN** the target is three, two, one or zero respectively, including at zero GiB

#### Scenario: Guests already consume memory

- **WHEN** two guests run and only 5 GiB remains safe beyond their full commitments
- **THEN** at most one more may start and a repeated observation cannot authorize a fourth

#### Scenario: A render begins

- **WHEN** forecast growth leaves room for two guests but CPU permits only one
- **THEN** the host reduces the target to one even before memory pressure becomes severe

### Requirement: Reclaim guests safely

The agent SHALL close excess slots to new assignments immediately, drain accepted jobs and stop excess Lima guests gracefully. It SHALL count resources as committed until it confirms shutdown. It SHALL reconcile actual guests and runner state before admitting work after restart and restore at most one slot per sustained healthy window.

#### Scenario: Demand falls during a job

- **WHEN** the target drops to zero with one idle guest and one assigned guest
- **THEN** the idle guest stops now and the assigned guest stops after completion without taking another job

#### Scenario: Shutdown fails or assignment races withdrawal

- **WHEN** a stop fails or the agent cannot rule out an assignment
- **THEN** it reports the blocked drain, retains the commitment and never forces shutdown or cancels work

#### Scenario: A host restarts under pressure

- **WHEN** saved state says three slots but current pressure requires zero
- **THEN** no listener starts and the agent drains any surviving guests
- **AND** a brief healthy sample cannot reopen a slot

### Requirement: Bound Casa concurrency

Casa SHALL share one 5 GiB ceiling across two general slots including infrastructure. Host CPU, memory, swap, I/O pressure and service health SHALL reduce admissions down to zero. A third slot SHALL remain disabled unless a separate lightweight benchmark passes within that same ceiling and the operator enables it.

#### Scenario: Storage stalls

- **WHEN** Casa reports severe I/O pressure with one busy slot
- **THEN** the job finishes and no new job starts until sustained recovery

#### Scenario: A third job requests a browser

- **WHEN** two general slots are occupied and the lightweight trial is enabled
- **THEN** only explicitly approved lightweight work may use the third slot and it cannot match general or infrastructure jobs

### Requirement: Limit control to trusted hosts and fresh observations

Only one applied controller SHALL issue expiring host-specific admission limits. Agents SHALL enforce stricter local limits independently, accept only authenticated in-scope requests and deny new work on missing, stale or invalid evidence. CI jobs SHALL have no access to the control channel or host credentials.

#### Scenario: A lease expires or a message is replayed

- **WHEN** telemetry or authority expires, or a stale command arrives after reboot
- **THEN** the agent admits no new jobs without fresh valid authority, drains safely and reports the reason

#### Scenario: A caller requests another guest

- **WHEN** a request names an unmanaged VM, another host or an arbitrary command
- **THEN** the agent rejects it without executing it
