# Proposal

## Why

An online runner can be busy, and a quiet Linux guest can hide growing AI or render demand on its Mac host. Two GitHub owners could each see the same spare memory and allocate it twice. Studio is the only local CI host in this rollout.

The supporting code exists and one private Linux job path works on one slot. What is missing is a finished pilot: a measured baseline, a passing concurrency comparison and verified local priority.

## What Changes

- Finish one private Linux pilot on Studio with one scheduler and one test repository.
- Keep verified polling, zero standby VMs and free hosted fallback. Keep existing routes and spending blocks.
- Keep one slot as the baseline. Start up to three disposable guests only on verified demand, and only after each step passes.
- Keep private personal and organization scopes separate, and keep public Linux CI on GitHub-hosted `ubuntu-latest` outside controller management.
- Give AI and 3D work priority and return to zero guests on drain.

## Milestones

1. **One-slot baseline.** Update Studio to the current build and record two full checks from queue to cleanup.
2. **Two slots.** Accept only with overlapping jobs and a faster pair than one slot.
3. **Local priority.** Verify AI and render work stays within the 5% limits and drains return memory.
4. **Three slots and decision.** Test three only after two pass, then record go or no-go.

## Backlog

None of these is an active task or a requirement of this change. Each needs its own proposal. Earlier wording is in this change at commit `df95214`.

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

Remaining work is host and controller operation, measurement and fixes for one measured bottleneck at a time. Live steps need operator approval. This proposal changes no live routing or credentials.
