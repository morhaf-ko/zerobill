# Design

## Context

ZeroBill 0.15 selects repository variables. An online primary remains usable until the queue timeout even when every listener is busy. The hosted-first bot route already compares the share of each allowance used. Reuse that ordering for enrolled Linux CI. One-minute checks can observe later jobs but cannot retarget jobs already queued.

## Goals / Non-Goals

Minimize paid usage and idle Studio time while protecting local work. Measure successful completions and tail latency. A high runner count can make builds slower. Avoid repository transfers, public self-hosted CI, signing keys, forced job cancellation and a new cluster. The controller cannot guarantee a fourth job runs on a particular host or that active jobs release memory instantly.

## Decisions

### Separate route choice from admission

Keep one writer per owner on the existing controller host. Run the existing owner loop independently for each identity, with separate credentials, API quotas, caches, verified variables, pauses, recovery journals and notifications. Use stable owner and repository IDs. Require a complete inventory before enabling a scope. A private-to-public change or transfer closes admissions and revokes eligibility. Recheck before registration. One owner's failure must not grant access or stall healthy owners.

A host supervisor owns its physical slots. Both owner loops send bounded demand to that supervisor. Serialize the capacity check and reservation there, including after restarts. A central database or two independent guest counters would add failure modes. Demand is a request, never authority to bypass local pressure.

