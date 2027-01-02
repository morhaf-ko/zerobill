# Proposal

## Why

The operator wants private CI to run on their own Mac first, spill over to free hosted minutes when the Mac is full, and queue on the Mac when those minutes are spent. Slower is acceptable. Stuck or paid is not. The Mac also runs local AI, so CI must give its memory back when there is no job.

ZeroBill already decides where a job goes. It also grew about 9,600 lines that start and stop runners on the Mac, and that part still runs only one job at a time. An existing tool, [runscaler](https://github.com/ysya/runscaler), starts one clean VM per job with GitHub's own scale-set client and deletes it afterwards.

## Is the problem real

Measured on one month of the operator's recorded jobs:

| Question | Result |
| --- | --- |
| Do the free minutes cover the work? | No. Private organization jobs needed more than three times the free minutes |
| Do idle runners cost memory? | Yes. Two idle VMs on the same Mac held 4.1 GB and 6.2 GB while using 0.9 GB and 2.7 GB |
| Would runners on demand give it back? | In a replay with at most two VMs, no VM existed 77% of the month. Two always-on VMs would hold about 10 GB all month |

Without local runners, private CI stops or costs money before the month ends. That is worth solving. Paying a cheap hosted provider would also solve it for a modest monthly amount, so the solution must stay small: no new custom runner code.

## Does it work

Yes. On 2 January 2027 runscaler passed all eight conditions of one test on the Mac, and the decision is **go**. A job started 12 seconds after it was queued, and its VM and memory were gone afterwards. The design holds the results and what was not tested.

## What Changes

- Keep ZeroBill for routing only.
- Run a pinned, self-built runscaler on the Mac: at most two VMs at first, none when idle.
- Cover the organization first, then its platform repository, then personal private repositories.
- Let AI work start without waiting for CI. The AI launcher keeps its one-job-at-a-time lock and loses its CI drain.
- Give the runner image the tools the organization's jobs already rely on, such as PostgreSQL 18, browser libraries and a current `gh`.
- Stop the on-demand controller, host agent and watchdog on the Mac. Delete their code in a separate change after one good week.
- Drop the 5% limit on AI slowdown, the paired trials, the usage freeze and the gates for two and three slots.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `self-hosted-fallback`: one set of runners can be both first choice and last resort, and holds no memory when idle.
- `runner-admission`: removes four qualification and measurement rules.
- `compatible-job-routing`: removes the finished pilot and the regression limit.

## Impact

No Go code changes in this change, and no new ZeroBill release: the version that routes the organization already has every setting. It adds one third-party program on the Mac. The token, runner registrations, AI launcher, services and router settings are live steps, and each needs the operator's approval.
