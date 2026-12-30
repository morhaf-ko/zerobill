# Milestone 1 decision

Keep existing routing. Neither candidate has passed live qualification. Use polling as the offline reference and test the native listener only in an isolated pool after separate approval. No new controller loop, registration, guest or provider write runs in this evaluation.

## Reproduce the offline comparison

Run from the repository root with the modules already cached.

```sh
GOPROXY=off go test -count=1 -race -v ./internal/collect ./internal/policy -run 'ColdDemand|Shadow|ProjectBurst|ScopeReady|CutoverAndRollback|ActiveJobsRevalidated'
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

ProjectBurst receives compatible requests ordered oldest first, up to two owners, and a single snapshot of free slots. Reserve compatible infrastructure first, alternate owners and skip blocked work. Use the last general owner and all outstanding claims from the previous observation. For native demand calculate one shortfall across the entire pool using ShadowStarts before distributing capacity. Never add native and polling demand. The projection neither creates durable claims nor predicts GitHub placement.

## Qualification and rollback

1. Obtain separate operator approval. Use disposable isolated scope and verify spending blocks, credentials, billing separation and host isolation. Stop on uncertainty. Keep production routes unchanged.
2. Collect idle and loaded snapshots for matched workloads. Record UTC time, pressure, CPU headroom, committed and resident MiB, swap change, service latency, starts, idle CPU time and API calls. Compare identical bursts and idle intervals per owner, alternating order with equivalent caches. Measure from queued to actual started timestamps. Report nearest-rank p95 and all stranded attempts separately.
3. Exercise zero guests with positive capacity, zero advertised capacity, restored capacity, cancelled work, partial acquisition, outages and reconnects. Require no lost jobs, duplicate starts, unauthorized work or paid minutes. Require no worse p95 and either faster starts or fewer requests. Leave unqualified scopes unchanged.
4. Freeze new starts, reconcile assignments and pending claims, drain safely and verify the previous scheduler is fenced. Require verified authority and spending blocks and zero uncertain or outstanding work before switching in either direction. A network timeout cannot prove fencing. Rehearse restoring the previous owner writer and route without changing a queued job's label. The fixture checks the decision gate only. Real cutover remains pending.
