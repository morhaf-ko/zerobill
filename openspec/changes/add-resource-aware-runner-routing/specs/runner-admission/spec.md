## Purpose

Let hosts lend idle resources to CI and reclaim them without interrupting jobs.

## ADDED Requirements

### Requirement: Bound the warm Linux trial

Studio SHALL charge 4 GiB and two CPUs plus measured overhead per disposable guest. The isolated trial SHALL count its one warm listener within three total guests. All pressure, inventory, lease and release checks SHALL apply to standby capacity.

#### Scenario: Three jobs finish under healthy conditions

- **WHEN** verified demand grows from one to three simultaneous jobs and then clears
- **THEN** each guest serves at most one job and Studio returns to one fresh standby only if safe

#### Scenario: Light AI work becomes heavy

- **WHEN** light AI work allows at most one guest within measured limits and heavy AI work begins
- **THEN** close admission and replenishment immediately, finish accepted jobs and verify zero CI guests, registrations and commitments plus memory return before acknowledging release

#### Scenario: Idle withdrawal races assignment or restart

- **WHEN** the scheduler cannot prove safe withdrawal and release of an idle listener
- **THEN** reject warm mode, quarantine uncertain capacity and preserve accepted work until reconciliation

### Requirement: Qualify idle concurrency separately from local pressure

The rollout SHALL compare two identical successful jobs on one idle 2-vCPU slot and two idle 1-vCPU slots at the same revision, memory per guest and cache state. Advancement requires both jobs to finish once, positive overlap on two slots, shorter total elapsed time and verified cleanup. The separate AI and render trials SHALL retain the 5% limits and the larger concurrency checks.

#### Scenario: Capacity disappears during the idle test

- **WHEN** local work interrupts the trial or a job is cancelled
- **THEN** record an inconclusive comparison, preserve accepted work, restore the previous settings and do not promote the configuration

### Requirement: Give local work priority on Studio

Studio SHALL reserve zero fixed capacity. The host SHALL atomically account for all owners and guest types under one physical CPU and memory limit. Deduct OS margin, local demand and forecast growth. Charge each guest and its measured overhead once, from reservation through verified release. Require fresh evidence for every start and queued demand except for the isolated trial standby. Severe pressure or exclusive AI or 3D demand SHALL close admission immediately.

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
- **THEN** the total permitted Linux counts are three, two, one and zero respectively, subject to verified demand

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
- **THEN** bounded Linux admission can start from zero using host evidence and safety records alone
- **AND** learning or Apple rollback cannot remove host limits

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

### Requirement: Learn safe Studio Linux profiles

The supervisor SHALL use trusted whole-attempt measurements including services, check observed peaks and CPU needs, and account separately for VM overhead. Learned choices SHALL respect host pressure, approved profile limits and persistent exclusions. Apple workloads SHALL remain outside Linux sizing.

#### Scenario: A trial crosses a profile boundary

- **WHEN** 20 complete comparable successful attempts have a p95 of 1.7 GiB and no peak above 4 GiB
- **THEN** the 25% trial margin rules out 2 GiB and recommends 4 GiB if CPU and matching requirements permit

#### Scenario: A single peak exceeds the prediction

- **WHEN** 19 eligible attempts peak at 1.5 GiB and the twentieth peaks at 3 GiB
- **THEN** the supervisor refuses a reduction to 2 GiB despite the lower p95 estimate

#### Scenario: A workload exhausts memory

- **WHEN** a workload exhausts memory at 4 GiB in applied mode while another matching 4 GiB listener is idle or registering
- **THEN** the supervisor blocks 4 GiB and smaller profiles immediately for future matching jobs even after restart
- **AND** it immediately closes admission for affected work, withdraws idle listeners where supported, reconciles racing assignments and lets accepted jobs finish
- **AND** it never retries the failed job and withholds admission with an alert if no safe profile fits

### Requirement: Preserve safety independently of learning history

The controller SHALL keep durable per-owner exclusions outside disposable history, with at most 2,000 bounded workload records and reserved capacity to block the owner. Cleanup, a new profile version or a restart SHALL NOT clear exclusions.

#### Scenario: A restored safety record cannot be verified

- **WHEN** safety state is missing after initialization, stale, corrupt, full or cannot persist a new exclusion
- **THEN** block new affected local starts, including after restart, and alert until verified reconciliation
- **AND** block the whole owner's local starts when scope is uncertain, preserve accepted jobs and keep eligible hosted routes available

#### Scenario: Learning history is discarded

- **WHEN** a profile with a confirmed memory failure expires or is evicted
- **THEN** its excluded sizes remain unavailable until reviewed requalification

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
