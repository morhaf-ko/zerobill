# Design

## Context

The [one-slot design](../archive/2027-01-02-add-resource-aware-runner-routing/design.md) owns the architecture, routing, budget, drain and rollback rules. They apply here unchanged. This document adds only what two and three slots need.

## Goals / Non-Goals

Decide with live evidence whether Studio can run two, then three, disposable one-job guests faster than one, without weakening any safety, billing or local-priority rule. No new component, feature, workload, repository or paid capacity.

## Preconditions for the next window

1. The one-slot change records go at [R8](../archive/2027-01-02-add-resource-aware-runner-routing/tasks.md#r8-one-slot-go-or-no-go).
2. R2 has had three windows without a passing comparison ([records](tasks.md#r2-two-slot-comparison)). Reconsider the architecture first: decide whether the [conservative budget](../../../docs/studio-attribution.md#capacity-cost) can admit a second guest on this host at all. Record the decision and the relevant input that changes. Never repeat a window unchanged. Never remove a budget term without proof of what it charges.
3. A new live approval. The [earlier one](../archive/2027-01-02-add-resource-aware-runner-routing/design.md#closed-live-approval) is closed. A request keeps its limits: no new credentials, paid jobs or route changes, stop on pressure or uncertain cleanup, and a new approval for anything else.

The request also settles how many local-priority trials a higher count needs ([open question](#open-questions)).

A code fix that the reconsideration calls for needs its own agreed task first.

## Two-slot comparison

Use the same application commit, two identical read-only full checks on a temporary branch, clean caches and 4 GiB per guest. Run them first on one 2-vCPU slot, then on two 1-vCPU slots. Use the same host, background services, network policy and spending blocks. Verify the workflow hashes on the host and controller before dispatch. Start only with no active AI or render workload, normal pressure and enough measured capacity. Record the time from dispatch to the last completion, each job's queue time, guest startup, start, finish and actual runner, the overlap of the two job intervals and the time to zero guests and registrations. Compare the setups as a whole. A single pair can show overlap but cannot establish a sustained throughput gain.

Two slots pass only if both jobs succeed once, their intervals overlap, the pair finishes sooner than on one slot and cleanup is verified. An earlier sequential sleep test, an interrupted Node pair and later runs without overlap do not qualify. If local demand returns, record the interruption, drain safely and exclude the run.

## Three-slot bursts

Test three slots only after two pass, with at least five paired five-job batches against v0.15 with equivalent caches and hosted tiers exhausted. Require three overlapping jobs in each healthy batch, two queued jobs that finish as slots return, all five finishing once, higher median successful jobs per hour and no worse p95 queue time. Measure cold starts separately. With hosted allowances exhausted and three healthy slots, the first three of five compatible jobs can overlap. The remaining two wait on the same label until slots return. The controller cannot guarantee a fourth job runs on a particular host.

## Rollout and rollback

Run fixture tests before live steps and preserve billing blocks throughout. A failed R2 restores one slot. A failed R7 restores the last count accepted for use beside local work. Otherwise follow the [one-slot rollback](../archive/2027-01-02-add-resource-aware-runner-routing/design.md#rollout-and-rollback).

## Risks / Trade-offs

- The second slot may never fit beside local work. One slot then remains the result.
- A high runner count can make builds slower.

## Open Questions

- [R6](../archive/2027-01-02-add-resource-aware-runner-routing/tasks.md#one-slot-qualification) measures local priority at one slot. How many paired AI and render trials must repeat at two and three slots? Settle this in the first live approval request. Until then a higher count is not accepted for use beside local work.
