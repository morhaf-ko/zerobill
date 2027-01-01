# Proposal

## Why

An online runner can be busy, and a quiet Linux guest can hide growing AI or render demand on its Mac host. Two GitHub owners could each see the same spare memory and allocate it twice. Studio is the only local CI host in this rollout. An unrecognized background VM can block a start even when the Mac has spare memory.

Test GitHub’s Scale Set Client first in one isolated private Linux repository. Keep production unchanged and retain the polling pilot for rollback. Test one warm disposable runner, up to three total, and verified release to zero for heavy local work. Defer five runners, learned sizing, SQLite and Apple expansion.

## What Changes

- Cover private personal and organization repositories without moving ownership. Give each owner independent authority and billing state. Keep public Linux CI on GitHub-hosted `ubuntu-latest` outside controller management.
- Test Studio first and verified free hosted overflow only for new jobs. Check existing routing before building anything. Never move queued jobs or allow paid work.
- Outside the trial, retain existing policy. The deferred hosted-first evaluation would opt compatible private Linux CI into hosted-first routing. Consume confirmed included capacity under enforced spending blocks, then use a shared local label. For the Studio-only rollout, keep Casa retired. Infrastructure uses only verified free hosted capacity and waits when none is available. Preserve existing defaults and restrictions for other installations.
- Require verified demand beyond the single safe trial standby. Zero remains the pilot default. Use one physical budget for both owners, Linux and macOS. Verify Immich and Colima before pausing CI. Budget them separately, give AI and 3D work priority and return to zero on drain.
- Later, learn Studio Linux memory needs from comparable job attempts. Report recommendations first. Enable automatic sizing for future jobs only after a controlled trial beats fixed sizing without harming completion times, reliability or local work.
- Keep the dedicated unsigned Apple trial separate from Linux sizing. Preserve the fixed Apple label with no automatic paid fallback.
- For deferred learning, evaluate one embedded SQLite database per owner on the controller's persistent VPS volume for disposable learning history. Verify bounded storage, performance and static release builds before adopting a driver. Preserve existing controller state and store safety exclusions independently.
- Use a verified baseline for new or infrequent jobs. Reclaim stale measurements automatically without weakening memory protections or interrupting accepted jobs.

## Milestones

Qualify the Studio Linux path first with one private repository and one disposable guest. Concurrency, hosted billing enhancements, learned sizing and Apple builds follow as separate milestones after that path is verified.

1. **Native feasibility.** Compare GitHub's Scale Set Client with existing polling. Choose one scheduler per pool and retain a tested rollback path.
2. **Dynamic capacity.** Deliver on-demand Linux guests and local AI priority with fixed sizes, independent of SQLite and hosted-policy changes.
3. **Cost optimization.** Evaluate verified hosted-first selection separately for eligible private Linux work. Enforce spending protection throughout all five milestones.
4. **Resource optimization.** Trial bounded learning and compatible job classes. Keep fixed sizing available independently.
5. **Apple workloads.** Trial one isolated macOS guest within Studio's shared budget. Keep it disabled until independently approved.

## Capabilities

### New Capabilities

- `runner-admission` bounds one-job listeners, shared resource commitments, guest lifetimes and recovery.
- `compatible-job-routing` defines owner boundaries, free hosted selection, compatible local queues and Apple placement.

### Modified Capabilities

None. The shared label is an opt-in primary pool. Existing fallback, polling and recovery contracts continue to apply. Existing installations retain their routing order until explicitly enrolled.

## Impact

Future work touches owner configuration, discovery, collection, pure policy, verified writes, status, host supervision and operator runbooks. Host provisioning and Apple image preparation require separate approval. This proposal changes no live routing or credentials.
