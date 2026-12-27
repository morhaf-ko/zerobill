## Why

ZeroBill supports one self-hosted pool, which it always prefers. A second, smaller
machine cannot take over when that pool is down and the free hosted minutes are used
up, so jobs queue on `zerobill-wait` although a runner is free.

## What changes

- Add an optional fallback pool, tried after the primary pool and the hosted tiers.
- Keep the fallback selected while a runner is online, whatever the queue age, and
  through the short gaps between one-job runners.
- Queue jobs on the fallback label, not `zerobill-wait`, when nothing is usable.
- Let guarded recovery move queued runs onto the fallback when their own pool has no
  runner, and never drop a run it has cancelled.
- Skip a run whose jobs GitHub cannot list instead of blocking every route.

## Capabilities

### New capabilities

- `self-hosted-fallback` covers the order, availability and recovery boundary.

## Impact

`internal/policy` gains the last-resort rule, `internal/collect` reads each pool by its
own label and prefix, and two optional settings are added. Existing configs behave as before.
