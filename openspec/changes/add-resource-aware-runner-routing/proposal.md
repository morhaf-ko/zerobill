# Proposal

## Why

ZeroBill's value is to keep private CI moving at zero paid spend while protecting Studio for AI work.

Hosted CI alone is the comparison to beat. With a free allowance and a provider-side spending block it already costs nothing and leaves Studio free, but private jobs stop when the allowance runs out. A Studio runner adds value only if that happens, and only if CI there does not slow AI work. The evidence so far is partial and proves no shortfall, so [R9](tasks.md#usage-check-before-more-runner-work) must settle that before any more runner work.

An online runner can be busy, and a quiet Linux guest can hide growing AI or render demand on its Mac host. Two GitHub owners could each see the same spare memory and allocate it twice. Studio is the only local CI host in this rollout.

The supporting code exists, and one private Linux job path, the one-slot baseline and the safety checks, real-guest ones included, have passed on Studio. One slot is still not qualified: the canary is only partly proven, local priority failed and the one-slot decision is no-go. [tasks.md](tasks.md#one-slot-qualification) holds the evidence.

## What Changes

- **Freeze further runner work** until R9 shows that free hosted allowances fall short.
- Treat missing usage data and an exhausted allowance as different states, with a safe response when Studio is also held.
- Keep planned AI requests within the 5% end-to-end limit. Let unexpected ones wait for the running job and record that wait.
- Qualify one disposable Studio Linux runner for one private test repository with one scheduler.
- Start it only on verified demand, with zero standby VMs, and return to zero guests for AI and 3D work.
- Keep verified polling and free hosted fallback. Keep existing routes and spending blocks.
- Keep private personal and organization scopes separate, and keep public Linux CI on GitHub-hosted `ubuntu-latest` outside controller management.
- **Split one-runner qualification from scaling.** Two and three slots move to [qualify-studio-runner-concurrency](../qualify-studio-runner-concurrency/proposal.md), which depends on this change's one-slot go.

## Milestones

1. **One-slot baseline.** Passed on 2027-01-02 (R1), with cleanup (R3).
2. **Safety.** Passed on 2027-01-02: offline, real-guest and 4 GiB against 5 GiB checks (R4).
3. **Canary.** Partial. The one-slot canary and rehearsed restore are not fully verified (R5).
4. **Local priority.** Failed. The target stays: AI and render work within the 5% limits and drains that return memory (R6).
5. **Decision.** No-go for one-slot qualification, so the concurrency change stays closed (R8).
6. **Usage check.** Partial, so open. Three complete billing months per owner against verified free allowances (R9).

## Backlog

None of these is an active task or a requirement of this change. Each needs its own proposal. Concurrency already has one, [linked above](#what-changes). Earlier wording is in this change at commit `df95214`.

- Native scale sets. The offline decision is no-go.
- Warm runners.
- Learned sizing, including other Linux profiles and persistent memory exclusions.
- SQLite history.
- macOS and Apple guests. The disabled profile and its accounting stay.
- Casa changes. Existing modes keep their current behaviour.
- Repository expansion, including the hosted-first canary and a second owner.

No commercial work is planned.

## Capabilities

### New Capabilities

- `runner-admission` bounds one-job listeners, shared resource commitments, guest lifetimes and recovery.
- `compatible-job-routing` defines owner boundaries, free hosted selection, compatible local queues and Apple placement.

### Modified Capabilities

None. The shared label is an opt-in primary pool. Existing fallback, polling and recovery contracts continue to apply. Existing installations retain their routing order until explicitly enrolled.

## Impact

The only active work is the read-only usage check in R9. If it shows a shortfall, the remaining work is host and controller operation, measurement and fixes for one measured bottleneck at a time, all on one slot. Live steps need operator approval. This proposal changes no live routing or credentials.
