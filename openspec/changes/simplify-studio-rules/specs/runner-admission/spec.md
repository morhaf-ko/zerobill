## REMOVED Requirements

### Requirement: Decide one slot before any scale-up

**Reason**: The go decision is recorded and the on-demand pool will not grow.
**Migration**: None. Ordinary runners of a fixed size replace the on-demand pool.

### Requirement: Require a usage shortfall before more runner work

**Reason**: The comparison is complete and shows a shortfall.
**Migration**: None.

### Requirement: Separate planned and unexpected AI requests

**Reason**: AI work does not wait for fixed-size local runners, so the two kinds need no separate rules.
**Migration**: The on-demand pool keeps its drain and receipt behaviour under "Reclaim guests safely" until it is removed.

### Requirement: Measure planned and unexpected requests separately

**Reason**: The 5% limit rests on the slowest of 10 runs and protects nothing the operator notices.
**Migration**: The operator judges recorded times instead.
