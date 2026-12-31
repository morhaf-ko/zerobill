# Milestone 1 decision

Keep existing production routing for both scopes. For milestone 2, keep verified polling in the disabled pilot. The [lifecycle review](native-lifecycle.md#decision) supersedes the timing trial's recommendation to repeat the native comparison. GitHub's v0.5.0 listener was faster in these batches, but its session cannot return an acquired job or reconstruct individual assignments on reconnect. A faster start cannot resolve either gap.

Revisit the native listener when those capabilities can be verified. First repeat the comparison on dedicated slots under normal service. GitHub reported [runner startup delays](https://www.githubstatus.com/incidents/7tc25rmr251l) during measurement and one local cleanup interrupted provisioning. The separate [SDK withdrawal experiment](sdk-withdrawal.md) does not switch schedulers or authorize activation.

## Two installation trials on 2026-12-30 UTC

Each owner ran two paired five-job bursts per path. The trials used the same job, hardware and timing definitions as the earlier paired repeat below. We reversed the CPU and daemon assignments between owners. All 40 jobs succeeded on attempt one with 40 distinct disposable runners. Neither the personal nor organization trial used hosted runners. We verified zero spending blocks before dispatch.

| Scope and batch | Median wait, native / polling | Nearest-rank p95, native / polling | Finish, native / polling | Approximate controller calls, native / polling |
| --- | ---: | ---: | ---: | ---: |
| Personal 1 | 42 / 58 s | 74 / 97 s | 82 / 107 s | 29 / 24 |
| Personal 2, interrupted | 50 / 139 s | 81 / 175 s | 89 / 183 s | 30 / incomplete |
| Organization 1 | 55 / 54 s | 88 / 92 s | 96 / 100 s | 29 / 24 |
| Organization 2 | 41 / 58 s | 75 / 97 s | 84 / 106 s | 30 / 24 |

Each row has only five starts per path, so p95 is the slowest start. Across both organization batches the median was 48 / 56 seconds and p95 was 88 / 97 seconds. Compare only the first personal batch for speed. The second included a recovery and a polling counter reset. A normal runner exited and its cleanup killed a trial container on the same rootless daemon (exit 137, zero cgroup OOM kills). After verifying that the container was gone and registration offline and idle, we removed that registration and resumed polling on the other daemon with the same label. All five queued polling jobs finished without resubmission. Never share a daemon with a service that cleans all containers. Require an exclusive drained slot or a dedicated service before repeating this trial.

Each path began with zero guests. In the first 21 idle seconds per owner, polling recorded six repository reads, including its initial scan. Native held one long poll open after setup. These counts exclude runner traffic, the separate observer and dispatch. Timing samples use different API families and cannot be converted directly to quota or cost savings.

After draining each timing pool, a separate empty scale set advertised one slot, then zero, closed its session, reconnected at zero and restored one. Both installations returned HTTP 202 on every 50-second idle request. Four idle reads took about 200 seconds per owner with no guest starts. We verified zero assignments, registrations and running jobs and removed both sets. Both temporary branches were removed with unchanged default branch heads. Each app installation and its local signing key remain available to the operator.

The live idle drill verifies the capacity header and session lifecycle. It cannot prove withdrawal of a previously accepted assignment. The SDK fixture below reproduces that race and simulated outages. Preserve accepted work and check local capacity again before starting a guest. An unplanned host interruption required intervention in this trial. The feasibility decision is to keep the current deployment and withhold promotion.

## Owner separation in the isolated trial

Two private GitHub Apps each used a separate signing key and one installation restricted to a single private repository. Each installation token listed exactly the expected private repository ID. The tokens had Actions and metadata read and repository administration write for runner registration. Both returned 404 for the other repository’s runners and 403 for their own repository contents. Separate core API reset windows and remaining counters were visible on the runner responses. A cached rate-limit summary alone did not reliably reflect individual calls.

Only the operator’s existing login dispatched the fixed temporary workflow and removed its branch. The native client obtained installation credentials with NewClientWithGitHubApp. Polling used an independent installation token for its owner. No app needed workflow or contents writes. The signed-in deployment controller still validates a user at /user. Do not substitute installation tokens for its login. These tests cover runner discovery and registration only.

Keep one writer lock and separate private working directories per owner. Use separate XDG_STATE_HOME roots for controller state, including recovery journals, and distinct notification destinations. The trial disabled external notifications and hosted allowance claims. The controller fixture checks that a failed read leaves the other owner’s variable and notification path independent. ScopeReady rejects repeated owner, quota, billing, credential, state, journal or destination identities before shadow admission. It assumes verified canonical identities. The trial does not enable a second production writer or implement cross-host leases.

## Paired repeat on 2026-12-30 UTC

Four private repository pushes each queued five shell jobs per path together. Each path had one slot with zero warm guests. Both used disposable ARM64 runners from the same cached image (2.339.1), separate rootless daemons on one host and one CPU each. We swapped slots halfway through. Jobs performed a small checksum and a one-second wait without checkout, secrets or hosted fallback. All 40 measured jobs succeeded on their original attempt.

| Path | Median wait | Nearest-rank p95 wait | Seconds to finish each five-job burst | Approximate controller requests per burst |
| --- | ---: | ---: | --- | --- |
| Native | 35 s | 65 s | 74, 72, 74, 71 | 30, 30, 31, 30 |
| Polling | 49 s | 85 s | 91, 106, 88, 92 | 22, 24, 22, 24 |

Wait is GitHub started_at minus created_at per job. Finish is the final completion for that path measured from the first job creation in the pair. Each path has 20 observations clustered into four bursts. The native listener stayed connected with a ceiling of one before dispatch and used the SDK timeout. Polling scanned queued and active runs every ten seconds when free and waited for each guest to exit. It filtered the trial branch before reading jobs. Neither path ran the deployed controller. Request deltas use callback and poll samples near burst boundaries, include discovery and provisioning, and exclude runner, dispatch, monitoring and cleanup traffic. Acknowledgements can cross boundaries. These totals do not establish equivalent rate-limit costs.

We excluded ten setup jobs across two runs. A native harness race delayed an assignment during guest shutdown. We reconnected, serialized guest handoff and rechecked capacity before starting the measured bursts. All setup jobs eventually succeeded. GitHub was [investigating an assignment incident](https://www.githubstatus.com/incidents/7tc25rmr251l) during this repeat. Recheck under normal service with matched idle intervals and each independently authorized scope. Do not infer production reliability from these short bursts.

The listener closed with no outstanding work. We removed the disposable scale set and branch, verified zero repository registrations and trial containers, and verified the enforced zero spending limit and both existing runner services. Production routing stayed unchanged.

### Scope and host evidence

The private organization inventory covered 14 repositories, 38 workflows, 70 direct job definitions (67 using CI_RUNNER), 16 reusable calls and 23 input bindings. The personal inventory covered nine private repositories, nine workflows, 12 direct Ubuntu jobs and two reusable calls. Review pull request triggers, service containers, platform constraints, fixed labels and reusable consumers at a trusted revision before enabling each route. Treat unverified combinations as ineligible. The three remaining organization jobs take a runner input. Seven personal jobs pin ubuntu-24.04 and five use ubuntu-latest. The organization budget API and the signed-in personal billing page each confirmed an enforced zero Actions spending limit on 2026-12-30. These observations expire before a new trial. Verify each again. Other providers remain ineligible without independent entitlement and spending evidence. Neither owner gained a route. The first trial used a single credential. The follow-up below tested the two installations independently.

On 2026-12-30 UTC, two-second samples of the shared Linux CI slice showed 1,720 MiB and 0.001 average cores at 23:06:04–18 before dispatch. During the first burst at 23:06:24–23:07:45, usage ranged from 1,720 to 1,910 MiB, averaged 0.476 cores and swap declined by 0.61 MiB. These numbers include background services. They cannot size builds or individual guests.

Local service HTTP p95 on the Linux host was 3.178 ms at idle (30 samples) and 4.542 ms during the trial (75). On the separate Mac, a low-priority single-core checksum from 23:08:56 to 23:09:09 UTC left swap at zero. Local HTTP p95 was 6.018 ms before and 1.897 ms during that short load. All probes returned 200. This noisy baseline cannot predict AI pressure or justify a concurrency increase.

## Initial restricted live trial

A private organization repository ran six sequential ARM64 shell jobs on one host. The disposable runner containers used an existing rootless daemon with a shared memory ceiling and one CPU affinity. No checkout, Docker socket, host mounts, hosted fallback or deployment steps. The operator verified an enforced zero Actions spending limit before and after the trial. A short-lived harness used the v0.5.0 session APIs and GitHub's repository JIT API. These observations measure the harness, not a deployed ZeroBill loop.

| Order | Path | Seconds from job creation to start | Interpretation |
| --- | --- | ---: | --- |
| 1 | Native | 33 | Deliberate zero capacity interval, then a new session at one |
| 2 | Polling | 26 | Setup with a corrected empty runner ID check |
| 3 | Native | 9 | Successful cold start |
| 4 | Polling | 22 | Initial lookup failed and required a fresh read |
| 5 | Polling | 10 | Successful cold start |
| 6 | Native then polling | 193 | Native acquisition did not complete within the test window. Polling recovered the original job. |

All six finished on the original attempt. The 193 seconds included manual recovery. It is not a native start time. Three observations per path, including interventions, cannot establish comparative p95 or reliability.

The harness triggered the job before opening the native session and closed the session between jobs. It capped individual reads at 15 seconds initially and 55 seconds on reconnect. The [v0.5.0 client](https://github.com/actions/scaleset/blob/v0.5.0/http_client.go) permits two minutes per attempt. Polling knew the test branch and revision and began shortly after dispatch. It did not scan the normal repository inventory on a production cadence. These differences and the [GitHub assignment incident](https://www.githubstatus.com/incidents/7tc25rmr251l) leave the stall unexplained.

For a valid comparison, keep the native listener connected before dispatch with positive advertised capacity and zero guests. Use the SDK timeout and normal polling loop with independent job arrival times. Separate reconnect drills from steady-state measurements and report timeouts alongside successful starts. The clean native start made eight instrumented SDK requests including setup and teardown. The clean polling start needed two discovery reads and one JIT request. Neither count includes runner traffic. Steady-state API and idle cost remain unmeasured.

During the clean native run, two-second samples of the shared CI slice rose from about 1,705 to 1,798 MiB. No new OOM kills occurred. This is aggregate usage, not a job memory estimate. The rootless daemon did not enforce an individual memory limit. Do not use this sample to calibrate concurrent workloads.

### Recovery checkpoint

The final job remained queued across a session reconnect. The harness closed the session, verified zero assigned, running and registered workers, deleted only the disposable scale set and confirmed absence before offering a single ordinary JIT runner with the unchanged label. The job started on that runner without a rerun. The controller never had two writers for the trial label. This exercises an unassigned queue only. Never transfer an accepted or uncertain assignment this way.

The trial branch and registrations were removed and production routes stayed unchanged. Retain the workflow history for audit. Before expanding, verify independent owner credentials and budgets, obtain comparable loaded and idle host baselines and repeat paired trials outside an incident. Keep live qualification open for scopes without verified spending blocks.

## Reproduce the offline comparison

Run from the repository root with the modules already cached.

```sh
GOPROXY=off go test -count=1 -race -v ./cmd/zerobill ./internal/github ./internal/discover ./internal/collect ./internal/policy -run 'OwnerIsolation|InventoryRejects|RefreshExcludes|NativeBurst|PollingClaims|ColdDemand|Shadow|ProjectBurst|ScopeReady|CutoverAndRollback|ActiveJobsRevalidated'
(cd internal/collect/testdata/scaleset && GOPROXY=off go test -count=1 -mod=readonly -race -v .)
```

The second command is separate because Go skips testdata during ./... discovery. Its isolated module pins [the listener](https://github.com/actions/scaleset/blob/v0.5.0/listener/listener.go) without changing the shipped binary. The tests use loopback fixtures or an in-memory client. Never use controller preview as this test, since preview can update usage state and send notifications.

| Evidence | Polling | Native listener v0.5.0 |
| --- | --- | --- |
| Cold demand | Zero registrations, unchanged parent, two labels. Four observations yielded 0, 1, 1, 0 pending attempts. | The client passes both 0 and 3 as first limits. Only the server can prove delivery at zero advertised capacity. |
| Requests | Two status pages per repository plus one job page per distinct active run in the single-page fixture. Twelve reads over four observations. | Four simulated message reads including two forced disconnects and one acknowledgement call. Session setup, authentication and acquisition are excluded. |
| Restart and pressure | Assigned, stale and cancelled jobs are excluded. Polls do not depend on events. | A ceiling cut during a poll took effect on the next request. The earlier reply still reached the callback. A new session supplied initial statistics again. |
| Queue-to-start p95 and idle cost | Unmeasured | Unmeasured |

These traces have different workloads. Do not rank providers by the fixture request counts. The listener acknowledges a successful callback even when it acquires nothing. A real adapter needs explicit acquisition, scope and capacity checks immediately before acquisition, idempotent replay, reconciliation after acknowledgement failure and independent checks before starting guests. An empty long poll does not clear assignments. Count running jobs once inside assigned demand.

## Shadow contract

One owner gets one collector, credential, API budget, fresh queue cache per observation, state directory, recovery journal and notification destination. Reject duplicate writers and overlapping authority. Separate billing identities or disable shared claims until coordinated. A failed independent scope cannot change a healthy scope. ScopeEvidence models these conditions using opaque IDs. It does not configure credentials or prove live separation.

Keep legacy defaults. Verify private visibility, stable owner and repository IDs, trusted workflow revision, reusable inputs, architecture, Docker requirements, billing entitlement and hard blocks before enrollment. Invalidate admission on transfer, public visibility, ambiguous identity or mixed requirements. A matching label alone never establishes trust. Never expose a runnable pool to an unverified workflow.

ShadowLimit takes one timestamped snapshot. Exclusive local work wins first. Reject future samples, samples aged 15 seconds or more, pressure, missing calibration, slow services and insufficient memory or CPU in that order. Pressure includes observed swap growth and I/O stalls. Supply headroom after OS reserves with already charged guests added back only for verified residency. Subtract projected demand and full guest commitments once. Include overhead in the requested size. The test service threshold is synthetic. No machine threshold is calibrated here.

For each compatible owner pool, PollingClaims gives the actual assignment precedence over the requested job. An idle listener covers one remaining eligible attempt in queue order. Supply only verified idle listeners and keep uncertain capacity fenced. ProjectBurst receives compatible requests ordered oldest first, up to two owners, and a single snapshot of free slots. Reserve compatible infrastructure first, alternate owners and skip blocked work. Use the last general owner and all outstanding claims from the previous observation. For native demand calculate one shortfall across the entire pool using ShadowStarts before distributing capacity. Never add native and polling demand. The projection neither creates durable claims nor predicts GitHub placement.

## Qualification and rollback

1. Obtain separate operator approval. Use disposable isolated scope and verify spending blocks, credentials, billing separation and host isolation. Stop on uncertainty. Keep production routes unchanged.
2. Collect idle and loaded snapshots for matched workloads. Record UTC time, pressure, CPU headroom, committed and resident MiB, swap change, service latency, starts, idle CPU time and API calls. Compare identical bursts and idle intervals per owner, alternating order with equivalent caches. Measure from queued to actual started timestamps. Report nearest-rank p95 and all stranded attempts separately.
3. Exercise zero guests with positive capacity, zero advertised capacity, restored capacity, cancelled work, partial acquisition, outages and reconnects. Require no lost jobs, duplicate starts, unauthorized work or paid minutes. Require no worse p95 and either faster starts or fewer requests. Leave unqualified scopes unchanged.
4. Freeze new starts, reconcile assignments and pending claims, drain safely and verify the previous scheduler is fenced. Require verified authority and spending blocks and zero uncertain or outstanding work before switching in either direction. A network timeout cannot prove fencing. Rehearse restoring the previous owner writer and route without changing a queued job's label. The offline replay exercises the decision gate in both directions. It simulates ownership changes and never starts a second live scheduler. The live trial above covered an isolated unassigned job only.
