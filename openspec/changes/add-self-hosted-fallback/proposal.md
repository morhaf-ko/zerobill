## Why

ZeroBill supports one self-hosted pool, which it always prefers. A second, smaller
machine cannot take over when that pool is down and the free hosted minutes are used
up, so jobs queue on `zerobill-wait` although a runner is free.

## What changes

- Add an optional fallback pool, tried after the primary pool and the hosted tiers.
- Keep the fallback selected while a runner is online, whatever the queue age, and
  through the short gaps between one-job runners.
- Leave guarded recovery unchanged: it never moves queued runs onto the fallback.

## Capabilities

### New capabilities

- `self-hosted-fallback` covers the order, availability and recovery boundary.

## Impact

`internal/policy` gains the last-resort rule, `internal/collect` reads each pool by its
own label and prefix, and two optional settings are added. Existing configs behave as before.
