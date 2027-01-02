# Proposal

## Why

An online runner can be busy, and a quiet Linux guest can hide growing AI or render demand on its Mac host. Two GitHub owners could each see the same spare memory and allocate it twice. Studio is the only local CI host in this rollout.

The supporting code exists, and one private Linux job path and a one-slot baseline have passed on Studio. What is missing is proof that one disposable runner is safe to keep: real-guest isolation, a rehearsed canary and measured local priority.

## What Changes

- Qualify one disposable Studio Linux runner for one private test repository with one scheduler.
- Start it only on verified demand, with zero standby VMs, and return to zero guests for AI and 3D work.
- Keep verified polling and free hosted fallback. Keep existing routes and spending blocks.
- Keep private personal and organization scopes separate, and keep public Linux CI on GitHub-hosted `ubuntu-latest` outside controller management.
- **Split one-runner qualification from scaling.** Two and three slots move to [qualify-studio-runner-concurrency](../qualify-studio-runner-concurrency/proposal.md), which depends on this change's one-slot go.

## Milestones

1. **One-slot baseline.** Passed on 2027-01-02 (R1), with cleanup (R3).
2. **Safety.** Offline checks pass. The real-guest and 4 GiB against 5 GiB checks remain (R4).
3. **Canary.** Verify the one-slot canary and a rehearsed restore (R5).
4. **Local priority.** AI and render work stays within the 5% limits and drains return memory (R6).
5. **Decision.** Record an explicit one-slot go or no-go (R8).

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

Remaining work is host and controller operation, measurement and fixes for one measured bottleneck at a time, all on one slot. Live steps need operator approval. This proposal changes no live routing or credentials.