[GitHub runner scope](https://docs.github.com/en/actions/concepts/runners/self-hosted-runners) limits personal registrations to one repository. Use repository-specific just-in-time registration for personal jobs. For organizations restrict groups to trusted private consumers. Require uniform compatibility and trust across any group sharing listeners. If exact scoping cannot be proved, leave that route hosted-only or waiting for operator action. Issue one job per clean execution environment. Never reuse writable caches, workspaces or credentials across trust boundaries. Test this on Casa before admitting a second owner.

### Resolve routes in order

| Work | Decision |
| --- | --- |
| Public Linux | Keep GitHub-hosted Ubuntu. Exclude from managed writes, registration and recovery. Preserve platform-specific public test matrices on hosted runners. |
| Enrolled private unsigned Apple jobs | Use only the fixed Studio macOS label after the disabled trial passes and the operator approves activation. Queue through pressure or unavailability. Preserve all other Apple routes. |
| Private infrastructure | Preserve the fallback-only Casa route and its pause behavior. |
| Hosted-only or legacy | Preserve existing restrictions, variables and order. Reject overlapping policies. |
| Enrolled private Linux | Prefer a compatible, verified free provider. Otherwise use the shared local primary when permitted, even at zero warm slots. If prohibited, use the existing waiting route. |

Enroll repositories explicitly after inventorying all consumers including reusable workflows, Docker requirements, architecture, toolchains and release jobs. Replace literal hosted Linux labels with the managed variable through reviewed workflow changes. A mixed repository can keep Apple jobs on their dedicated label. All consumers of a single variable must agree on eligibility. Do not silently convert incompatible jobs or release routes. A distinct managed variable or narrower enrollment is required for mixed classes. Do not give a general Linux listener the Apple label.

Reuse provider pauses, existing 15-minute hosted switching hold, quota comparison and verified writes. An exhausted or unsafe tier loses eligibility immediately. A zero reserve permits using the last included minutes only with verified provider-side blocking of paid work. Attribute usage to the actual billing account and period. Never pool unrelated allowances or multiply a shared subscription. Serialize shared billing claims or disable that provider for additional owners. Deduct outstanding estimates once and reconcile them against reported usage. Treat missing provider entitlement, unknown job cost or stale usage as ineligible for new hosted work. A failed required read still blocks writes. Alert on stale hosted variables since an old value can remain live. A hard spending block can reject a queued job. Preserve the existing guarded recovery path and report ineligible runs. No silent retries or new paid routes.

A single shared local label lets GitHub match both hosts. Keep Casa's infrastructure label available only to its authorized scope. Count existing infrastructure demand before offering new shared Casa slots. Prevent general jobs from consuming a pending infrastructure reservation. GitHub can assign any compatible idle listener, so count registrations as availability rather than a guarantee of placement. If all five slots are occupied, a sixth job waits. A subsequent hosted allowance reset affects future selections. Preserve existing grace periods, verified replacements, journal and eligibility checks. Saturation, sleeping guests and pressure alone never trigger recovery cancellation.

### Wake from zero

Use the existing active-job polling path first. Prove it discovers queued shared and Apple jobs even with zero registrations and unchanged parent lists. Add signed [workflow_job events](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#webhooks-for-autoscaling) only if measured cold-start delay requires them. Events hint at demand. Verify current job state, attempt, labels, visibility, trusted workflow and ownership through GitHub before acting. Reconcile missed, duplicate, cancelled and out-of-order events. Reuse pagination and conditional reads within each credential scope. Bound requests during GitHub outages.

Deduplicate by owner, repository, run, attempt and job ID. Subtract pending starts and eligible idle listeners from outstanding demand. Grant each request at most one start across hosts using one owner coordinator and expiring claims. Never infer that a particular GitHub job must match that listener. Reconcile actual assignments before offering more slots. Prefer infrastructure on Casa, then alternate waiting owners with oldest eligible work first within each owner. Age blocked work and alert before queue expiration. Let other compatible jobs proceed if one profile cannot fit. A zero-demand host starts nothing.

### Budget the host once

Compute a total CI budget from physical memory less verified non-CI use, OS safety margin and forecast local growth. Subtract full charges for starting, idle, assigned, draining and uncertain guests once. When starting from available memory, add back only proven resident guest use already deducted, never a guest's configured size. If attribution is unsafe, withhold additional starts. Apply the same rule to CPU. Include per-guest overhead exactly once. Re-read state after every transition.

| Studio trial profile | Guest RAM | Guest CPUs | Conditions |
| --- | --- | --- | --- |
| Standard Linux | 4 GiB | 2 | First trial against existing 5 GiB guests |
| Lightweight Linux | 2 GiB | 1 | Measured lint or small unit jobs only |
| Heavy Linux | 6 GiB | 3 | Measured build need, capped by the same budget |
| macOS ARM64 | 8 or 10 GiB | 4 | One disposable guest for unsigned builds and simulator tests |

Treat these as experiments. Charge measured VM overhead on top. Trial Apple overhead starts at 2 GiB and one CPU. The disabled runner profile currently models 12 GiB plus overhead. Keep it as a comparison and require a reviewed configuration change before activation. Test 10 GiB first, then 8 GiB. If both fail, defer activation pending sizing review. Never shrink a running VM.

With no existing commitments and 15 GiB safely available after Linux overhead, three standard guests fit if six CPUs are available. With 10 GiB, two fit. With less than 4 GiB, no standard guest fits. A 10 GiB Apple guest plus 2 GiB overhead leaves 3 GiB from a 15 GiB budget before Linux overhead. It cannot coexist with a standard guest there. Cap Linux at three, macOS at one, and enforce the combined CPU and memory envelope even when both owners request work simultaneously. Untrusted jobs cannot request arbitrary sizes. Start with a uniform standard pool. Add other sizes only with verified class-specific matching, otherwise GitHub could send a build to a small guest.

Sample macOS pressure, compression, swap growth, CPU headroom, I/O and declared AI or render demand. Forecast positive growth over boot and drain time, taking the larger of measured growth and declared additional demand. On Casa use [Linux PSI](https://docs.kernel.org/accounting/psi.html), memory, swap, I/O and service latency. Casa runs two containers sharing a single 5 GiB ceiling, including infrastructure. Studio guest sizes do not apply to Casa. Enroll a shared workload only if every matching slot can guarantee its minimum under concurrent load. A job requiring 4 GiB cannot share the label if Casa cannot guarantee it. A third, isolated lightweight trial needs separate approval and a measured win. Disable admission without calibrated thresholds.

### Drain, stop and restore

Proposed trial timings are five-second samples, expiry at 15 seconds and a 30-second control lease renewed every ten seconds. Reduce admission immediately on pressure. Close all new Studio admissions on exclusive local demand. Allow normal cold starts from a fresh healthy history. After pressure, require three continuous healthy minutes below lower thresholds, then add one slot per recovery window. Start only with verified demand. Withdraw unused listeners and stop idle Studio guests after a proposed 60 seconds, immediately on pressure. A completed one-job guest must be cleaned before reuse. An Apple clone is always discarded after verified shutdown. Retain no permanent warm floor.

Use outbound authenticated private control, bound to host identity, boot session and monotonic sequence. Reject replay, excess scope, stale sessions and competing writers. Keep broker credentials, management sockets, personal files and signing keys outside guests. Permit only fixed supervised units and named guests. Block LAN, host and management access from jobs. No arbitrary commands. Retain an independent local watchdog. A missing lease prevents new assignments. Never stop an accepted job. On withdrawal reconcile listener exit, worker state and remote assignment. Quarantine uncertain slots, retain their full charge and alert. Require confirmed shutdown and memory return before releasing the charge. An exclusive AI launcher may wait for this receipt before loading a model. Unannounced rapid growth can still outpace a drain.

Replace unconditional VM boot with supervisor startup only during approved activation. Reconcile real guests before admission after boot, sleep or controller failure. Disable old competing supervisors. Keep recovery independent of desktop login where supported and document FileVault and macOS session dependencies.

## Risks / Trade-offs

- Hosted-first saves local work but an incident can delay hosted jobs. Use verified health and existing recovery rules. A new variable cannot rescue an assigned job.
- Static shared labels alone leave guests warm. Kubernetes adds a scheduler without visibility into native macOS demand. Evaluate GitHub's [scale set client](https://github.com/actions/scaleset) if polling or listener withdrawal fails the trial. It still needs host limits and registration isolation.
- Infrastructure and personal jobs can compete on Casa. Measure service and queue latency. Never promise strict priority after assignment.

## Migration Plan

1. Replay recorded fixtures. Shadow both owners with isolated state and no writes, notifications, registrations or lifecycle actions. Capture baseline routes, idle VM time, starts, queue age, throughput, memory returned and billed minutes.
2. Trial hosted-first for one trusted private Linux scope with billing blocks verified. Test exhausted allowances, partial reads, month rollover and a hosted incident. Require explicit approval for live changes.
3. Enable one standard Studio guest, then three, then both Casa slots. Compare at least five paired five-job batches of workloads verified to fit either host at full concurrency against v0.15 with equivalent caches and hosted tiers exhausted. Require five overlapping jobs in each healthy batch, higher median successful jobs per hour and no worse p95 queue time. Measure cold starts separately. Test cross-owner fairness and isolation before onboarding personal jobs.
4. Compare 20 paired runs per AI and render workload to CI disabled. Include drain wait. Require at most 5% worse p95 time, Casa service and infrastructure queue p95 within 5% of baseline, no OOM, persistent swap growth, interrupted jobs or paid minutes. Verify zero guests after idle cleanup. Measure actual energy if claiming electricity savings.
5. Gate optional Linux sizes, the third Casa slot and Apple separately. Verify unsigned builds, simulator tests, image integrity, denied network paths and clean second clones. Apply five-job overlap only to shared Linux batches. Compare successful throughput and p95 completion time on identical eligible workloads against standard Studio Linux where compatible, two Casa slots or the 12 GiB Apple baseline respectively. Require measured benefit and the local workload and safety limits in step 4.
6. Roll back by freezing new enrollment, restoring verified prior variables with the same owner writer, serving already queued labels safely until clear, then draining guests and restoring prior supervision. Preserve pauses, recovery records and billing blocks. Escalate stranded jobs without cancelling them.
