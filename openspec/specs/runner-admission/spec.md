# runner-admission Specification

## Purpose

Let hosts lend idle resources to CI and reclaim them without interrupting jobs.

## Requirements

### Requirement: Bound the on-demand Linux trial

Studio SHALL keep zero standby VMs and charge 4 GiB and two CPUs plus measured overhead for its one configured disposable guest. Each guest SHALL serve at most one job. The qualification SHALL configure one slot. A higher count SHALL require a separately qualified change.

#### Scenario: Cold demand arrives

- **WHEN** Studio can safely advertise capacity but has no verified unmet demand
- **THEN** keep zero guests until demand arrives and recheck capacity before each start

#### Scenario: Light AI work becomes heavy

- **WHEN** light AI work permits at most one safe guest and heavy AI work begins
- **THEN** stop new starts immediately, preserve unstarted assignments and let active jobs finish
- **AND** withhold the drain receipt until registrations, guests and charges reach zero and memory return is verified

### Requirement: Decide one slot before any scale-up

The qualification SHALL end in a recorded one-slot go or no-go. Go requires the one-slot baseline, verified cleanup, offline and real-guest safety checks including the 4 GiB against 5 GiB comparison, the canary and rehearsed restore, and 10 planned AI and render requests per workload paired with 10 baseline runs, within every 5% limit, with the unexpected wait recorded. The rollout SHALL never interrupt accepted work.

#### Scenario: Only offline evidence exists

- **WHEN** fixture tests pass but a live gate has no recorded result
- **THEN** the gate stays open and the decision is not go

#### Scenario: Every gate passes

- **WHEN** all gates pass with zero paid minutes, unchanged routes and one polling scheduler
- **THEN** go keeps one slot and the pilot repository only
- **AND** it grants no new route, repository, capacity or live approval

### Requirement: Require a usage shortfall before more runner work

Further runner work SHALL stay frozen until a comparison of three complete billing months with verified free allowances is known for every owner and shows a shortfall for at least one. Gaps SHALL be recorded as unknown. A shortfall SHALL NOT by itself approve a live step.

#### Scenario: A month is missing

- **WHEN** usage or the allowance for one of the three months cannot be verified
- **THEN** that month is unknown, the comparison stays open and the freeze remains

#### Scenario: Usage is close to the allowance

- **WHEN** demand in every month is known and within the verified allowance, however close
- **THEN** no shortfall is recorded and the freeze remains

### Requirement: Separate planned and unexpected AI requests

The operator SHALL record an AI or render request as planned only if a session drain has its receipt before the work is ready and is held until the session ends. Any other request is unexpected. Both SHALL require fresh safety evidence and a fresh receipt for every launch, including launches nested in a session drain. Neither SHALL interrupt an accepted job.

#### Scenario: A planned session launches a workload

- **WHEN** a session drain already holds Studio and a workload starts inside it
- **THEN** the launch still waits for its own receipt from fresh samples and inventory

### Requirement: Measure planned and unexpected requests separately

Each workload SHALL have 10 planned requests paired with 10 baseline runs, declared beforehand. Planned requests SHALL meet the 5% limit at nearest-rank p95, timed from when the work is ready to its end, drain waits included. Unexpected requests SHALL have no time limit. Their wait SHALL be recorded separately and never pooled with planned results.

#### Scenario: An unexpected request arrives during a job

- **WHEN** AI work is requested while a CI job runs
- **THEN** admission closes, the job finishes, the work starts only after its receipt and its wait is recorded without a limit

#### Scenario: Planned requests miss the limit

- **WHEN** planned requests exceed the limit or have fewer than 10 samples
- **THEN** local priority is not proven, whatever the unexpected wait was

### Requirement: Give local work priority on Studio

Studio SHALL reserve zero fixed capacity. The host SHALL atomically account for all owners and guest types under one physical CPU and memory limit. Deduct OS margin, local demand and forecast growth. Charge each guest and its measured overhead once, from reservation through verified release. Require fresh evidence for every start and queued demand. Severe pressure or exclusive AI or 3D demand SHALL close admission immediately.

#### Scenario: Studio cannot measure a running guest's resident memory

