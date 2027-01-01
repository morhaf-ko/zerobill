# Tasks

## Current trial decision

The latest full checks both succeeded. One slot took 119 seconds and two took 84 seconds. The second job started 13 seconds after the first ended. Neither the shorter elapsed time nor the earlier Node results prove overlap. Keep the existing pilot as rollback.

- [x] A. Decide offline whether the native client can recover a job accepted before a restart with no guest started. Replay a partial acquisition and a capacity drop to zero. Check the reconnect evidence against local records. Stop on uncertainty and record no-go before any live trial.

  **Offline decision — no-go for switching.** Keep polling with zero standby. B through D remain blocked. In the [v0.5.0 fixtures](../../../internal/collect/testdata/scaleset), run `go test -race ./...`. TestAcquisition retries a partial grant. TestPartlyAcquiredOfferIsDeleted acknowledges the offer. TestDrop shows an outstanding poll can still use the old limit. These are separate observations.

  A separate offline replay offered requests 9 and 10 twice, granting 9 in one case and 10 in the other. Assume a crash before saving the reply. The local intent is identical. With one assigned job supplied to each fresh listener at zero capacity, both initial callbacks were identical. Counts can size a pool. They cannot identify the grant. The [session contract](../../../docs/native-lifecycle.md#what-the-listener-can-do) gives no proven way to return that work or guarantee it survives a prolonged drain. The replay models reconnect data and does not establish that GitHub lost a job. Reopen A only with evidence of safe recovery, including a count-based approach if it can prove completion once after resume.

  **Earlier warm trial rejected.** Run `go test -race ./internal/registration -run TestSupervisorDrainAcrossAssignmentAndRestart`. A demand-started listener stayed idle after its queue cleared. The loopback service exposed job 8 during SDK removal and returned 204. After the supervisor, Linux host and registrar reopened their records, the guest kept running. The fixture reported completion. The ledger recorded one served attempt. Job 9 queued again without a replacement. The charge stayed while the probe reported 512 MiB. At zero the supervisor acknowledged the drain with no registrations, guests or charges left.

  The fixture supplies the completion and memory samples. It cannot prove exactly-once execution or rule out an assignment hidden until after shutdown. The [SDK removal contract](../../../docs/sdk-withdrawal.md#what-it-rests-on) gives no such guarantee. Keep zero standby and wait for natural exit and deregistration unless the service can prove that removal excludes racing assignments.

- [ ] B. Only after A proves recovery, obtain one bounded approval covering repository, label, sole scheduler, time, job count and rollback. Verify isolation, inventory and free coverage. Measure queue-to-start for one job with positive safe capacity and zero standby guests. Verify one completion and cleanup.
- [ ] C. Run three independent full checks only after B passes. Require the latest start before the earliest finish, three successes exactly once and at most three guests. Record timings and resource use.
- [ ] D. Verify at most one safe guest during light AI work and no new starts during heavy work. Preserve accepted jobs, verify completion after resume and confirm memory return before each drain receipt. Verify zero guests, registrations, charges and paid minutes, unchanged routes and the sole polling scheduler after rollback. Record go or no-go.

Stop at the first safety failure or trial limit. Defer hosted overflow, five runners, SQLite and Apple expansion. The milestones below retain historical evidence and later rollout gates. Fixture results alone do not qualify live use.

## 1. Native feasibility

- [x] 1.1 Inventory each owner's private workflows, reusable inputs, fixed labels, trust, platform requirements, provider eligibility and billing boundaries. Document enrollment and test unchanged legacy defaults, transfers, visibility changes, collisions and incompatible routes.
- [x] 1.2 Isolate owner credentials, API budgets, state, journals and notifications. Prove a failed owner cannot change another owner's routes. Reject multiple writers and duplicate allowance claims.
- [x] 1.3 Record bounded host snapshots with timestamps and units. Replay pressure, swap growth, CPU, guest attribution, projected demand, stale data and service latency. Measure idle and loaded baselines.
- [x] 1.4 Implement pure policy and isolated shadow output. Verify zero mutations, notifications or guest actions. Document thresholds, override precedence and failure reasons.
- [x] 1.5 Run strict OpenSpec validation, Go vet and race tests. Document the paired benchmark, telemetry, operator checkpoints and rollback procedure. Rehearse with fixtures.
- [x] 1.6 For the polling fallback, discover queued attempts with zero registrations and unchanged parent lists. Bound polling costs. Test lost, repeated, stale and cancelled events. Add authenticated hints only if polling misses the trial target.
- [x] 1.7 Reconcile demand, starts and actual assignments. Test owner rotation, blocked profiles, infrastructure priority and one global claim per polled attempt and no duplicate scale-set capacity across hosts.
- [x] 1.8 Compare native aggregate demand with polling for each scope. Test cold starts, zero advertised capacity, live capacity reduction, pending assignments, reconnects and outages. Record p95 starts, API traffic and idle cost.
- [x] 1.9 Prove one scheduler per pool through drain, cutover and rollback. Preserve spending blocks from the first trial. Keep existing deployment if neither path qualifies.

## 2. Dynamic capacity

For the polling path, run the single-guest pilot before concurrency or later milestones. With existing protections enabled and operator approval, observe a private job wake a guest from zero and finish once. During a separate active job, queue a second job and request an AI drain. Verify the active job finishes, the queued job waits, the guest and registration disappear, and measured memory returns before the drain receipt. Clear the drain and verify the same queued job runs once. Exercise withdrawal uncertainty and restart offline first. Production activation requires a verified completion-only driver path, measured local impact, and verified rollback. Prove an idle registered runner stays charged with no removal request. Keep the existing concurrency and performance gates for expansion.

- [x] 2.1 Implement authenticated leases and host-local atomic accounting. Replay cross-owner and cross-OS races, missing calibration, stale boots, watchdog loss, duplicate starts, partial residency and pressure hysteresis.
- [ ] 2.2 Supervise one-job registrations with verified scope and isolated caches. Test credential and network isolation, denied host access, racing withdrawals, job completion and quarantine on ambiguous shutdown.
- [x] 2.3 Test startup, sleep, idle expiry, AI demand, memory return and rollback with a fake supervisor. For the polling pilot require zero warm floor and no competing autostart before activation.
- [ ] 2.4 Compare 4 GiB Studio Linux guests to the current 5 GiB baseline. Reject routes whose minimum any matching slot cannot guarantee at full concurrency. Test Studio's disabled-by-default conservative option with one, two and three guests, simultaneous requests, an unrelated VM, missing or stale evidence, pressure, AI drains and memory return after shutdown. Verify Immich and Colima independently in separate Lima homes, including explicit absence of Colima autostart. Preserve the existing single-VM case. Test a missing VM, a changed disk device or inode, size or autostart identifier, a process changing during a measurement, a restart, name overlap, a competing CI autostart, growth reservation, and release that matching counts alone cannot grant. Keep the 5% limits in 2.6.
- [ ] 2.5 Canary fixed Linux slots without SQLite or hosted routing changes after approval. Before pausing CI, reconcile all VM processes and disks, validate free hosted routing and prepare timed rollback. Verify an unknown VM prevents the pause. Recheck after legacy shutdown and before handoff. Verify explicit local AI drain requests and unannounced pressure. Verify restored listeners, startup files, DHCP, privileges and repository routes.
The earlier sequential sleep jobs and the cancelled Node pair do not qualify concurrency. Run the following in order before the larger batches.

- [x] 2.5a Measure two identical Node jobs on one idle 2-vCPU, 4 GiB slot. Record revision, cache state, job IDs, queue and execution times, total elapsed time and verified rollback.
  One idle slot completed both jobs once in 140 seconds. They queued for 43 and 122 seconds and ran for 17 seconds each with package caching disabled. The operator recorded the revision and job IDs privately. Both registrations and guests cleared, the AI hold returned and the original route passed its next check.
- [ ] 2.5b Repeat on two idle 1-vCPU, 4 GiB slots. Verify positive overlap, faster pair completion, one success per job and zero remaining guests and registrations. Reject interrupted comparisons.
  Two slots completed the same pair in 105 seconds. Both jobs passed once, but the second started 20 seconds after the first finished. GitHub API timeouts delayed cleanup. Both guests and registrations cleared. Keep one slot until real jobs overlap and cleanup passes.
- [ ] 2.5c Test local demand separately. Verify AI priority, accepted job completion and memory return before the drain receipt. Retain the paired performance checks in 2.6.

- [ ] 2.6 Record five paired five-job bursts with hosted allowances exhausted. Verify three concurrent Studio jobs when healthy and two waiting, all five finishing once. Record cold and warm timings, successful throughput, p95 queue time, idle VM time and paid minutes. Run 20 paired AI and render trials per workload. Enforce the design’s 5% limits for local work, Immich, Colima and hosted infrastructure queues and its stop conditions.
- [x] 2.7 Add an opt-in Casa-only controller for one repository on a dedicated label. Prove one job offline from queue to empty slot. Reject missing pins, wider scope and state from the other setting.
- [x] 2.8 Add explicit Studio-only control. Verify the Studio pin, fresh guarantee after restart and reboot, profile minimum without the Casa ceiling, isolated state, owner fairness and no Casa traffic or infrastructure reservation. Reject missing or extra pins and conflicting modes. Regression-test the two-host default and dedicated Casa-only trial.

## 3. Separate hosted-first evaluation

- [x] 3.1 Reuse hosted-first ordering for enrolled Linux routes. Test pauses, holds, stale reads, pending claims, month boundaries, rejected jobs, hard limits, zero reserve and shared billing.
- [x] 3.2 Verify route writes and recovery across controller restarts. Cover Studio-only, hosted-only infrastructure, public exclusion, fixed Apple labels, hosted incidents and overflow with no safe slot. Verify jobs wait without paid fallback. Prove pressure cannot trigger cancellation.
- [ ] 3.3 With operator approval, run shadow then a private hosted-first canary, one owner and one profile first. Verify hosted billing protection and local fallback before expanding to both owners.
- [ ] 3.4 Restore and verify previous variables, reconcile outstanding labels and verify one writer per scope. Keep local admission safeguards and spending blocks active.

- [ ] 3.5 Check recent workload volume and every consumer of the variable before expanding one repository at a time. Verify the intended runner on real work, preserve unsupported routes and confirm rollback.

Milestones 4 and 5 are independent follow-ups after the fixed Linux rollout. Keep their checks open until separately verified.

## 4. Resource optimization

- [ ] 4.1 Collect bounded whole-attempt peaks and outcomes. Test service overlap, partial reads, duplicate attempts, workflow and matrix changes, owner isolation, stale evidence and untrusted inputs.
- [ ] 4.2 Replay 20-attempt windows with the 25% trial margin. Test rounding, outliers, CPU constraints, mixed labels, pressure, persistent exhaustion floors, withdrawal racing assignment after exhaustion, shadow isolation, incompatible baselines and no automatic retries.
- [ ] 4.3 Test first runs, 19 versus 20 successes, hosted attempts without telemetry, stale or changed inputs, hardware replacement and no safe baseline.
- [ ] 4.4 Compare SQLite and atomic files at both owner limits before adopting a driver. Measure disk peaks, memory, latency and binary size. Verify CGO_ENABLED=0 release archives on all four targets and the nonroot static container.
- [ ] 4.5 Test transactional deduplication, delayed events, 90-day expiry, daily cleanup, least-recent eviction, verified deletion and transfer, bounded reads, auxiliary quotas and two-owner isolation.
- [ ] 4.6 Rehearse interrupted writes, full disks, missing or saturated safety records, stale restores, schema upgrades and rollback. Combine a full learning database with workload memory exhaustion and verify independent exclusion writes or blocked starts on failure. Verify restart cannot bypass exclusions, shadow mode stays isolated and accepted jobs finish.
- [ ] 4.7 Gate 2 and 6 GiB Linux profiles on trustworthy job matching and measured benefit. Record pass or rollback for each optional Studio Linux profile.
- [ ] 4.8 Compare advisory recommendations against later observations and paired fixed-size runs. Record throughput, committed GiB-minutes per success, failures and p95 queue and completion times. Require all safety gates and approval before activation. Rehearse rollback without clearing exclusions.

## 5. Apple workloads

- [ ] 5.1 Coordinate the disabled Apple profile with host IaC. Test a single 10 GiB then 8 GiB guest plus overhead, trusted images, unsigned builds, simulator runtimes, clone cleanup and safe denial without admission. Retain the 12 GiB baseline for comparison.
- [ ] 5.2 Verify shared Linux and Apple commitments, denied host access and clean second clones. Require separate approval for activation. Rehearse draining and disabling Apple alone.
