# Tasks

This change qualifies one disposable Studio Linux runner: it starts on verified demand, keeps zero standby VMs and returns to zero for AI work. The [usage check](#usage-check-before-more-runner-work) found a shortfall and the slot [qualified](#r8-one-slot-go-or-no-go) on 2027-01-02. Completed evidence follows. Backlog items are in [proposal.md](proposal.md#backlog) and are not tasks.

Two and three slots are not tasks here. R2, R7 and their records moved unchanged in substance to [qualify-studio-runner-concurrency](../2027-01-02-qualify-studio-runner-concurrency/tasks.md), which starts only after [R8](#r8-one-slot-go-or-no-go) records go. IDs are not renumbered.

Every step records queue time, guest startup, job start, finish, actual runner and cleanup. Change one measured bottleneck at a time. Stop on the first safety failure or after three unsuccessful iterations. A failed comparison restores the last proven capacity, records the blocker and stays unchecked.

## Usage check before more runner work

- [x] R9. For each owner, compare private CI demand in the three most recent complete billing months with the free hosted allowance verified for that month. This is read-only and the operator runs it separately.
  - Count the included hosted minutes used, jobs that were blocked, waited or were cancelled because the allowance ran out, and eligible jobs that ran on Studio or other self-hosted runners. Hosted usage alone can hide a shortfall that local runners absorbed. Label converted local minutes as estimates.
  - Verify the plan, the billing account and its cycle. Count a shared allowance once. Use the account's billing months even where they differ from ZeroBill's UTC months.
  - Mark every gap unknown. Do not fill it with zero, an average or a current reading.
  - A shortfall is demand above the verified allowance, or any job blocked because a verified allowance ran out. Being close to it is not one, and no percentage cutoff applies.
  - Pass: every owner has three known months and a recorded result of shortfall or no shortfall. Record only anonymous results here, without names, account details or raw figures.
  - Stop: a required figure is missing or the allowance cannot be verified. Leave R9 open.
  - Rollback: none needed, since nothing is changed.

  **2027-01-02: passed, with a shortfall for one owner.** The operator counted every job of every private run that GitHub still lists for October to December 2026, all attempts included, and compared hosted minutes with the billing report where it was readable. The two agree within 5% in each month.

  | Owner | Demand in each of the three months | Result |
  | --- | --- | --- |
  | A | More than twice the free GitHub and Blacksmith minutes together. Self-hosted runners absorbed more than half of it. GitHub reported every hosted minute as fully discounted | Shortfall |
  | B | Below the smallest GitHub plan's included minutes, with almost no self-hosted jobs | No shortfall |

  Local minutes are estimates of hosted minutes, rounded up per job. Blacksmith publishes no history of its allowance, so the current one is assumed for all three months. That is an exception to the rule above against filling a gap with a current reading. Owner A's result would hold even at twice that allowance. Private repositories deleted since then are missing and could only add demand.

## One-slot qualification

R1 and R3 to R6 passed and R8 is go for one slot.

The [live approval for R1 to R3](design.md#closed-live-approval) is closed. It allowed no new credentials, paid jobs or route changes, and required a stop on pressure or uncertain cleanup. Every live step, including an R1 retry and the moved [R2](../2027-01-02-qualify-studio-runner-concurrency/tasks.md#r2-two-slot-comparison), needs a new approval.

- [x] R1. Drain Studio, update its host and controller to the build from #89, then run the one-slot baseline in one idle 15-minute window with two read-only full checks on a temporary branch.
  - Pass: both checks succeed once on the pilot runner, times are recorded, and guests and registrations reach zero.
  - Stop: pressure, uncertain drain or cleanup, a failed or repeated check, or the window ends.
  - Rollback: restore the previous build, one slot and the AI hold. Leave queued jobs in place.

  **2027-01-02: #89 baseline interrupted.** Two earlier service start attempts rolled back because of a duplicated executable argument. The corrected step checks that only `argv[0]` differs. Both services then ran `df95214` with a verified drain. One job queued for 37 seconds, then ran for 18 seconds and succeeded. Its guest was first seen starting 21 seconds after the job queued and was configured 12 seconds later. The combined local safety monitor stopped the run without reporting which condition fired, so no pressure cause is proven. The second job was still unassigned at cleanup and was not cancelled.

  Rollback verified, which does not pass the comparison: prior binaries, one slot and the AI hold restored, zero guests and registrations, temporary branch removed and hosted route unchanged.

  **Manual cleanup after the rollback.** The operator separately approved cancelling the stranded trial run, and only that run. Before cancelling, the parent thread that coordinates this pilot rechecked that it held one unfinished job with no assignment. Afterwards it verified that the first job was still successful, the other was cancelled without ever being assigned, no runners remained and no workflow was queued, pending, requested, waiting or running. This is recorded from that report. It was a manual step: ZeroBill cancelled nothing, it grants no further cancellation authority and it does not make R1 pass.

  **Restoration confirmed.** The parent thread also confirmed that the controller and host launch plists and configs were restored byte for byte, with both services running. It found one configured slot, no slot records or guests, the original base disk identity and no clones, the AI hold in place, the hosted route unchanged, no registrations and no unfinished runs. This closes out the interrupted attempt. It is no R1 or [R2](../2027-01-02-qualify-studio-runner-concurrency/tasks.md#r2-two-slot-comparison) pass and does not complete R3, which follows the windows.

  R1 and R2 stayed unchecked, and no two-slot run took place. No live approval carries over to a retry. In the next test, every stop must name the condition that triggered it.

  **Stop record for a retry.** The interruption came from the temporary external loop, so the fix stays in that loop and the approved #89 build is unchanged. The [pilot stop record](../../../../docs/testing.md#pilot-stop-record) keeps the same four conditions and prints a fixed code, UTC time, threshold and readings for each. Offline samples exercised every condition, unavailable inputs and the preflight hold. Nothing had run on Studio when this was recorded, and the cause of the 2027-01-02 interruption remains unattributed.

  **2027-01-02: #89 one-slot baseline passed.** The run used `df95214` with one slot. Both checks queued at 06:02:16 UTC, and both succeeded once. The pair took 125 seconds from queue to the last finish. Times are UTC.

  | Check | Guest starting | Configured observed | Job ran |
  | --- | --- | --- | --- |
  | First | 06:02:48 | 06:03:01 | 06:03:04 to 06:03:23 |
  | Second | 06:03:47 | 06:03:59 | 06:04:03 to 06:04:21 |

  Cleanup was verified with the checks listed in the [moved R2 record](../2027-01-02-qualify-studio-runner-concurrency/tasks.md#r2-two-slot-comparison).
- [x] R3. Clean up after the windows and restore one slot and the AI hold.
  - Pass: the temporary branch is gone, guests, registrations and charges are zero, one slot and the AI hold are verified, and routes are unchanged.
  - Stop: any guest, registration or charge cannot be accounted for.
  - Rollback: keep the AI hold closed, retain the charges and report the blocker. Never force a guest down.

  **2027-01-02: cleanup passed.** The timed rollback was disarmed after the restore. Verification found zero guests, slot records, registrations and pending jobs, with the temporary branch and base copy gone. The original configs, launch plists and one slot, the AI hold and a fresh drain receipt were verified. The hosted route was unchanged and paid usage was zero.
- [x] R4. Finish the safety checks, offline first and then on a real guest. Supervise one-job registrations with verified scope and isolated caches. Test credential and network isolation, denied host access, racing withdrawals, job completion and quarantine on ambiguous shutdown. Compare 4 GiB Studio guests with the 5 GiB baseline and reject routes whose minimum a matching slot cannot guarantee at full concurrency. Test disabled-by-default conservative accounting with one, two and three guests, simultaneous requests, an unrelated VM, missing or stale evidence, pressure, AI drains and memory return. Verify Immich and Colima in separate Lima homes, including no Colima autostart, the single-VM case, and that a missing VM, changed disk device or inode, size or autostart identifier, changed process, restart, name overlap or competing CI autostart blocks admission. Test growth reservation and that matching counts alone release nothing.
  - Pass: `go vet ./...` and `go test -race ./...` cover each offline case, and both live gates below are recorded.
  - Stop: any case admits unsafe work or releases an unproven charge.
  - Rollback: keep one slot and conservative accounting disabled where it is not yet proven.

  **Offline evidence by clause (fixtures only, nothing live).** No case admitted unsafe work or released an unproven charge. Tests are named without their `Test` prefix. Packages are under `internal/`.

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

  **2027-01-02: live gates passed.** The same two full Node checks ran one after the other on one 2-CPU slot, with the #89 controller and the #95 diagnostic host, once at each guest size. Times are UTC.

  | Guest | Queued | Guest and starting observed | Job ran | Queue to last finish |
  | --- | --- | --- | --- | --- |
  | 4 GiB | 08:17:19 | `zb-27` 08:17:36, `zb-28` 08:18:36 | 08:17:50 to 08:18:08, 08:18:51 to 08:19:10 | 111 seconds |
  | 5 GiB | 09:00:30 | `zb-29` 09:00:49, `zb-30` 09:01:49 | 09:01:05 to 09:01:24, 09:02:03 to 09:02:21 | 111 seconds |

  The first 5 GiB preparation timed out before dispatch and its automatic rollback was verified. The row above is a fresh preparation of the same workflow.

  All four jobs passed and saw the expected guest size. They found no host paths or shared mounts, none of the listed credentials, forwarded variables or management sockets, and no earlier workspace, home, tool cache or npm markers. These checks cover fixed lists of names, not every route to the host. Network denial was not probed again: it rests on the [assignment trial](../../../../docs/testing.md#studio-linux-assignment-trial), which required host, LAN and IPv6 denial from inside its passing job. The equal pair times support no speed claim.

- [x] R5. Verify the one-slot canary on Studio. Before pausing CI, reconcile all VM processes and disks, validate free hosted routing and prepare a timed rollback. Verify an unknown VM prevents the pause. Recheck after legacy shutdown and before handoff.
  - Pass: listeners, startup files, DHCP, privileges and repository routes are verified after the canary and after a rehearsed restore.
  - Stop: an unverified VM, a competing autostart or conflicting disk ownership.
  - Rollback: restore the previous listeners, startup settings and routing without stopping background services.

  **2027-01-02: partial at first.** Live disk identities matched during and after the runs. A dry run that left out Colima was correctly refused, but only in the operator's own check. The 600-second DHCP setting, the restricted helper's ACL and checksum and the launch files were verified. No maintenance pause or legacy CI shutdown ran, so the refusal of a real pause, the recheck after shutdown and the full canary and restore pass were unproven.

  **2027-01-02: passed in the final window, 11:54 to 12:30 UTC.** Host and controller ran the build from #102.

  - **Refusal.** With Colima left undeclared, the inventory check refused the real pause command. The host and controller kept their processes and nothing changed. With both VMs declared it passed, and only then did the pause run.
  - **Legacy CI.** All three legacy services were already disabled. The check confirmed that before the pause, after the restart and before the guest handoff.
  - **Canary.** One real run of three jobs passed on three disposable guests, one at a time. The route stayed `ubuntu-latest` and no minutes were billed.
  - **Restore.** The rehearsed restore ran with the timed one still armed. Configs, launch files, services, the listener, DHCP settings, the helper's ACL, the base disk, the AI hold and the empty slot matched the record taken before the window. The helper's checksum needs root and was not read again. No route was changed, and the temporary branch is gone.
- [x] R6. Test local priority. During an active job queue a second job and request an AI drain, then clear it. Verify at most one safe guest during light AI work. Include unannounced AI work. Run 10 planned AI and 10 planned render requests, each paired with a baseline run, and record the unexpected wait.
  - Pass: accepted work finishes, the queued job waits and later runs once, memory returns before the drain receipt, and the design's 5% limits hold for planned local work, Immich and Colima.
  - Stop: an interrupted job, OOM, persistent swap growth, paid minutes or a limit exceeded.
  - Rollback: close admission, let accepted jobs finish and restore the AI hold.
  - Scope: these trials run at one slot and qualify one slot only. The 5% limit covers [planned requests](design.md#planned-and-unexpected-ai-requests). The unexpected wait is recorded without a limit, by the operator's decision of 2027-01-02. Nested launches keep their own receipts.

  The hosted infrastructure queue was removed from this gate on 2027-01-02 by the operator's decision. It was not measured. Studio-only mode excludes infrastructure jobs, so this trial could not affect them.

  **Partial live evidence, reused.** The [isolated driver retest on 1 January 2027](../../../../docs/testing.md#studio-linux-assignment-trial) drained during an active job on one real slot, kept a second job queued until resume, and saw the first registration and clone removed before the receipt. That covers only the active-job drain and resume sequence. Light-AI admission, unannounced pressure, memory return under AI load, the 5% limits and the 20 paired trials are all unproven.

  **2027-01-02: failed, stopped early.** The test ran synthetic speech through local Whisper with the existing `with-studio` script and timed each run including the drain, under the existing completion-only drain policy. With CI held, 20 idle samples gave a nearest-rank p95 of 14.9181 seconds, so the 5% bound was 15.6641 seconds.

  Two checks queued at 09:13:27 UTC, ran on `zb-31` from 09:14:06 to 09:14:24 and on `zb-32` from 09:15:14 to 09:15:34, and both passed. Guest startup was not captured for these two. AI work was requested during each job, at 09:14:09 and 09:15:16, and took 35.974 and 41.984 seconds.

  Both were over the bound. The nearest-rank p95 of 20 samples is the 19th, so two slow runs already fail it even if the other 18 are faster. This is not a measured loaded p95. No set of 20 paired runs finished and no Blender comparison ran. Unannounced pressure, light AI work, the Immich and Colima limits and the hosted infrastructure queue, with no samples taken, are unproven.

  **Offline change after the run, not on Studio at the time.** A drain of an empty host now takes its three receipt samples early instead of at the five-second interval. This shortens idle drains only, including the idle drain inside a CI-held baseline, so a new baseline is needed and its 5% bound would be lower. It does not shorten a drain during a job. The two runs above were requested with about 15 and 18 seconds of the job left, and they exceeded the old bound by 20.3 and 26.3 seconds. The job's remaining time alone is more than the 0.75 seconds the bound allowed over the baseline p95, and accepted work is never interrupted. R6 stays unchecked.

  **2027-01-02: idle launcher timed with the #99 build.** `with-studio /usr/bin/true` ran on an idle Studio with zero guests while the `studio-ai` holder kept CI closed. Each build gave five valid samples.

  | Build | Samples in seconds | Median |
  | --- | --- | --- |
  | `f4d7816` (#88), the original | 12.08, 15.08, 15.08, 15.08, 15.08 | 15.08 |
  | `e9d10b7` (#99) | 8.07, 9.07, 9.07, 9.08, 9.07 | 9.07 |

  The median was 39.9% lower. The builds differ by more than #99, so this does not isolate its effect. It is not a workload p95. The first temporary launch plist repeated the program argument, so no host started and nothing was measured. The plist object was fixed and compared before the five valid samples, and the original was restored.

  **2027-01-02: passed under the planned-only limit.** The limit, sample counts and both arms were committed in `f4a1d37` before the first timed run. Whisper transcribed the same local recording four times per run. Blender rendered one fixed Cycles frame, on the CPU. Each ran 10 times with CI held and nothing queued, five before and five after the planned block, and 10 times while only the session drain held Studio and a real run of three jobs waited. Times include the launcher.

  | Seconds | Baseline median | Planned median | Baseline p95 | Bound | Planned p95 |
  | --- | --- | --- | --- | --- | --- |
  | Whisper | 35.056 | 35.157 | 35.597 | 37.377 | 35.897 |
  | Blender | 46.760 | 45.563 | 55.374 | 58.143 | 53.931 |

  Each Blender arm has one slow run, and at 10 samples that run is the p95. The next slowest were 49.590 seconds for the baseline and 48.845 for planned. The session drain itself took 9.06 seconds.

  - **Services.** Immich p95 was 8.22 ms in the baseline and 7.58 ms planned. Colima p95, read through one of its local web services, was 4.04 and 3.74 ms. There were no failed requests.
  - **Queue.** The three jobs waited through the whole session, then each ran once and passed.
  - **Unannounced AI work.** One Whisper run started without a drain during the first job. It took 26.317 seconds, the job passed and there was never more than one guest.
  - **Unexpected requests.** Whisper requested during the second job waited 34.1 seconds and Blender during the third 38.1, against 6 to 9 for a planned launch. The jobs finished first. These two samples have no limit and support no p95.
  - **Host.** Memory pressure stayed normal and swap fell. The receipt needs verified memory return, and each drain got one.

  R6 first asked to include unannounced pressure. The run started AI work without a drain instead, and memory pressure stayed normal. Closing admission on measured pressure is therefore unproven live. The [offline checks in R4](#one-slot-qualification) cover it.

  Ten samples per arm support this decision only.

### R8: one-slot go or no-go

- [x] R8. Record an explicit one-slot go or no-go with timings, the proven capacity and open blockers. Run `openspec validate --all --strict`.
  - Go: R1, R3, R4, R5 and R6 passed. One slot and the one pilot repository stay. No route, repository or capacity is promoted. Only then may [qualify-studio-runner-concurrency](../2027-01-02-qualify-studio-runner-concurrency/tasks.md) start, with its own approvals.
  - No-go: any of them failed or is unproven. Name each blocker. The follow-up stays closed.
  - Pass: the record matches the evidence above and routes, the sole polling scheduler and zero paid minutes are verified.
  - Stop: evidence for a claimed result is missing.
  - Rollback: keep the last proven capacity and record no-go.

  **2027-01-02: go for one slot.** R1, R3, R4, R5 and R6 passed, with the two limits on R6 that the operator changed that day. One slot and the one pilot repository stay. No route, repository or capacity is promoted. The pilot build and configuration were restored to what ran before the window, with the AI hold on. `openspec validate --all --strict` passed. [qualify-studio-runner-concurrency](../2027-01-02-qualify-studio-runner-concurrency/tasks.md) may now be considered, with its own approvals.

  **2027-01-02: no-go, earlier the same day.** One slot was not qualified. R1, R3 and R4 passed. R5 was partial and R6 had failed.

  After all runs, the original host, controller, configs and launch plists were restored. Verified: one polling scheduler at 30 seconds for Studio only, the AI hold and its receipt, no occupied slots, guests, registrations, unfinished runs or temporary branches, the route still `ubuntu-latest` and no billable entries in GitHub's timing for all three runs. `openspec validate --all --strict` passed.

## Completed evidence

Fixture results alone do not qualify live use.

### Native client: no-go

- [x] A. Decide offline whether the native client can recover a job accepted before a restart with no guest started. Replay a partial acquisition and a capacity drop to zero. Check the reconnect evidence against local records. Stop on uncertainty and record no-go before any live trial.

  **Offline decision — no-go for switching.** Keep polling with zero standby. The live native steps (former tasks B to D) were blocked by this and are now backlog. In the [v0.5.0 fixtures](../../../../internal/collect/testdata/scaleset), run `go test -race ./...`. TestAcquisition retries a partial grant. TestPartlyAcquiredOfferIsDeleted acknowledges the offer. TestDrop shows an outstanding poll can still use the old limit. These are separate observations.

  A separate offline replay offered requests 9 and 10 twice, granting 9 in one case and 10 in the other. Assume a crash before saving the reply. The local intent is identical. With one assigned job supplied to each fresh listener at zero capacity, both initial callbacks were identical. Counts can size a pool. They cannot identify the grant. The [session contract](../../../../docs/native-lifecycle.md#what-the-listener-can-do) gives no proven way to return that work or guarantee it survives a prolonged drain. The replay models reconnect data and does not establish that GitHub lost a job. Reopen A only with evidence of safe recovery, including a count-based approach if it can prove completion once after resume.

  **Earlier warm trial rejected.** Run `go test -race ./internal/registration -run TestSupervisorDrainAcrossAssignmentAndRestart`. A demand-started listener stayed idle after its queue cleared. The loopback service exposed job 8 during SDK removal and returned 204. After the supervisor, Linux host and registrar reopened their records, the guest kept running. The fixture reported completion. The ledger recorded one served attempt. Job 9 queued again without a replacement. The charge stayed while the probe reported 512 MiB. At zero the supervisor acknowledged the drain with no registrations, guests or charges left.

  The fixture supplies the completion and memory samples. It cannot prove exactly-once execution or rule out an assignment hidden until after shutdown. The [SDK removal contract](../../../../docs/sdk-withdrawal.md#what-it-rests-on) gives no such guarantee. Keep zero standby and wait for natural exit and deregistration unless the service can prove that removal excludes racing assignments.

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