- **WHEN** a fresh, complete inventory accounts for every VM and only a known running guest's resident memory is unavailable
- **THEN** the default policy SHALL block another start
- **AND** with conservative accounting explicitly enabled, Studio MAY admit another guest only if the lower bound on available memory covers all full commitments and the new charge after deductions, with no credit for unknown residency and all other gates satisfied
- **AND** unknown residency SHALL never count as proof of memory return

#### Scenario: Studio cannot prove the guest inventory or shutdown

- **WHEN** a guest is missing, an unrelated VM other than a verified declared background VM is present, evidence is invalid or stale, or shutdown is uncertain
- **THEN** Studio SHALL refuse new starts even with conservative accounting enabled, retain uncertain charges and preserve accepted jobs

#### Scenario: Standard Linux trial

- **WHEN** Studio has no existing commitments, CPU permits three standard 4 GiB guests and 15, 10, 5 or less than 4 GiB remains for guest RAM after deductions
- **THEN** the budget permits at most three, two, one and zero guests respectively, subject to verified demand and the configured slot count

#### Scenario: Existing guests are partially resident

- **WHEN** two standard guests use 5 GiB of their 8 GiB commitment and the total safe budget is 10 GiB
- **THEN** the supervisor has 2 GiB left and rejects a third standard guest despite unused resident capacity

#### Scenario: An Apple job competes with Linux

- **WHEN** a single 10 GiB Apple guest with 2 GiB overhead consumes 12 of 15 GiB
- **THEN** the host denies a 4 GiB Linux start and any second Apple start
- **AND** the 8 GiB Apple trial also pays overhead and requires independent simulator and build validation

#### Scenario: A smaller guest cannot serve a general build

- **WHEN** an experimental 2 GiB or 6 GiB profile lacks verified workload matching
- **THEN** it cannot register on the general pool or accept an untrusted sizing request

#### Scenario: Two owners race for the last available capacity

- **WHEN** simultaneous requests would fit separately but exceed the combined budget
- **THEN** the first reservation is charged before the second is evaluated and a restart cannot duplicate either claim

#### Scenario: A render begins

- **WHEN** forecast growth leaves room for two guests but CPU permits only one
- **THEN** the host reduces the target to one even before memory pressure becomes severe

#### Scenario: Linux capacity runs independently of learning

- **WHEN** no learning database is installed and verified fixed-size work queues
- **THEN** bounded Linux admission can start from zero using host evidence alone
- **AND** Apple rollback cannot remove host limits

#### Scenario: An AI launcher requests exclusive access

- **WHEN** an authenticated local launcher requests a drain before measured pressure rises
- **THEN** Studio closes new admissions across Linux and macOS immediately, drains accepted work and acknowledges release only after verified memory return
- **AND** automatic pressure protection still applies when no launcher signals demand

#### Scenario: The independent Apple trial fails

- **WHEN** simulator, isolation or shared capacity checks fail
- **THEN** stop new Apple admissions and safely drain the disposable guest without changing Linux routing or enabling paid fallback

### Requirement: Account for declared background VMs on Studio

With conservative accounting enabled, Studio SHALL verify Immich and Colima independently in their declared Lima homes. For each VM it SHALL verify the name, home, disk device and inode, CPU count, memory size and expected autostart state, with a unique owner process unchanged throughout each measurement. It SHALL reject duplicate names or disks and collisions with CI guests. It SHALL never start, stop, drain or credit background VMs.

#### Scenario: Two background VMs are verified

- **WHEN** Immich has its pinned autostart identifier, Colima has explicitly declared no identifier and every other VM is an identified CI guest
- **THEN** Studio reserves each background VM’s full memory and CPUs plus overhead as local growth and MAY admit work that still fits
- **AND** an omitted autostart expectation cannot authorize an exception

#### Scenario: A machine has one existing declaration

- **WHEN** one valid background VM is declared and no other background VM runs
- **THEN** its existing identity and reservation checks still apply

#### Scenario: The declaration cannot be verified

- **WHEN** any declared VM is missing, stopped or changed, its size is unreadable, its name overlaps a CI guest, another VM is undeclared, its owner process changes during the measurement, a CI autostart competes or evidence is ambiguous
- **THEN** Studio SHALL refuse new starts and preserve accepted jobs

#### Scenario: A declared VM or the agent restarts

