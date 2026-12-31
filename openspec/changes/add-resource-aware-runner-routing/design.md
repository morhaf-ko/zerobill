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

Evaluate the [GitHub Scale Set Client](https://github.com/actions/scaleset) first in isolation. Compare its long poll against the current active-run and job polling path using identical bursts, zero guests, cancellations, lost sessions and reduced capacity. Measure queue-to-start p95, API calls and idle resources. Require verified registration scope for each owner type, no lost work, duplicate starts or unauthorized assignments, and no worse p95 with fewer requests or faster starts. If native support is missing or inconclusive, retain verified polling for that pool. If neither passes, keep the current deployment.

Use one scheduler per pool. For scale sets, reconcile TotalAssignedJobs (including running jobs) against existing assigned workers, pending starts and eligible idle listeners. Never count individual messages to estimate demand. Coordinate capacity across hosts before advertising it. Advertise only supportable capacity, including commitments. Test whether a cold pool can receive demand with no warm registrations. Distinguish zero guests from zero advertised capacity. Reducing the maximum cannot recall assignments. Reconcile assigned but unstarted work after pressure or reconnect, withhold unsafe starts and alert on stranded work. Local limits always win.

For polling, verify current attempt, labels, visibility, trusted workflow and ownership through GitHub even with unchanged parent lists. Deduplicate by owner, repository, run, attempt and job ID. Subtract pending starts and eligible idle listeners. Grant each request at most one start across hosts using one owner coordinator and expiring claims. Test duplicate, cancelled, missed and out-of-order events. Consider signed workflow_job hints only after measured delay. Reuse pagination and conditional reads within each credential scope. Bound reads during outages. Never start a competing scheduler on session loss. Freeze, reconcile, drain outstanding labels and verify the previous writer has stopped before switching.

Both paths must enforce scope before registration and reconcile actual assignments. GitHub may pick any matching listener. Prefer infrastructure on Casa, then alternate waiting owners with oldest eligible work first within each owner. Age blocked work and alert before queue expiration. Let other compatible jobs proceed if one profile cannot fit. A zero-demand host starts nothing.

### Budget the host once

Compute a total CI budget from physical memory less verified non-CI use, OS safety margin and forecast local growth. Charge each starting, idle, assigned, draining or uncertain guest in full, including its overhead. Add back only measured resident guest memory already deducted from available memory. Apply the same rule to CPU. Recheck after each transition.

By default, block additional starts when guest memory attribution is missing. Studio may opt into conservative accounting for known running guests only. Use a fresh lower bound on available memory and give no credit for a guest whose residency is unknown. Its resident pages may reduce available memory while the ledger still charges the guest in full. This can admit fewer jobs. Never record unknown residency as zero or use the conservative estimate as proof of release.

Require a fresh, complete inventory that matches the ledger. A missing or unrelated VM, invalid measurement, uncertain shutdown, pressure or exclusive local demand blocks new starts. Keep accepted jobs running. Release a charge only after confirmed shutdown and fresh evidence that the slot has returned its memory.

| Studio trial profile | Guest RAM | Guest CPUs | Conditions |
| --- | --- | --- | --- |
| Standard Linux | 4 GiB | 2 | First trial against existing 5 GiB guests |
| Lightweight Linux | 2 GiB | 1 | Measured lint or small unit jobs only |
| Heavy Linux | 6 GiB | 3 | Measured build need, capped by the same budget |
| macOS ARM64 | 8 or 10 GiB | 4 | One disposable guest for unsigned builds and simulator tests |

Treat these as experiments. Charge measured VM overhead on top. Trial Apple overhead starts at 2 GiB and one CPU. The disabled runner profile currently models 12 GiB plus overhead. Keep it as a comparison and require a reviewed configuration change before activation. Test 10 GiB first, then 8 GiB. If both fail, defer activation pending sizing review. Never shrink a running VM.

With no existing commitments and 15 GiB safely available after Linux overhead, three standard guests fit if six CPUs are available. With 10 GiB, two fit. With less than 4 GiB, no standard guest fits. A 10 GiB Apple guest plus 2 GiB overhead leaves 3 GiB from a 15 GiB budget before Linux overhead. It cannot coexist with a standard guest there. Cap Linux at three, macOS at one, and enforce the combined CPU and memory envelope even when both owners request work simultaneously. Untrusted jobs cannot request arbitrary sizes. Start with a uniform standard pool. Add other sizes only with verified class-specific matching, otherwise GitHub could send a build to a small guest.

Sample macOS pressure, compression, swap growth, CPU headroom, I/O and declared AI or render demand. Forecast positive growth over boot and drain time, taking the larger of measured growth and declared additional demand. On Casa use [Linux PSI](https://docs.kernel.org/accounting/psi.html), memory, swap, I/O and service latency. Casa runs two containers sharing a single 5 GiB ceiling, including infrastructure. Studio guest sizes do not apply to Casa. Enroll a shared workload only if every matching slot can guarantee its minimum under concurrent load. A job requiring 4 GiB cannot share the label if Casa cannot guarantee it. A third, isolated lightweight trial needs separate approval and a measured win. Disable admission without calibrated thresholds.

### Learn Linux memory needs before changing assignments

Start in observation mode. Record one trusted host measurement per job attempt, keyed by owner and repository IDs, workflow path and definition fingerprint, declared job ID, matrix variant, host type, architecture and execution environment including toolchain and service images. Resolve these from trusted metadata. If identity is ambiguous, keep the approved compatible baseline. Separate Casa observations from Studio. Invalidate recommendations when inputs change or evidence expires under the trial's documented freshness policy.

Measure peak concurrent memory over the complete attempt, including setup, child processes, service containers and cleanup. Use a single attributable boundary or synchronized totals. Never sum unrelated peaks or substitute the runner service's lifetime peak. Include guest OS needs once, charge host VM overhead separately and record CPU, duration, profile, outcome, swap and measurement completeness. Keep bounded numeric history per scope without logs or secrets. Hosted runs without equivalent telemetry cannot train the local policy.

Trial the latest 20 comparable attempts. Require complete successful measurements without pressure or truncation before downsizing. Sort peaks and take the 19th smallest (nearest-rank p95). Multiply by 1.25 before rounding up to the smallest approved Studio profile meeting CPU and memory requirements. For example, 1.5 GiB becomes 1.875 GiB and fits 2 GiB. A 1.7 GiB peak at p95 needs 2.125 GiB and rounds to 4 GiB. Reject downsizing if even one observed peak exceeds the candidate. Compare 2, 4 and 6 GiB against today's 5 GiB baseline. Treat both window and margin as trial values. A smaller host budget never justifies a smaller profile.

A confirmed workload memory exhaustion immediately excludes that size and smaller sizes for future matching work, even with incomplete data. In shadow mode report the exclusion without live actions. In applied mode immediately withdraw affected idle listeners and pending registrations, reconcile racing assignments and let accepted jobs finish. Withhold new admissions for affected work until safe. Persist this floor across restarts and history expiry until reviewed requalification. Distinguish host pressure and unrelated failures from job exhaustion. Fall back to the approved baseline only if still safe. If no approved profile fits, withhold admission and alert. Never force a retry.

Apply the largest safe requirement across every job that could match a listener. A verified isolated class can use its own recommendation. Otherwise keep a safe uniform pool or withhold the incompatible route. Never switch sizes under queued or running work. Drain old assignments before changing a pool's guarantees. Keep the two Casa containers under their shared ceiling and exclude Apple guests from learning.

Replay predictions against later attempts without using future samples. Compare fixed and learned sizing on paired workloads with identical cache conditions. Require higher successful throughput or lower committed GiB-minutes per successful job, no worse p95 queue and end-to-end times, no increased failure rate and all local workload and safety gates below. Require operator approval to enable automatic selection. On regression disable selection and restore safe fixed sizing for future demand while preserving exhaustion exclusions.

### Start without history

For enrolled general Linux jobs, check verified included hosted capacity first. Without 20 fresh comparable successes, keep the approved compatible local baseline. Start Studio trials from today's 5 GiB where safe. Never assume an unknown job fits that size or Casa's shared pool. If compatibility, safety or capacity is unproven, wait and report the reason. Infrequent jobs may stay on the baseline indefinitely. Hosted runs lacking equivalent telemetry do not advance the count. Changes to dependencies, images or hardware invalidate comparability. Recheck safety exclusions independently of the measurement key.

### Bound learning storage and protect exclusions

Prefer one local SQLite file per stable owner ID on the VPS persistent volume. Leave existing state files untouched. Use one writer per owner, private permissions and indexed, bounded reads of one profile at a time. Compare a Go driver supporting CGO_ENABLED=0 against the existing atomic file helper before adoption. Verify Linux and Darwin on amd64 and arm64 plus the static nonroot container. Measure latency, resident memory, binary growth and disk usage at the limits. If build or storage gates fail, keep learning disabled and review the file alternative.

In one transaction deduplicate the attempt, retain the latest 20 by completion time with a stable ID tie-break and enforce 2,000 profiles per owner. Replays never refresh age or count twice. Expire samples at 90 days and remove inactive profiles after 90 days without a new observation. Ignore expired evidence on reads. Clean daily and before hitting either cap. Purge verified deleted or transferred scopes, never infer deletion from a failed inventory. Evict least recently observed profiles first. Reject late events that could repopulate invalidated history.

Verify a 32 MiB main database ceiling per owner on every connection using SQLite page size and max_page_count, including indexes. Reuse freed pages. Bound transaction size, temporary files, journals and migration copies within a separately enforced per-owner disk quota outside the controller's critical state. Measure peak usage including crash recovery and reserve room for rollback before writes. Do not rely on journal_size_limit to cap an active transaction. Avoid unbounded backups, retries or read caches. If cleanup cannot fit a write, stop collecting and report the cause. On corrupt, unreadable or incompatible history disable predictions and use only a verified safe baseline. Rebuild disposable history from new observations. Never import unverified predictions from a backup.

Keep a separate bounded, versioned safety record per owner using durable atomic replacement. Limit it to 2,000 workload exclusions with bounded keys and a reserved owner-wide stop flag. Key exclusions independently of disposable profile versions. Never age them out. Require explicit first initialization and verify continuity before admitting local work after restart or restore. Record confirmed memory failures independently even when the learning database is full. If a failure cannot be recorded, withdraw affected idle listeners and pending registrations, stop new affected starts immediately, broaden to the owner if scope is uncertain and alert. Require reconciliation of outstanding attempts and proof of current safety state before reopening. Missing, stale, full or corrupt safety state must never look like a new installation. Preserve accepted jobs and eligible hosted routes. Shadow tests use isolated copies and never mutate live safety state.

### Drain, stop and restore

Proposed trial timings are five-second samples, expiry at 15 seconds and a 30-second control lease renewed every ten seconds. Reduce admission immediately on pressure. Close all new Studio admissions on exclusive local demand. Allow normal cold starts from a fresh healthy history. After pressure, require three continuous healthy minutes below lower thresholds, then add one slot per recovery window. Start only with verified demand. Withdraw unused listeners and stop idle Studio guests after a proposed 60 seconds, immediately on pressure. A completed one-job guest must be cleaned before reuse. An Apple clone is always discarded after verified shutdown. Retain no permanent warm floor.

Use outbound authenticated private control, bound to host identity, boot session and monotonic sequence. Reject replay, excess scope, stale sessions and competing writers. Keep broker credentials, management sockets, personal files and signing keys outside guests. Permit only fixed supervised units and named guests. Block LAN, host and management access from jobs. No arbitrary commands. Retain an independent local watchdog. A missing lease prevents new assignments. Never stop an accepted job. On withdrawal reconcile listener exit, worker state and remote assignment. Quarantine uncertain slots, retain their full charge and alert. Require confirmed shutdown and memory return before releasing the charge. An authenticated local AI or render launcher can request an exclusive drain and wait for this receipt before loading a model or starting a render. Unannounced rapid growth can still outpace a drain.

Replace unconditional VM boot with supervisor startup only during approved activation. Reconcile real guests before admission after boot, sleep or controller failure. Disable old competing supervisors. Keep recovery independent of desktop login where supported and document FileVault and macOS session dependencies.

## Risks / Trade-offs

- Hosted-first saves local work but an incident can delay hosted jobs. Use verified health and existing recovery rules. A new variable cannot rescue an assigned job.
- The native client is in preview. Pin and test its interface before adoption. Kubernetes would still need local admission for native Mac workloads.
- Infrastructure and personal jobs can compete on Casa. Measure service and queue latency. Never promise strict priority after assignment.

## Migration Plan

Require approval for live trials, preserve billing blocks from the first test and rehearse rollback at each milestone. Keep hosted policy unchanged through milestone 2. Run fixture tests before isolated live canaries.

1. **Native feasibility.** Replay recorded fixtures. Shadow both owners with isolated state and no writes, notifications, registrations or lifecycle actions. Capture baseline routes, idle VM time, starts, queue age, throughput, memory returned and billed minutes. Record the comparison and selected path per pool. Rehearse switching back without duplicate authority.
2. **Dynamic capacity.** Use verified fixed Linux sizes without learning or SQLite. Enable one standard Studio guest, then three, then both Casa slots. Compare at least five paired five-job batches of workloads verified to fit either host at full concurrency against v0.15 with equivalent caches and hosted tiers exhausted. Require five overlapping jobs in each healthy batch, higher median successful jobs per hour and no worse p95 queue time. Measure cold starts separately. Test cross-owner fairness and isolation before onboarding personal jobs. Compare 20 paired runs per AI and render workload to CI disabled. Include drain wait. Require at most 5% worse p95 time, Casa service and infrastructure queue p95 within 5% of baseline, no OOM, persistent swap growth, interrupted jobs or paid minutes. Verify zero guests after idle cleanup. Measure actual energy if claiming electricity savings. Roll back to prior supervision after safe drain.
3. **Cost optimization.** Trial hosted-first for one trusted private Linux scope with billing blocks verified. Test exhausted allowances, partial reads, month rollover and a hosted incident. Require explicit approval for live changes. Verify hosted outage recovery separately from host pressure. Restore prior verified variables on failure.
4. **Resource optimization.** Compare bounded SQLite learning with fixed sizing under the gates above. Test trustworthy class matching before enabling smaller profiles. Trial any third Casa slot separately against two within the same ceiling. Compare successful throughput and p95 completion time on identical eligible workloads against standard Studio Linux where compatible and two Casa slots respectively. Require measured benefit and milestone 2 workload protections. Roll back to safe fixed sizes, preserving exclusions.
5. **Apple workloads.** Trial one 10 GiB then 8 GiB guest plus overhead against the 12 GiB baseline. Verify trusted images, unsigned builds, simulator tests, denied network paths, Linux coexistence and clean second clones. Compare successful throughput and p95 completion time on identical eligible workloads. Require measured benefit and milestone 2 workload protections. Five-job overlap applies only to shared Linux bursts. On failure drain and disable Apple admission independently.

**Shared rollback procedure.** Roll back by freezing new enrollment, restoring verified prior variables with the same owner writer, serving already queued labels safely until clear, then draining affected guests and restoring prior supervision only where the milestone changed it. Preserve pauses, recovery records and billing blocks. Escalate stranded jobs without cancelling them.
