# Design

## Context

ZeroBill 0.15 selects repository variables. An online primary remains usable until the queue timeout even when every listener is busy. The hosted-first bot route already compares the share of each allowance used. Keep that ordering for existing hosted-first routes. One-minute checks can observe later jobs but cannot retarget jobs already queued.

## Goals / Non-Goals

Qualify one disposable Studio Linux runner for one private repository: start it on verified demand, keep zero standby VMs and return to zero guests for AI work. Keep verified polling and free hosted fallback. Running two or three at once is a separate change, [qualify-studio-runner-concurrency](../qualify-studio-runner-concurrency/design.md), which depends on this one's [R8 go](tasks.md#r8-one-slot-go-or-no-go). Minimize paid usage and idle Studio time while protecting local work. Measure successful completions and tail latency. A high runner count can make builds slower. Avoid repository transfers, public self-hosted CI, signing keys, forced job cancellation and a new cluster. The controller cannot guarantee that active jobs release memory instantly.

## Decisions

### Hosted-only, polling or native scale sets

| Option | When free minutes last | When they run out | Effect on Studio | Decision |
| --- | --- | --- | --- | --- |
| Hosted CI only, with a spending block | Jobs run at no cost | Private jobs stop until the allowance resets | None | The baseline, and enough if no shortfall appears |
| Existing polling with one Studio slot | The same hosted routes | New jobs can wait for the Studio slot | AI work can wait for a running job. R6 failed | Keep as built and do not extend |
| GitHub scale sets | The same hosted routes | The same Studio slot | The same wait for a running job | [No-go](#native-scale-set-client-no-go): a lost acquisition reply cannot be resolved |

Scale sets could start jobs sooner, but they add no free minutes and do not shorten a drain.

**Freeze.** Do no further runner work until [R9](tasks.md#usage-check-before-more-runner-work) is complete for every owner and shows a shortfall for at least one. This covers new R5 and R6 windows, scaling and the backlog. Missing months are unknown and do not lift the freeze. A shortfall only allows the operator to consider the next step, which still needs its own approval. If no owner has a shortfall, hosted CI alone meets the need and the operator decides whether to close this change.

### Frozen pilot architecture

Keep the current architecture: one scheduler (the existing polling controller), one private Linux test repository and disposable one-job guests on Studio. Add no component during the pilot. For every job record queue time, guest startup, job start, finish and cleanup. Change one measured bottleneck at a time and repeat the same comparison. Stop on the first safety failure, or after three unsuccessful iterations and reconsider the architecture.

A failed comparison restores the last proven capacity, currently one slot, and records the blocker. It never counts as success.

### Native Scale Set Client: no-go

The offline replay could not prove which job a lost acquisition reply had granted, so polling stays. The evidence is under task A in [tasks.md](tasks.md). Reopening the client is backlog work.

### Existing Studio pilot and rollback

Reuse verified queue polling and a repository-scoped GitHub one-job registration. Start with one fixed 4 GiB, 2 CPU ARM64 Tart guest with Softnet and zero warm guests. Keep existing free-only routing and guarded recovery. Measure real headroom before expanding concurrency.

Block new admission during an AI drain. Preserve accepted work and retain the memory charge until deregistration and guest exit are confirmed. If assignment or withdrawal is uncertain, quarantine the slot and surface the blocker. An idle observation or an undocumented removal response does not establish a safe withdrawal fence. For the one-runner Studio pilot, wait for the guest to exit and deregister on its own. An idle registered runner may hold the drain open indefinitely. Other hosts retain their existing policy.

### Separate route choice from admission

Keep one writer per owner on the existing controller host. Run the existing owner loop independently for each identity, with separate credentials, API quotas, caches, verified variables, pauses, recovery journals and notifications. Use stable owner and repository IDs. Require a complete inventory before enabling a scope. A private-to-public change or transfer closes admissions and revokes eligibility. Recheck before registration. One owner's failure must not grant access or stall healthy owners.

A host supervisor owns its physical slots. Both owner loops send bounded demand to that supervisor. Serialize the capacity check and reservation there, including after restarts. A central database or two independent guest counters would add failure modes. Demand is a request, never authority to bypass local pressure.

[GitHub runner scope](https://docs.github.com/en/actions/concepts/runners/self-hosted-runners) limits personal registrations to one repository. Use repository-specific just-in-time registration for personal jobs. For organizations restrict groups to trusted private consumers. Require uniform compatibility and trust across any group sharing listeners. If exact scoping cannot be proved, leave that route hosted-only or waiting for operator action. Issue one job per clean execution environment. Never reuse writable caches, workspaces or credentials across trust boundaries. Test this on Studio before admitting a second owner.

### Resolve routes in order

| Work | Decision |
| --- | --- |
| Public Linux | Keep GitHub-hosted Ubuntu. Exclude from managed writes, registration and recovery. Preserve platform-specific public test matrices on hosted runners. |
| Enrolled private unsigned Apple jobs | Use only the fixed Studio macOS label after the disabled trial passes and the operator approves activation. Queue through pressure or unavailability. Preserve all other Apple routes. |
| Private infrastructure in the Studio-only rollout | Keep the hosted-only restriction. Use verified included capacity or wait on `zerobill-wait`. Never register a local listener for this work. |
| Hosted-only or legacy | Preserve existing restrictions, variables and order. Reject overlapping policies. |
| Deferred hosted-first enrollment | Prefer a compatible, verified free provider. Otherwise use the shared local primary when permitted, even at zero warm slots. If prohibited, use the existing waiting route. |

Enroll repositories explicitly after inventorying all consumers including reusable workflows, Docker requirements, architecture, toolchains and release jobs. Replace literal hosted Linux labels with the managed variable through reviewed workflow changes. A mixed repository can keep Apple jobs on their dedicated label. All consumers of a single variable must agree on eligibility. Do not silently convert incompatible jobs or release routes. A distinct managed variable or narrower enrollment is required for mixed classes. Do not give a general Linux listener the Apple label.

Reuse provider pauses, existing 15-minute hosted switching hold, quota comparison and verified writes. An exhausted or unsafe tier loses eligibility immediately. A zero reserve permits using the last included minutes only with verified provider-side blocking of paid work. Attribute usage to the actual billing account and period. Never pool unrelated allowances or multiply a shared subscription. Serialize shared billing claims or disable that provider for additional owners. Deduct outstanding estimates once and reconcile them against reported usage. Treat missing provider entitlement, unknown job cost or stale usage as ineligible for new hosted work. A failed required read still blocks writes. Alert on stale hosted variables since an old value can remain live. A hard spending block can reject a queued job. Preserve the existing guarded recovery path and report ineligible runs. No silent retries or new paid routes.

#### Missing usage is not exhaustion

| State | Evidence | New hosted work on that provider |
| --- | --- | --- |
| Available | Fresh, complete usage below the usable allowance | Allowed with the spending block |
| Exhausted | Fresh, complete usage at or above the usable allowance, after claims | None until fresh usage shows capacity |
| Unknown | Usage or the allowance is missing, stale, incomplete or unbounded | None until a fresh, complete read. Never report it as exhausted or available |

The operator tells these states apart from the existing log and `status --refresh`. An old figure decides nothing.

If no hosted provider is available while Studio is held for AI work, keep the hold and start no guest. New selections may only use a label that cannot spend: the pool label, or `zerobill-wait` where local work is prohibited. The operator then restores the usage read or waits. Do not assume that a route change moves queued jobs. Existing guarded recovery still applies outside the pilot, but it skips ineligible runs. GitHub cancels a job that waits 24 hours for a self-hosted runner, so check the age of queued jobs.

A failed required read still blocks writes, so a variable can stay on a hosted label. The existing warning covers this. Only the provider's spending block prevents a charge then.

`run` reads the controller's config and not its state, so it cannot see a Studio hold. The operator checks the hold by hand with the existing [planned session checks](../../../docs/local-drain.md#planned-sessions-with-hosted-ci). This adds no telemetry or combined report.

Studio serves the local Linux label. GitHub can assign any compatible idle listener, so require every matching slot to guarantee the job minimum at full concurrency. Jobs beyond the free slots wait on the same label until slots return. If Studio is drained or unavailable, start nothing. Keep an eligible local queue even at zero warm slots. Use the waiting route for future selections when local work is prohibited. A hosted allowance reset affects future selections only. Preserve existing grace periods, verified replacements, journal and eligibility checks. Saturation, sleeping guests and pressure alone never trigger recovery cancellation.

Select Studio alone explicitly. Reuse the controller, authenticated leases and polling. Pin only Studio’s certificate, reject a second host or a conflicting mode and isolate dispatch state by mode. Require a fresh Studio guarantee after controller startup or a host reboot. Do not query Casa, count infrastructure jobs or require a Casa report. Remove the Casa memory ceiling only for this mode. Keep the existing two-host default and dedicated Casa-only option intact for legacy installations. Legacy deployments keep their restricted routes, infrastructure reservations, two-container 5 GiB ceiling, pressure checks and separate approval and benchmark for a third lightweight slot. A missing pin never selects a different mode.

### Budget the host once

Compute a total CI budget from physical memory less verified non-CI use, OS safety margin and forecast local growth. Charge each starting, idle, assigned, draining or uncertain guest in full, including its overhead. Add back only measured resident guest memory already deducted from available memory. Apply the same rule to CPU. Recheck after each transition.

By default, block additional starts when guest memory attribution is missing. Studio may opt into conservative accounting for known running guests only. Use a fresh lower bound on available memory and give no credit for a guest whose residency is unknown. Its resident pages may reduce available memory while the ledger still charges the guest in full. This can admit fewer jobs. Never record unknown residency as zero or use the conservative estimate as proof of release.

Require a fresh, complete inventory that matches the ledger. A missing or unrelated VM, invalid measurement, uncertain shutdown, pressure or exclusive local demand blocks new starts. Keep accepted jobs running. Release a charge only after confirmed shutdown and fresh evidence that the slot has returned its memory.

In conservative mode, verify each declared background VM independently. For this rollout, Immich uses the main Lima home and Colima uses its own. Run `limactl list` once per configured home with an explicit `LIMA_HOME`. Pin each home, instance name, disk device and inode, CPU count, memory size and expected autostart state. Immich has a specific autostart identifier. Colima explicitly expects none. An omitted expectation grants no exception. Keep existing single-VM declarations valid. Reject overlapping names or disks and require one stable owner process per disk across the measurement. After a restart, require fresh identity checks and a healthy window. Never start, stop or drain background VMs.

Before pausing CI, match every macOS virtualization process to its open disk, including the current CI runners. A missing, stopped, changed or undeclared background VM, ambiguous evidence or an unexpected autostart blocks maintenance before any route changes. Recheck after the old runners stop and before handing off work. A competing CI autostart blocks guest launch. Reserve each verified background VM’s configured memory and CPUs plus overhead as local growth. This can double-count resident pages. Give no credit for them.

With background VMs running, releasing a CI guest needs positive proof: the guest is stopped, the process identified as holding its disk is gone, every remaining VM process is freshly matched to a declared background VM or a running CI guest, and a later sample shows the slot's memory returned. Matching VM and instance counts is not proof. A guest whose owner process was never identified keeps its charge. Without a declaration, the existing conservative release rule stays.

| Studio trial profile | Guest RAM | Guest CPUs | Conditions |
| --- | --- | --- | --- |
| Standard Linux | 4 GiB | 2 | First trial against existing 5 GiB guests |
| Lightweight Linux | 2 GiB | 1 | Measured lint or small unit jobs only |
| Heavy Linux | 6 GiB | 3 | Measured build need, capped by the same budget |
| macOS ARM64 | 8 or 10 GiB | 4 | One disposable guest for unsigned builds and simulator tests |

This change configures one slot on the Standard Linux row. The other rows are backlog. The counts below are admission arithmetic, covered offline under R4, not a configured or qualified capacity. Charge measured VM overhead on top. Trial Apple overhead starts at 2 GiB and one CPU. The disabled runner profile currently models 12 GiB plus overhead. Keep it as a comparison and require a reviewed configuration change before activation. Test 10 GiB first, then 8 GiB. If both fail, defer activation pending sizing review. Never shrink a running VM.

With no existing commitments and 15 GiB safely available after Linux overhead, three standard guests fit if six CPUs are available. With 10 GiB, two fit. With less than 4 GiB, no standard guest fits. A 10 GiB Apple guest plus 2 GiB overhead leaves 3 GiB from a 15 GiB budget before Linux overhead. It cannot coexist with a standard guest there. Cap Linux at three, macOS at one, and enforce the combined CPU and memory envelope even when both owners request work simultaneously. Untrusted jobs cannot request arbitrary sizes. Start with a uniform standard pool. Add other sizes only with verified class-specific matching, otherwise GitHub could send a build to a small guest.

Sample macOS pressure, compression, swap growth, CPU headroom, I/O and declared AI or render demand. Forecast positive growth over boot and drain time, taking the larger of measured growth and declared additional demand. Disable admission without calibrated thresholds. Keep the infrastructure route independent of Studio pressure.

### Planned and unexpected AI requests

| Request | What happens | What it still needs |
| --- | --- | --- |
| Planned | The operator takes one [session drain](../../../docs/local-drain.md#planned-sessions-with-hosted-ci), gets its receipt before AI work is ready and holds it until the session ends | A fresh receipt for every nested launch |
| Unexpected | AI work is ready before a session receipt exists. Admission closes at once, and the work waits for any running job | The same fresh receipt |

This split is for procedure and measurement. It adds no setting or priority, and neither type skips a safety check or interrupts an accepted job.

**The 5% limit applies to planned requests only.** The operator changed this on 2027-01-02. An unexpected request waits for the running job, and [R6](tasks.md#one-slot-qualification) measured that wait at more than 5%. No scheduler can meet both that limit and the rule that accepted jobs are never interrupted, and the second rule stays. Report the unexpected wait beside the planned result, with no limit, and never pool the two.

Time runs from when the AI work is ready to when it ends, including every drain wait in between. If the session receipt is late, the request counts as unexpected. Record the session drain's own wait beside the planned samples. Unexpected samples must be requested while a CI job runs.

Each workload gets 10 planned requests paired with 10 baseline runs. The planned nearest-rank p95, which at 10 samples is the slowest run, must be within 5% of the baseline p95. Both arms use the same launcher, so both include its own drain wait. In the baseline arm the operator holds CI with nothing queued. In the planned arm only the session drain holds Studio while a real job waits on the pool label. Run half the baseline before and half after the planned block, so drift shows. Ten samples support this trial decision only and guarantee nothing about AI work in general.

A planned session does not need hosted capacity to protect AI work. Without verified free hosted capacity, new CI waits until the session ends.

### Drain, stop and restore

Proposed trial timings are five-second samples, expiry at 15 seconds and a 30-second control lease renewed every ten seconds. Reduce admission immediately on pressure. Close all new Studio admissions on exclusive local demand. While a drain waits on a host with no guest, take the samples its receipt needs early, without changing what the receipt needs. Allow normal cold starts from a fresh healthy history. After pressure, require three continuous healthy minutes below lower thresholds, then add one slot per recovery window. Start only with verified demand. Where safe withdrawal is proven, withdraw excess listeners and stop idle CI guests after a proposed 60 seconds, immediately on pressure. Shutdown applies to CI guests only. Lima CI guests keep their behaviour, the polling pilot waits for natural exit and deregistration, and no other VM is touched. Discard each completed trial guest and provision a clean replacement only if eligible. An Apple clone is always discarded after verified shutdown. Retain no permanent warm floor.

Use outbound authenticated private control, bound to host identity, boot session and monotonic sequence. Reject replay, excess scope, stale sessions and competing writers. Keep broker credentials, management sockets, personal files and signing keys outside guests. Permit only fixed supervised units and named guests. Block LAN, host and management access from jobs. No arbitrary commands. Retain an independent local watchdog. A missing lease prevents new assignments. Never stop an accepted job. On withdrawal reconcile listener exit, worker state and remote assignment. Quarantine uncertain slots, retain their full charge and alert. Require confirmed shutdown and memory return before releasing the charge. An authenticated local AI or render launcher can request an exclusive drain and wait for this receipt before loading a model or starting a render. Unannounced rapid growth can still outpace a drain.

Replace unconditional VM boot with supervisor startup only during approved activation. Reconcile real guests before admission after boot, sleep or controller failure. Disable old competing supervisors. Keep recovery independent of desktop login where supported and document FileVault and macOS session dependencies.

## Risks / Trade-offs

- Hosted-first saves local work but an incident can delay hosted jobs. Use verified health and existing recovery rules. A new variable cannot rescue an assigned job.
- Kubernetes would still need local admission for native Mac workloads.
- A later route change cannot move a queued job. Report aging work and verify the hosted-only infrastructure queue separately.

## One-slot baseline

[R1](tasks.md#one-slot-qualification) is the baseline: two identical read-only full checks of one application commit on a temporary branch, clean caches, one 2-vCPU slot with 4 GiB. It passed on 2027-01-02. The two-slot comparison against it is in the [follow-up design](../qualify-studio-runner-concurrency/design.md#two-slot-comparison).

## Closed live approval

This approval is historical and closed. The interrupted R1 attempt on 2027-01-02 ended it, and it gives no authority to retry R1 or to run R2. Any further live step needs a new approval.

The operator had approved only this sequence:

1. Drain, then update the Studio host and controller to the build from #89.
2. One idle 15-minute window: one-slot baseline with two read-only full checks on a temporary branch.
3. Only if that succeeds, one matching 15-minute window on two slots with two read-only full checks.
4. Clean up, restore one slot and the AI hold.

Its limits were: no new credentials, paid jobs or route changes, stop on pressure or uncertain cleanup, and a new approval for anything else.

## Rollout and rollback

Run fixture tests before live steps and preserve billing blocks throughout. Offline results cover code paths only. They never stand in for the live gates in R4, R5 and R6.

Test local priority with 10 planned runs per AI and render workload [paired with CI held](#planned-and-unexpected-ai-requests), including drain wait, and record the unexpected wait separately. Require at most 5% worse p95 time, Immich and Colima service latency and hosted infrastructure queue p95 within 5% of baseline, no OOM, persistent swap growth, interrupted jobs or paid minutes, and zero guests after idle cleanup.

[R8](tasks.md#r8-one-slot-go-or-no-go) then records go or no-go for one slot.

**Rollback.** Freeze new enrollment, keep verified routes with the same owner writer, serve queued labels until clear, drain the affected guests and restore the last proven capacity and prior supervision. Preserve pauses, recovery records and billing blocks. Escalate stranded jobs without cancelling them.