- **WHEN** a declared VM has a new process or the agent has restarted
- **THEN** admission needs a fresh complete inventory and the normal healthy window, with no process ID reconciled by hand

#### Scenario: Default accounting

- **WHEN** conservative accounting is not enabled
- **THEN** the declaration SHALL grant no admission or autostart exception

#### Scenario: A CI guest stops beside background VMs

- **WHEN** a CI guest is stopped, its identified owner process is gone, every remaining VM is freshly reconciled and a later sample shows its memory returned
- **THEN** Studio releases that guest's charge and no other

#### Scenario: Only counts match

- **WHEN** VM and instance counts match but any of that proof is absent
- **THEN** Studio SHALL retain the charge

### Requirement: Reclaim guests safely

The agent SHALL close new admissions immediately, let accepted jobs finish and stop only excess CI guests. The existing polling Tart pilot SHALL wait for guest exit and deregistration without removing a registration. The agent SHALL retain resource commitments until shutdown is verified, reconcile runners and guests before admitting work after restart, and restore at most one slot per sustained healthy window.

#### Scenario: All queues empty

- **WHEN** the idle grace period expires without eligible demand
- **THEN** the polling pilot reports a waiting drain while a registered listener may take its one job. After the guest exits and its registration is gone, the host verifies zero remaining guest commitments before reporting release

#### Scenario: Demand falls during a job

- **WHEN** the target drops to zero with one idle guest and one assigned guest
- **THEN** where supported the idle guest is withdrawn immediately. The polling pilot retains an idle registered guest until it exits and deregisters, and the assigned guest stops after completing its one job

#### Scenario: Shutdown fails or assignment races withdrawal

- **WHEN** a stop fails or the agent cannot rule out an assignment
- **THEN** it reports the blocked drain, retains the commitment and never forces shutdown or cancels work

#### Scenario: A host restarts under pressure

- **WHEN** saved state says three slots but current pressure requires zero
- **THEN** no listener starts and the agent drains any surviving guests
- **AND** a brief healthy sample cannot reopen a slot

### Requirement: Verify Studio inventory before pausing CI

The operator SHALL reconcile every virtualization process against the configured homes and open disks before requesting a maintenance pause. The supervisor SHALL repeat the check after legacy CI shutdown and before guest handoff. A pause SHALL require verified free hosted coverage and a timed rollback.

#### Scenario: An unexpected VM runs in a separate home

- **WHEN** the default Lima list looks complete but a process holds an undeclared disk
- **THEN** the preflight refuses the pause and leaves routing, startup services and running jobs unchanged

#### Scenario: The inventory changes during maintenance

- **WHEN** the recheck finds an unverified VM, a competing CI autostart or conflicting disk ownership
- **THEN** no guest receives a registration and the operator restores and verifies the previous listeners, startup settings and routing without stopping background services

### Requirement: Bound Casa concurrency in legacy modes

In legacy modes that include Casa, Casa SHALL share one 5 GiB ceiling across two general runner containers including infrastructure. Host CPU, memory, swap, I/O pressure and service health SHALL reduce admissions down to zero. A third slot SHALL remain disabled unless a separate lightweight benchmark passes within that same ceiling and the operator enables it.

#### Scenario: Storage stalls

- **WHEN** Casa reports severe I/O pressure with one busy slot
- **THEN** the job finishes and no new job starts until sustained recovery

#### Scenario: A third job requests a browser

- **WHEN** two general slots are occupied and the lightweight trial is enabled
- **THEN** only explicitly approved lightweight work may use the third slot and it cannot match general or infrastructure jobs

### Requirement: Limit control to trusted hosts and fresh observations

Only one applied controller per owner SHALL issue expiring host-specific admission limits. Agents SHALL enforce stricter local limits independently, accept only authenticated in-scope requests and deny new work on missing, stale or invalid evidence. CI jobs SHALL have no access to the control channel or host credentials.

#### Scenario: A lease expires or a message is replayed

- **WHEN** telemetry or authority expires, or a stale command arrives after reboot
- **THEN** the agent admits no new jobs without fresh valid authority, drains safely and reports the reason

#### Scenario: A caller requests another guest

- **WHEN** a request names an unmanaged VM, another host or an arbitrary command
- **THEN** the agent rejects it without executing it
