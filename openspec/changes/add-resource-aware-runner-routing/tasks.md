# Tasks

Remaining tests come first, in order. Completed evidence follows. Backlog items are in [proposal.md](proposal.md#backlog) and are not tasks.

Every step records queue time, guest startup, job start, finish, actual runner and cleanup. Change one measured bottleneck at a time. Stop on the first safety failure or after three unsuccessful iterations. A failed comparison restores the last proven capacity, records the blocker and stays unchecked.

## Remaining pilot

The [live approval for R1 to R3](design.md#closed-live-approval) is closed. It allowed no new credentials, paid jobs or route changes, and required a stop on pressure or uncertain cleanup. Every live step, including an R1 retry and R2, needs a new approval.

- [x] R1. Drain Studio, update its host and controller to the build from #89, then run the one-slot baseline in one idle 15-minute window with two read-only full checks on a temporary branch.
  - Pass: both checks succeed once on the pilot runner, times are recorded, and guests and registrations reach zero.
  - Stop: pressure, uncertain drain or cleanup, a failed or repeated check, or the window ends.
  - Rollback: restore the previous build, one slot and the AI hold. Leave queued jobs in place.

  **2027-01-02: #89 baseline interrupted.** Two earlier service start attempts rolled back because of a duplicated executable argument. The corrected step checks that only `argv[0]` differs. Both services then ran `df95214` with a verified drain. One job queued for 37 seconds, then ran for 18 seconds and succeeded. Its guest was first seen starting 21 seconds after the job queued and was configured 12 seconds later. The combined local safety monitor stopped the run without reporting which condition fired, so no pressure cause is proven. The second job was still unassigned at cleanup and was not cancelled.

  Rollback verified, which does not pass the comparison: prior binaries, one slot and the AI hold restored, zero guests and registrations, temporary branch removed and hosted route unchanged.

  **Manual cleanup after the rollback.** The operator separately approved cancelling the stranded trial run, and only that run. Before cancelling, the parent thread that coordinates this pilot rechecked that it held one unfinished job with no assignment. Afterwards it verified that the first job was still successful, the other was cancelled without ever being assigned, no runners remained and no workflow was queued, pending, requested, waiting or running. This is recorded from that report. It was a manual step: ZeroBill cancelled nothing, it grants no further cancellation authority and it does not make R1 pass.

  **Restoration confirmed.** The parent thread also confirmed that the controller and host launch plists and configs were restored byte for byte, with both services running. It found one configured slot, no slot records or guests, the original base disk identity and no clones, the AI hold in place, the hosted route unchanged, no registrations and no unfinished runs. This closes out the interrupted attempt. It is no R1 or R2 pass and does not complete R3, which follows the windows.

  R1 and R2 stayed unchecked, and no two-slot run took place. No live approval carries over to a retry. In the next test, every stop must name the condition that triggered it.

  **Stop record for a retry.** The interruption came from the temporary external loop, so the fix stays in that loop and the approved #89 build is unchanged. The [pilot stop record](../../../docs/testing.md#pilot-stop-record) keeps the same four conditions and prints a fixed code, UTC time, threshold and readings for each. Offline samples exercised every condition, unavailable inputs and the preflight hold. Nothing had run on Studio when this was recorded, and the cause of the 2027-01-02 interruption remains unattributed.

  **2027-01-02: #89 one-slot baseline passed.** The run used `df95214` with one slot. Both checks queued at 06:02:16 UTC, and both succeeded once. The pair took 125 seconds from queue to the last finish. Times are UTC.

  | Check | Guest starting | Configured observed | Job ran |
  | --- | --- | --- | --- |
  | First | 06:02:48 | 06:03:01 | 06:03:04 to 06:03:23 |
  | Second | 06:03:47 | 06:03:59 | 06:04:03 to 06:04:21 |

  Cleanup was verified with the checks listed under R2.
- [ ] R2. Only after R1 passes, run the matching two-slot comparison in one 15-minute window with two read-only full checks.
  - Pass: both succeed once, their intervals overlap, the pair beats the R1 time and cleanup is verified.
  - Stop: pressure, uncertain cleanup, a failed or repeated check, or the window ends.
  - Rollback: restore one slot and record the blocker.

  **2027-01-02: stopped before dispatch.** An AI process was detected at 06:06:13 UTC, during the two-slot warmup. The AI hold was retained, and R2 had no jobs or registrations. No two-slot comparison ran, so R2 stays unchecked and the pilot comparison is incomplete.

  Cleanup was verified after both R1 and this attempt: no guests, slot records, registrations, pending runs or temporary branch, and the temporary copy was deleted. The original one slot, launch plists, configs, AI hold and drain receipt were verified. The hosted route stayed `ubuntu-latest`.

  **2027-01-02: two-slot attempt without concurrency.** The run used `df95214` with two slots of 1 CPU and 4 GiB each and two identical checks. Both queued at 06:26:42 UTC and succeeded once. Times are UTC.

  | Check | Guest starting | Configured observed | Job ran |
  | --- | --- | --- | --- |
  | First | 06:26:55 | 06:27:06 | 06:27:10 to 06:27:27 |
  | Second | 06:27:47 | 06:27:58 | 06:28:02 to 06:28:20 |

  The pair took 98 seconds, against 125 in R1. The jobs did not overlap: 35 seconds separate the first finish from the second start. This shows no concurrency and supports no speed claim, so R2 stays unchecked. While one was held, the host reported memory and attribution. The evidence does not show the exact limiting quantity.

  **Offline review of that hold: no fault proven, no code change.** This reads the code at the #93 revision and replays it on the synthetic Mac. Nothing ran on Studio.

  - **Demand was real.** `memory` is reported only for a queued job that no guest has claimed. Both jobs queued at once, and the second guest started 20 seconds after the first job finished.
  - **`attribution` is expected at guest transitions.** Conservative accounting allows another start beside a running guest only once its runner is online and until its job ends. While the guest boots or exits, further starts wait. This is a deliberate gate, not a defect.
  - **`memory` follows the [conservative budget](../../../docs/studio-attribution.md#capacity-cost).** A second start needs idle available memory of at least `M + B + 2c + r + max(D, k·r)`: OS margin `M`, background VM reservations `B`, full charge `c` per guest including overhead, the first guest's resident memory `r`, declared growth `D`, and `k = max(1, horizon / history span)`. This assumes no other local rise. The guest's `r` counts in available memory and again as measured growth, on top of its full charge. With history shorter than the horizon, the rise is scaled up further. A temporary replay with one guest holding 4 GiB, no background VM and `k` of about 3 refused the second start with `memory`. With `k` of 1 the same host started it.
  - **Not known.** The run recorded no available memory, growth, history span or `r`, so it cannot show whether the second slot lacked room or only appeared to. Removing any term without a proven `r` could admit into memory that does not exist, so the gates stay.

  **Read-only follow-up on the idle host.** Reported by the thread that coordinates this pilot. The preflight was clear with zero guests. Available memory was between `M + B + 2c + D` and `M + B + 3c + max(D, c)`, so the result is inconclusive about the held tick. The retained event order showed `attribution` both before and after the `memory` refusal.

  **2027-01-02: diagnostic window stopped by an AI process.** One window ran with the host at `235c2fd` (#95), the #89 baseline controller and two slots of 1 CPU and 4 GiB each. Both checks queued at 07:46:12 UTC. The first guest was starting at 07:46:28 and observed configured at 07:46:39, and its job ran from 07:46:44 to 07:47:06 and succeeded. An AI process at 07:47:43 stopped the test before a second guest started.

  - **With the first charge held,** the `memory` refusal would still have been 7275 MiB short with no forecast growth above the fixed reservations. Forecast growth alone therefore cannot explain it.
  - **After the first charge was released,** a refusal with zero guests was 1245 MiB short. That decision would have fit without projected growth.
  - **Not known.** These figures do not show physical memory exhaustion or a defect.

  Cleanup was verified: no guests, registrations, charges or pending jobs, and the temporary branch and copy were removed. Only the unassigned job was cancelled. The original builds and configs, the AI drain receipt, one configured slot, the unchanged hosted route and zero paid usage were verified. Only one job ran, so this supports no speed claim and R2 stays unchecked. No further unchanged retry.
- [x] R3. Clean up after the windows and restore one slot and the AI hold.
  - Pass: the temporary branch is gone, guests, registrations and charges are zero, one slot and the AI hold are verified, and routes are unchanged.
  - Stop: any guest, registration or charge cannot be accounted for.
  - Rollback: keep the AI hold closed, retain the charges and report the blocker. Never force a guest down.

  **2027-01-02: cleanup passed.** The timed rollback was disarmed after the restore. Verification found zero guests, slot records, registrations and pending jobs, with the temporary branch and base copy gone. The original configs, launch plists and one slot, the AI hold and a fresh drain receipt were verified. The hosted route was unchanged and paid usage was zero.
- [ ] R4. Finish the offline safety checks. Supervise one-job registrations with verified scope and isolated caches. Test credential and network isolation, denied host access, racing withdrawals, job completion and quarantine on ambiguous shutdown. Compare 4 GiB Studio guests with the 5 GiB baseline and reject routes whose minimum a matching slot cannot guarantee at full concurrency. Test disabled-by-default conservative accounting with one, two and three guests, simultaneous requests, an unrelated VM, missing or stale evidence, pressure, AI drains and memory return. Verify Immich and Colima in separate Lima homes, including no Colima autostart, the single-VM case, and that a missing VM, changed disk device or inode, size or autostart identifier, changed process, restart, name overlap or competing CI autostart blocks admission. Test growth reservation and that matching counts alone release nothing.
  - Pass: `go vet ./...` and `go test -race ./...` cover each case.
  - Stop: any case admits unsafe work or releases an unproven charge.
  - Rollback: keep one slot and conservative accounting disabled where it is not yet proven.

  **Offline evidence by clause.** No case admitted unsafe work or released an unproven charge. Tests are named without their `Test` prefix. Packages are under `internal/`.

  | Clause | Tests |
  | --- | --- |
  | One-job registrations with verified scope | `registration`: `OneJobAcrossRestart`, `OpenRejectsSharedOrBroadScopes`, `RegisterRefusals`. `supervisor`: `ScopeIsRecheckedBeforeAndAfterRegistration`. `linuxhost`: `TartOneJob` |
  | Isolated caches | `linuxhost`: `TartOneJob` (own clone, deleted after verified exit, unowned clone refused), `LimaBaseAndCloneMustBeIsolated`. `supervisor`: `UnknownGuestsAreNeverTouched` |
  | Credential and network isolation, denied host access | `linuxhost`: `TartGuestIsIsolated` (exact Softnet flags, no shared directory). `supervisor`: `GuestCarriesNoCredential`. `hostagent`: `ColdHost` (no secret in output) |
  | Racing withdrawals | `supervisor`: `AssignmentRacingWithdrawalIsKept`. `registration`: `JobRacingRemoval`, `GuestAssignedBeforeStartIsKept`, `JobShownAfterRemovalKeepsTheGuest`, `SupervisorDrainAcrossAssignmentAndRestart`. `linuxhost`: `StudioDrainWaitsForRegisteredListener`, `StudioDrainDuringRegistration` |
  | Job completion | `supervisor`: `CompletedGuestIsDiscardedAndItsJobNotServedTwice`. `registration`: `OneJobThroughTheLinuxHost`. `hostmeter`: `QueuedJobStartsAndItsMemoryIsReleased` |
  | Quarantine on ambiguous shutdown | `supervisor`: `AmbiguousShutdownQuarantines`. `linuxhost`: `ShutdownIsRetainedUntilProven`, `UnknownOutcomeKeepsTheListenerExcluded` |
  | Reject unguaranteed minimums | `dispatch`: `StudioOnlyRequiresFreshProofAndSharesThreeSlots` (Studio-only case), `AHostThatCannotGuaranteeTheProfileBlocksTheSharedLabel`, `EveryProfileOnTheLabelMustFitTheLargestJob`. `supervisor`: `AGuaranteeIsRecheckedBeforeStartingOrKeeping` |
  | Conservative accounting off by default; one, two and three guests; simultaneous requests | `supervisor`: `ByDefaultAnUnreadableGuestHoldsFurtherStarts`, `ConservativeAccountingFillsSlotsOnlyWithTheWholeHeadroom`, `SimultaneousRequestsForTheLastHeadroomStartOneGuest`. `hostagent`: `ConservativeAccountingIsOptIn` |
  | Unrelated VM, missing or stale evidence, pressure, AI drains, memory return | `supervisor`: `ConservativeAccountingStillHolds`, `ConservativeAccountingReleasesNothingWhileAVMIsUnaccounted`, `ConservativeAccountingWaitsForAGenuineRelease`. `hostmeter`: `StudioStartsThreeGuestsOneAtATimeAndReleasesNoneEarly` |
  | Immich and Colima in separate Lima homes, no Colima autostart, each change that blocks admission | `hostmeter`: `TartReservesBothLimaHomes` (second home at admission: home, size, autostart, missing VM, disk device and inode; process restart; duplicate name and disk) |
  | Single-VM case and a competing CI autostart | `hostmeter`: `BackgroundVMVouchesOnlyWhenVerified`, `BackgroundVMChangeWarmsUpAgain`, `BackgroundVMDeclarationIsRefused` |
  | Two Tart slots, one exiting while the other runs | `hostmeter`: `TartReleasesOnlyTheExitedCloneOfTwo`. `supervisor`: `ConservativeAccountingWaitsForAGenuineRelease` |
  | Growth reservation; matching counts release nothing | `hostmeter`: `TartReservesBothLimaHomes`, `StudioLendsBesideADeclaredBackgroundVM`, `DarwinConservativeAccountingReleasesByNoCount`, `DarwinVouchesForNoRunningVMByCounts`, `TartChargeUntilExit` |

  **Why R4 stays unchecked.**
  - "Compare 4 GiB Studio guests with the 5 GiB baseline": no recorded comparison exists. The fixtures fix guest sizes and cannot measure one against the other. It needs a measured run, or an operator decision to change the clause.
  - Isolation on a real guest: the tests pin flags and wiring only. The [assignment trial](../../../docs/testing.md#studio-linux-assignment-trial) required host, LAN and IPv6 denial from inside its one passing job. No record covers denied host files, credentials or management sockets, or caches across two real jobs. This is outside the `go test` pass condition and remains a live gate.
- [ ] R5. Verify the fixed-slot canary on Studio. Before pausing CI, reconcile all VM processes and disks, validate free hosted routing and prepare a timed rollback. Verify an unknown VM prevents the pause. Recheck after legacy shutdown and before handoff.
  - Pass: listeners, startup files, DHCP, privileges and repository routes are verified after the canary and after a rehearsed restore.
  - Stop: an unverified VM, a competing autostart or conflicting disk ownership.
  - Rollback: restore the previous listeners, startup settings and routing without stopping background services.
- [ ] R6. Test local priority. During an active job queue a second job and request an AI drain, then clear it. Verify at most one safe guest during light AI work. Include unannounced pressure. Run 20 paired AI and render trials per workload.
  - Pass: accepted work finishes, the queued job waits and later runs once, memory returns before the drain receipt, and the design's 5% limits hold for local work, Immich, Colima and hosted infrastructure queues.
  - Stop: an interrupted job, OOM, persistent swap growth, paid minutes or a limit exceeded.
  - Rollback: close admission, let accepted jobs finish and restore the AI hold.

  **Partial evidence, reused.** The [isolated driver retest on 1 January 2027](../../../docs/testing.md#studio-linux-assignment-trial) drained during an active job on one real slot, kept a second job queued until resume, and saw the first registration and clone removed before the receipt. That covers only the active-job drain and resume sequence. Light-AI admission, unannounced pressure, memory return under AI load, the 5% limits and the 20 paired trials are all unproven.
- [ ] R7. Only after R2, R4, R5 and R6 pass, test three slots with five paired five-job bursts and hosted allowances exhausted.
  - Pass: three jobs overlap, two wait, all five finish once, throughput improves, p95 queue time is no worse and no paid minutes are used.
  - Stop: any safety failure or three unsuccessful iterations.
  - Rollback: restore two slots and record the blocker.
- [ ] R8. Record the pilot's go or no-go with timings, the proven capacity and open blockers. Run `openspec validate --all --strict`.
  - Pass: the record matches the evidence above and routes, the sole polling scheduler and zero paid minutes are verified.
  - Stop: evidence for a claimed result is missing.
  - Rollback: keep the last proven capacity and record no-go.

## Completed evidence

Fixture results alone do not qualify live use.

### Native client: no-go

- [x] A. Decide offline whether the native client can recover a job accepted before a restart with no guest started. Replay a partial acquisition and a capacity drop to zero. Check the reconnect evidence against local records. Stop on uncertainty and record no-go before any live trial.

  **Offline decision — no-go for switching.** Keep polling with zero standby. The live native steps (former tasks B to D) were blocked by this and are now backlog. In the [v0.5.0 fixtures](../../../internal/collect/testdata/scaleset), run `go test -race ./...`. TestAcquisition retries a partial grant. TestPartlyAcquiredOfferIsDeleted acknowledges the offer. TestDrop shows an outstanding poll can still use the old limit. These are separate observations.

  A separate offline replay offered requests 9 and 10 twice, granting 9 in one case and 10 in the other. Assume a crash before saving the reply. The local intent is identical. With one assigned job supplied to each fresh listener at zero capacity, both initial callbacks were identical. Counts can size a pool. They cannot identify the grant. The [session contract](../../../docs/native-lifecycle.md#what-the-listener-can-do) gives no proven way to return that work or guarantee it survives a prolonged drain. The replay models reconnect data and does not establish that GitHub lost a job. Reopen A only with evidence of safe recovery, including a count-based approach if it can prove completion once after resume.

  **Earlier warm trial rejected.** Run `go test -race ./internal/registration -run TestSupervisorDrainAcrossAssignmentAndRestart`. A demand-started listener stayed idle after its queue cleared. The loopback service exposed job 8 during SDK removal and returned 204. After the supervisor, Linux host and registrar reopened their records, the guest kept running. The fixture reported completion. The ledger recorded one served attempt. Job 9 queued again without a replacement. The charge stayed while the probe reported 512 MiB. At zero the supervisor acknowledged the drain with no registrations, guests or charges left.

  The fixture supplies the completion and memory samples. It cannot prove exactly-once execution or rule out an assignment hidden until after shutdown. The [SDK removal contract](../../../docs/sdk-withdrawal.md#what-it-rests-on) gives no such guarantee. Keep zero standby and wait for natural exit and deregistration unless the service can prove that removal excludes racing assignments.

### Idle comparisons so far

None of these qualifies concurrency.

- The earlier sequential sleep jobs did not overlap, and the cancelled Node pair never started.
- One idle slot (task 2.5a below) completed two Node jobs in 140 seconds.
- Two slots completed the same pair in 105 seconds. Both jobs passed once, but the second started 20 seconds after the first finished. GitHub API timeouts delayed cleanup. Both guests and registrations cleared.
- The latest full checks both succeeded. One slot took 119 seconds and two took 84 seconds. The second job started 13 seconds after the first ended, so the shorter time does not prove overlap. One slot stays as rollback.

### Implementation and offline checks

- [x] 1.1 Inventory each owner's private workflows, reusable inputs, fixed labels, trust, platform requirements, provider eligibility and billing boundaries. Document enrollment and test unchanged legacy defaults, transfers, visibility changes, collisions and incompatible routes.
- [x] 1.2 Isolate owner credentials, API budgets, state, journals and notifications. Prove a failed owner cannot change another owner's routes. Reject multiple writers and duplicate allowance claims.
- [x] 1.3 Record bounded host snapshots with timestamps and units. Replay pressure, swap growth, CPU, guest attribution, projected demand, stale data and service latency. Measure idle and loaded baselines.
- [x] 1.4 Implement pure policy and isolated shadow output. Verify zero mutations, notifications or guest actions. Document thresholds, override precedence and failure reasons.
- [x] 1.5 Run strict OpenSpec validation, Go vet and race tests. Document the paired benchmark, telemetry, operator checkpoints and rollback procedure. Rehearse with fixtures.
- [x] 1.6 For the polling fallback, discover queued attempts with zero registrations and unchanged parent lists. Bound polling costs. Test lost, repeated, stale and cancelled events. Add authenticated hints only if polling misses the trial target.
- [x] 1.7 Reconcile demand, starts and actual assignments. Test owner rotation, blocked profiles, infrastructure priority and one global claim per polled attempt and no duplicate scale-set capacity across hosts.
- [x] 1.8 Compare native aggregate demand with polling for each scope. Test cold starts, zero advertised capacity, live capacity reduction, pending assignments, reconnects and outages. Record p95 starts, API traffic and idle cost.
- [x] 1.9 Prove one scheduler per pool through drain, cutover and rollback. Preserve spending blocks from the first trial. Keep existing deployment if neither path qualifies.
- [x] 2.1 Implement authenticated leases and host-local atomic accounting. Replay cross-owner and cross-OS races, missing calibration, stale boots, watchdog loss, duplicate starts, partial residency and pressure hysteresis.
- [x] 2.3 Test startup, sleep, idle expiry, AI demand, memory return and rollback with a fake supervisor. For the polling pilot require zero warm floor and no competing autostart before activation.
- [x] 2.7 Add an opt-in Casa-only controller for one repository on a dedicated label. Prove one job offline from queue to empty slot. Reject missing pins, wider scope and state from the other setting.
- [x] 2.8 Add explicit Studio-only control. Verify the Studio pin, fresh guarantee after restart and reboot, profile minimum without the Casa ceiling, isolated state, owner fairness and no Casa traffic or infrastructure reservation. Reject missing or extra pins and conflicting modes. Regression-test the two-host default and dedicated Casa-only trial.
- [x] 3.1 Reuse hosted-first ordering for enrolled Linux routes. Test pauses, holds, stale reads, pending claims, month boundaries, rejected jobs, hard limits, zero reserve and shared billing.
- [x] 3.2 Verify route writes and recovery across controller restarts. Cover Studio-only, hosted-only infrastructure, public exclusion, fixed Apple labels, hosted incidents and overflow with no safe slot. Verify jobs wait without paid fallback. Prove pressure cannot trigger cancellation.
- [x] 2.5a Measure two identical Node jobs on one idle 2-vCPU, 4 GiB slot. Record revision, cache state, job IDs, queue and execution times, total elapsed time and verified rollback.
  One idle slot completed both jobs once in 140 seconds. They queued for 43 and 122 seconds and ran for 17 seconds each with package caching disabled. The operator recorded the revision and job IDs privately. Both registrations and guests cleared, the AI hold returned and the original route passed its next check.
