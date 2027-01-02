# Proposal

## Why

The operator wants jobs to run on their own Mac first, spill over to free hosted minutes when the Mac is full, and queue on the Mac when those minutes are spent. Slower is acceptable. Stuck or paid is not.

The plan for the Mac grew a custom controller, a 5% time limit on AI work and separate gates for two and three slots. None of it is needed for that outcome. The released router and GitHub's ordinary runner already provide it.

## What Changes

- Run three ordinary GitHub runners on the Mac, each in its own isolated VM of fixed size, always on.
- Give each runner two labels. The router uses one as `self_hosted_label`, its first choice, and the other as `self_hosted_fallback_label`, its last.
- Let AI work start without waiting for CI. The AI launcher keeps its one-job-at-a-time lock and loses its CI drain.
- Stop the on-demand controller, the host agent and the second router on the Mac. Propose deleting their code after a good week.
- Drop the 5% limit, the paired trials, the planned and unexpected request split, the usage freeze and the finished pilot's rules.
- Close the on-demand two-slot and three-slot change without a result, and archive `fallback-only-repositories`, whose tasks are done.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `self-hosted-fallback`: one set of runners can be both first choice and last resort, within a fixed size.
- `runner-admission`: removes four qualification and measurement rules.
- `compatible-job-routing`: removes the finished pilot and the regression limit.

## Impact

No Go code changes. The VMs, runner registrations, AI launcher, stopped services and router settings are live steps, and each needs the operator's approval.
