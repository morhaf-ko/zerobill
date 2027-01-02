# Tasks

**Closed on 2027-01-02 without a result.** Neither comparison passed and the on-demand pool stays at one slot. [use-runscaler-on-studio](../../use-runscaler-on-studio/proposal.md) explains why. The unchecked tasks stay unchecked and will not run.

Nothing here may start until the [one-slot change](../2027-01-02-add-resource-aware-runner-routing/tasks.md) records go at [R8](../2027-01-02-add-resource-aware-runner-routing/tasks.md#r8-one-slot-go-or-no-go). Task IDs R2 and R7 come from that change, and their text and records moved here. The records are live evidence unless a paragraph says offline.

Every step records queue time, guest startup, job start, finish, actual runner and cleanup. Change one measured bottleneck at a time. Stop on the first safety failure or after three unsuccessful iterations. A failed comparison restores the last proven capacity, records the blocker and stays unchecked.

R2 already has three windows without a passing comparison: one stopped before dispatch, one ran without overlap and one diagnostic window was stopped. Do not repeat any of them unchanged. Before the next window, reconsider the architecture as [design.md](design.md#preconditions-for-the-next-window) describes. Every live step needs a new approval.

A pass in R2 or R7 qualifies idle concurrency only. The count is not accepted beside local work until local-priority trials at that count, sized in the live approval, meet every 5% limit.

## R2: two-slot comparison

- [ ] R2. Only after the one-slot change's [R8](../2027-01-02-add-resource-aware-runner-routing/tasks.md#r8-one-slot-go-or-no-go) records go, with R1 passed, run the matching two-slot comparison in one 15-minute window with two read-only full checks.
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
  - **`memory` follows the [conservative budget](../../../../docs/studio-attribution.md#capacity-cost).** A second start needs idle available memory of at least `M + B + 2c + r + max(D, k·r)`: OS margin `M`, background VM reservations `B`, full charge `c` per guest including overhead, the first guest's resident memory `r`, declared growth `D`, and `k = max(1, horizon / history span)`. This assumes no other local rise. The guest's `r` counts in available memory and again as measured growth, on top of its full charge. With history shorter than the horizon, the rise is scaled up further. A temporary replay with one guest holding 4 GiB, no background VM and `k` of about 3 refused the second start with `memory`. With `k` of 1 the same host started it.
  - **Not known.** The run recorded no available memory, growth, history span or `r`, so it cannot show whether the second slot lacked room or only appeared to. Removing any term without a proven `r` could admit into memory that does not exist, so the gates stay.

  **Read-only follow-up on the idle host.** Reported by the thread that coordinates this pilot. The preflight was clear with zero guests. Available memory was between `M + B + 2c + D` and `M + B + 3c + max(D, c)`, so the result is inconclusive about the held tick. The retained event order showed `attribution` both before and after the `memory` refusal.

  **2027-01-02: diagnostic window stopped by an AI process.** One window ran with the host at `235c2fd` (#95), the #89 baseline controller and two slots of 1 CPU and 4 GiB each. Both checks queued at 07:46:12 UTC. The first guest was starting at 07:46:28 and observed configured at 07:46:39, and its job ran from 07:46:44 to 07:47:06 and succeeded. An AI process at 07:47:43 stopped the test before a second guest started.

  - **With the first charge held,** the `memory` refusal would still have been 7275 MiB short with no forecast growth above the fixed reservations. Forecast growth alone therefore cannot explain it.
  - **After the first charge was released,** a refusal with zero guests was 1245 MiB short. That decision would have fit without projected growth.
  - **Not known.** These figures do not show physical memory exhaustion or a defect.

  Cleanup was verified: no guests, registrations, charges or pending jobs, and the temporary branch and copy were removed. Only the unassigned job was cancelled. The original builds and configs, the AI drain receipt, one configured slot, the unchanged hosted route and zero paid usage were verified. Only one job ran, so this supports no speed claim and R2 stays unchecked. No further unchanged retry.

## R7: three-slot bursts

- [ ] R7. Only after R2 passes, with R4, R5 and R6 still passed and R8 still go in the one-slot change, test three slots with five paired five-job bursts and hosted allowances exhausted.
  - Pass: three jobs overlap, two wait, all five finish once, throughput improves, p95 queue time is no worse and no paid minutes are used.
  - Stop: any safety failure or three unsuccessful iterations.
  - Record, whether R2 or R7 passes or fails: the proven count and open blockers. Verify routes, the sole polling scheduler and zero paid minutes, and run `openspec validate --all --strict`.
  - Rollback: restore the last count accepted for use beside local work, which is one slot unless two has passed its local-priority trials, and record the blocker.

## Earlier idle comparisons

None of these qualifies concurrency.

- The earlier sequential sleep jobs did not overlap, and the cancelled Node pair never started.
- One idle slot ([task 2.5a](../2027-01-02-add-resource-aware-runner-routing/tasks.md#implementation-and-offline-checks)) completed two Node jobs in 140 seconds.
- Two slots completed the same pair in 105 seconds. Both jobs passed once, but the second started 20 seconds after the first finished. GitHub API timeouts delayed cleanup. Both guests and registrations cleared.
- The latest full checks both succeeded. One slot took 119 seconds and two took 84 seconds. The second job started 13 seconds after the first ended, so the shorter time does not prove overlap. One slot stays as rollback.
