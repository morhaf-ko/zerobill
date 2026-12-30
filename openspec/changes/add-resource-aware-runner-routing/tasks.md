# Tasks

## 1. Observe capacity

- [ ] 1.1 Define opt-in configuration and document it in the reference and example. Test default parity, route conflicts, label collisions and missing calibration.
- [ ] 1.2 Collect bounded host snapshots and document units and freshness. Replay macOS and Linux fixtures for swap, CPU, pressure, growth, Casa service degradation and missing samples.
- [ ] 1.3 Add pure capacity decisions with supplied timestamps. Test 0/5/10/15 GiB boundaries, partially resident guests, concurrent starts, drains, exclusive demand and hysteresis.
- [ ] 1.4 Document and implement isolated shadow status. Verify a recorded burst shows proposed slots and reasons with zero mutations, notifications or control requests.

## 2. Control admission

- [ ] 2.1 Document the trust boundary and enforce authenticated leases. Test replay, wrong host, competing controllers, expiry, watchdog loss and denied access from jobs.
- [ ] 2.2 Integrate one-job registration and withdrawal. Simulate assignment during drain and prove the job finishes exactly once before listener replacement.
- [ ] 2.3 Reconcile named guests and runner services. Test startup conflicts, sleep, machine replacement, failed stops and confirmed memory release with a fake supervisor. Document safe startup and rollback.
- [ ] 2.4 Enforce Casa's aggregate limit. Test infrastructure contention and prove a third slot defaults off and rejects general jobs even during an approved lightweight trial.

## 3. Route compatible jobs

- [ ] 3.1 Join host and GitHub observations by slot. Test competing repository registrations across restart and drain, duplicate labels, stale hosts, access restrictions, pauses and scoped discovery with recorded responses.
- [ ] 3.2 Extend policy, status and verified writes. Replay five simultaneous jobs and a sixth after polling. Check free overflow, reserves, holds, hard limits, failed reads and existing repository overrides.
- [ ] 3.3 Test recovery through restart with queued labels, busy guests, offline grace, guarded pull requests and pending cancellations. Verify no pressure-driven cancellation. Document the queue limits in the routing reference.

## 4. Verify the rollout

- [ ] 4.1 Run Go vet and race tests across all packages. Add the paired trial and rollback procedure to the testing guide and rehearse it against fixtures.
- [ ] 4.2 With operator approval, record shadow baselines, calibrate thresholds and verify the design's five-job and AI, render and Casa gates in a private canary. Record overlap, queue times, throughput, memory returned and billed minutes.
- [ ] 4.3 Rehearse rollback and verify prior variables, pending jobs and single-controller ownership. Keep the third Casa slot disabled unless a separate two-versus-three trial passes and the operator opts in.
