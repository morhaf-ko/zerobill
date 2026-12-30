# Design

## Context

In v0.15.0, `policy.Usable` accepts an online primary even when busy until the queue timeout (default 2 minutes). The default check interval is 5 minutes. A configured one-minute poll still cannot change a queued job's label. Keep the polling spec, the pending fallback-only override and pull request recovery safeguards intact.

## Goals / Non-Goals

Use both hosts for compatible bursts. Return Studio memory to local work automatically. GitHub owns assignment. ZeroBill cannot promise a particular host, instant reclamation from busy guests or preemption for infrastructure.

## Decisions

### Pick a label before the burst

Enroll whole private repositories for `CI_RUNNER` only after verifying every consumer supports both architectures, images, tools, network boundaries and hosted overflow. Reject hosted-only or fallback-only overlap and label collisions. Keep mixed workloads on existing routes. Keep discovery, status, writes and recovery on the same scoped route key. Leave bot and hosted-only variables alone.

[GitHub matches idle runners by label and group](https://docs.github.com/en/actions/reference/runners/self-hosted-runners). Give admitted Studio and Casa listeners a common label alongside their respective machine label. Keep group access restricted to trusted repositories. Allow only one pending or live listener per physical slot across all scopes, including restarts and drains. Require verified group access for each workflow. For personal owners, all five listeners must register to the canary repository for the five-job trial. A host pause excludes its slots from shared work too. A shared pause withdraws the common label while preserving eligible machine-only service. Never bypass a pause through an alias.

With three plus two idle, one verified variable lets five simultaneous jobs start. A sixth may wait until a matching listener returns. At the next successful check, intersect fresh agent availability with idle matching GitHub inventory and repository access. With no idle match, offer future jobs the existing paced GitHub or Blacksmith tiers only with complete fresh usage, reserves and operator-confirmed hard spending blocks. Otherwise queue locally. Preserve the 15-minute hosted hold and bypass it on local recovery. Failed required reads still block writes. Old values can persist, so spending blocks must remain in force.

A provider per machine preserves targeting but strands a burst on one label. Keep that option for incompatible jobs. Never infer an outage from saturation or intentional withdrawal. For shared recovery require proof across both hosts, existing queue and offline grace checks, verified replacements, run eligibility and journal safeguards. Ambiguity leaves the run alone.

### Compute total capacity before starting a guest

Use physical memory less current non-guest use, an OS safety margin, overhead for the maximum guest set and projected non-CI growth. Exclude only verified guest charges already included in measured use, never add configured allocations to free memory. For example, 8 GiB net spare with two guests actually using 7 GiB gives a 15 GiB total budget. Two full commitments consume 10 GiB of that budget. Reserve the third before issuing start. Serialize transitions and refresh measurements before each start. Unreliable attribution blocks admission.

Use [macOS pressure](https://support.apple.com/guide/activity-monitor/view-memory-usage-actmntr1004/mac), compression, swap growth, CPU headroom, I/O and a local AI or render demand signal. Project recent positive growth through boot and drain time, taking the larger of that estimate and declared additional demand. Cap slots by sustainable spare CPU divided by tested per-job CPU cost, accounting for existing CI once. On Casa use [Linux PSI](https://docs.kernel.org/accounting/psi.html), cgroup usage, host headroom and interactive and storage latency. Charge running jobs and prospective peaks against the same 5 GiB. Calibrate margins, peaks and warning and critical thresholds from shadow traces before enabling either host. Missing calibration means zero.

Proposed trial timings are 5-second local samples, expiry after 15 seconds, immediate cuts on worsening limits and one addition after each 3 continuous healthy minutes below lower recovery thresholds. Reset the window after a start, pressure or missing sample. Keep eligible guests warm only while safe. Exclusive local work can request zero and wait for confirmed release before allocating memory.

### Keep the host in control of safety

One applied controller per owner issues absolute ceilings over an outbound mutually authenticated private connection. Renew separately from GitHub polling every 10 seconds with a 30-second lease. Bind reports and replies to host identity, boot session and increasing sequence. Reject skew, replay, invalid bounds and stale sessions. A local watchdog closes admissions on agent loss or expiry. Send aggregate counters only. Isolate keys and management sockets from jobs. Allow only fixed runner units and named guests under a dedicated account. No remote shell, general sudo or controller token on hosts.

Use one-job ephemeral listeners with scoped just-in-time registration from a trusted broker outside the job. Do not renew a draining slot. Withdraw idle listeners, confirm listener exit and reconcile local worker and GitHub assignment state before [stopping Lima](https://lima-vm.io/docs/reference/limactl_stop/). Treat racing assignments as busy. Verify stopped state and memory return before crediting capacity. Retry failures with backoff and alert on stuck drains. Disable unconditional guest and listener autostart during activation. Rebuild inventory at boot, after sleep and on agent restart. Persist policy independently of machine identity and require fresh enrollment after hardware replacement.

ARC would add Kubernetes and still miss native macOS demand. GitHub's scale set client leaves provisioning to the operator. Reuse existing runner supervision where it can prove one-job withdrawal. Block activation if assignment races or watchdog failure could interrupt a job or admit another.

## Risks / Trade-offs

- A rapid model load can outpace a drain. Measure time to release and report remaining busy guests. Never force-stop them.
- Shared work can delay infrastructure. Count Casa-only jobs first when estimating remaining capacity and measure infrastructure queue time. GitHub gives no priority guarantee.
- A disconnected host may leave queued jobs behind. Surface their age and alert before GitHub's 24-hour queue limit.

## Migration Plan

1. Replay fixtures and run a read-only shadow comparison across idle, burst, AI and render periods. Use isolated state without webhooks, writes, leases or lifecycle actions. Capture the old labels, startup settings and baseline measurements.
2. With operator approval, canary one trusted scope. Compare at least five paired batches of five identical independent jobs against v0.15 with the same caches and hosted tiers exhausted. Require five overlapping execution intervals across both hosts in each healthy batch, higher median completions per hour and no worse p95 queue time. Include cold starts separately.
3. Repeat fixed inference and render workloads with CI disabled and during bursts. Proposed gate across 20 paired runs per workload is at most 5% worse p95 completion time including drain wait, no OOM, persistent swap growth, interrupted jobs or paid minutes. Verify Casa service p95 latency and infrastructure queue p95 stay within 5% of baseline. Test a third isolated lint-only slot separately against two under the same gates and require higher throughput.
4. On failure freeze expansion, restore and verify prior routes with the same controller, keep safe shared listeners for outstanding labels until queues clear, then drain, stop excess guests and remove shared registrations. Restore prior supervision only after safe handoff. Preserve recovery records, pauses and spending blocks. Escalate stranded jobs to the operator.
