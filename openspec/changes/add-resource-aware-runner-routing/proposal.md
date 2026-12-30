# Proposal

## Why

Five compatible jobs can queue behind three Studio runners while two Casa runners sit idle. Keeping all three Lima guests up also commits up to 15 GiB that local AI and 3D work may need.

## What Changes

- Let operators opt compatible private jobs into one shared label. GitHub assigns work across admitted runners on either host. Keep infrastructure on Casa alone.
- Lend Studio memory in 5 GiB increments with no minimum. Drain jobs and stop guests when local work needs memory. Limit Casa to two general jobs within one 5 GiB budget.
- Compare decisions in shadow mode before enabling control. Require better throughput, protected local workloads and zero paid minutes before expanding the trial.

## Capabilities

### New Capabilities

- `runner-admission` controls how many runners each host can safely offer and when it must return resources.
- `compatible-job-routing` defines which jobs may share those runners and how the controller handles overflow.

### Modified Capabilities

None. The existing last-resort provider and polling contracts still govern their routes. The shared label requires explicit enrollment.

## Impact

A future implementation touches configuration, collection, pure policy, route verification, recovery and status. Hosts need a scoped local agent and changes to runner startup. This proposal changes no runtime defaults, workflows, credentials or deployments.
