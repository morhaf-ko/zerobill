# Design

## How a job finds a runner

| Situation | Label for new jobs |
| --- | --- |
| The Mac has room, or its oldest job has waited under 2 minutes | First-choice label on the Mac |
| A job has waited over 2 minutes and free minutes are left | The less used free hosted provider |
| A job has waited over 2 minutes and no free minutes are left | Last-resort label on the same Mac runners |
| The Mac is off | Free hosted minutes, then the last-resort label until it returns |

A throwaway test of the current routing code with both labels gave these results. Without the last-resort label, the third row would be `zerobill-wait`, which no runner serves.

## Why three runners and 2 minutes

A replay of one month of the operator's jobs (about 5,000 free minutes) gave:

| Runners | Hosted minutes used | 95% of Mac-first jobs start within |
| --- | --- | --- |
| 1 | all, spent on day 25 | 69 minutes |
| 2 | 4,002 | 9 minutes |
| 3 | 2,720 | 5 minutes |
| 4 | 2,154 | 3 minutes |

Three leaves room for a busier month. A fourth gains little. Waiting 10 minutes instead of 2 before spilling over saves about 500 minutes with three runners and doubles the wait, so the default of 2 stays. The replay uses recorded durations from other machines and ignores dependencies between jobs, so it is an estimate.

## What stays and what goes

| Rule | Decision | Reason |
| --- | --- | --- |
| Never paid | Keep | It is the purpose of the tool |
| Never cancel a running job | Keep | A cancelled job must run again |
| Jobs cannot reach the host, the home network or its credentials | Keep | One bad dependency could otherwise reach every machine |
| Private repositories only, one router per owner | Keep | Strangers must not run code at home, and two routers would overwrite each other |
| One AI job at a time | Keep | Two large models at once can exhaust memory |
| AI work at most 5% slower at p95, with 10 paired runs | Drop | With 10 samples, p95 is the slowest run. A few seconds change nothing for the operator |
| CI stops while AI runs | Drop | A fixed size bounds CI instead |
| Freeze until a usage shortfall is shown | Drop | The shortfall is shown |
| Gates for two and three on-demand slots | Drop | Three ordinary runners need none of them |

## Decisions

**A fixed size replaces coordination.** Each VM has 2 CPUs and 5 GiB, so CI can take at most 6 CPUs and 15 GiB. The Mac has 18 CPUs and 64 GiB. If task 1.3 shows that AI work fails or is disturbed, turn off one VM and repeat. Build automatic scaling only if the operator then still needs it.

**Stop the old services before the new VMs start.** The on-demand host agent refuses work beside a VM it does not know, and the AI launcher waits for that agent. With the new VMs running, every AI launch would be refused. So the launcher loses its drain in the same step.

**One router.** The personal account used well under its free minutes in each of the last three months. Its one enrolled repository returns to `ubuntu-latest` and needs no router.

**Use Tart with Softnet, not the older Lima VMs.** The Lima guests could reach the home network. A Tart guest with the recorded Softnet lists passed the IPv4 tests and kept IPv6 blocked.

**Accept a shared VM between jobs.** An ordinary runner does not start clean for each job. The VMs serve one owner's private repositories and are rebuilt from one base image when in doubt. A weekly Docker cleanup keeps their disks from filling.

**Keep the platform repository on hosted minutes.** Its jobs join the private network, which a shared VM must not do. With three runners, the replay never ran out of minutes for it.

## Known limits

- The router checks once a minute, so a sudden burst can queue on the Mac first. It can move some waiting jobs. The others wait their turn.
- If the Mac is off and the free minutes are spent, jobs wait for the Mac. GitHub drops a job after 24 hours in the queue.
- Jobs that build amd64 images need emulation on an arm64 VM. If that fails or is too slow, keep that repository hosted-only.
