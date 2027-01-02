# Proposal

## Why

ZeroBill should use the free hosted minutes, then the operator's own machine, and never cost money. The plan for that machine grew rules that cost more than the problem they prevent: a 5% time limit on AI work, paired trials for each workload, and separate gates for two and three slots. Meanwhile an owner without an online runner has nothing left once the free minutes are spent.

The released router already covers the order. With `self_hosted_fallback_label` and no `self_hosted_label`, `CI_RUNNER` uses both free allowances first and the operator's runner last. GitHub's ordinary runner can serve that label.

## What Changes

- Use one ordinary GitHub runner in one isolated VM of fixed size on the Mac. The size is the limit: CI can never take more than that, so AI work does not wait for it.
- Drop the 5% limit, the paired trials, the planned and unexpected request split, the usage freeze and the finished pilot's rules.
- Close the two-slot and three-slot change without a result. One runner stays the limit until queues show a need.
- Add no feature to the on-demand controller and host agent. Remove them in a later change if the ordinary runner works for a week.
- Archive `fallback-only-repositories`, whose tasks are done.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `self-hosted-fallback`: one fixed-size local runner as the last choice.
- `runner-admission`: removes four qualification and measurement rules.
- `compatible-job-routing`: removes the finished pilot and the regression limit.

## Impact

No Go code changes. The VM, the runner registration and the router setting are live steps, and each needs the operator's approval.
