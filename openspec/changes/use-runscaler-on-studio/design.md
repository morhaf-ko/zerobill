# Design

## Order of work

Each step starts only when the one before it passed.

1. Runscaler is safe enough to run.
2. The problem is real (see the proposal).
3. One test on the Mac with one private test repository. Live routing does not change.
4. The organization's jobs use it, at most two at a time.
5. The platform repository, then personal private repositories.
6. One recorded week. Then, if wanted, a third VM.
7. A separate change deletes the code it replaced.

**Stop rule.** If step 3 fails on a pass condition and a runscaler setting does not fix it, stop. Use two always-on runners in isolated VMs instead and accept the memory. Do not write code around runscaler.

## How a job finds a runner

| Situation | Label for new jobs |
| --- | --- |
| The Mac has room, or its oldest job has waited under 2 minutes | First-choice label on the Mac |
| A job has waited over 2 minutes and free minutes are left | The less used free hosted provider |
| A job has waited over 2 minutes and no free minutes are left | Last-resort label on the same Mac |
| The Mac is off | Free hosted minutes, then the last-resort label until it returns |

A throwaway test of the current routing code with both labels gave these results. `self_hosted_on_demand: true` already treats a pool with no runner as usable, so the router needs no change.

Runscaler names every runner `runner-` and eight characters, whatever its set. ZeroBill's two name prefixes must not overlap, so they cannot tell two sets apart. Use one set with both labels. The test checks that GitHub reports those labels for each runner.

## Is runscaler safe to run

Two separate readings of v0.27.0 (commit `fc66f1c495c7945bda0b77888f5ce4f6326b6f40`) reached the same verdict: **acceptable with conditions**. Neither ran the code.

What supports it:

- No telemetry, hidden code, encoded data or automatic update was found. It contacts GitHub and, for an image that is not local, its registry.
- `govulncheck` found no known vulnerability, and the module checksums match.
- The GitHub token stays on the Mac. A VM receives only its own one-job registration.
- No shared folders and no host shell. A job gets a fresh VM that is deleted afterwards.
- Earlier bugs that lost running jobs on shutdown are handled in this version: it asks GitHub before it removes a runner, and stopping the service no longer stops running VMs.

What limits it:

- One person maintains it. It is less than a year old, has few users and changes several times a week.
- Its releases are not signed and can be replaced after publication.
- It runs with the operator's own rights on the Mac, like any program they install.
- Since v0.24 its licence allows own internal use only. That fits this use.
- The readings did not cover its Docker provider, its cache server, every dependency, Tart or Softnet.

Conditions:

| Condition | Reason |
| --- | --- |
| Build from the commit above. Never use `install.sh`, a release binary or `runner update` | A replaced release cannot reach the Mac |
| Read the changes before any new version | One maintainer, frequent releases |
| A dedicated `[tart] home` | At startup it deletes VMs by name pattern, without checking who made them |
| `cache-cleanup = false` and `[disk] guard = false` | Both clear Tart's download cache |
| Local `runner-image`, prepared once | Nothing is downloaded at run time |
| `net-softnet = true` with the recorded block and allow lists | By default Softnet lets a VM reach the Mac |
| Health check on localhost, Actions cache off, sweep off, log capture off | Fewer open doors and less text from a job on the Mac |
| Token in a file only the operator can read, limited to one repository in the test | A leak stays small |
| Stop it only with SIGTERM | SIGINT ends running jobs |

Known and accepted: the one-job registration is briefly visible in the Mac's process list, and a job could send a very long log line to runscaler. Both need code already running on the Mac or in a private repository.

## The test and its pass conditions

| Check | Passes when |
| --- | --- |
| Cold start | The first job starts within about a minute with no VM running |
| Memory | The VM is gone and its memory is back after the job |
| Docker | A job runs a service container and builds an amd64 image |
| Isolation | A job cannot reach the Mac, the home network, the private network or IPv6 |
| Limit | With three jobs, two run and the third waits |
| Labels | GitHub reports both labels, or the router works without them |
| Restart | A running job finishes after runscaler receives SIGTERM, and a new start accepts jobs |
| Crash | After SIGKILL no VM keeps memory once it starts again. A lost job is recorded, not hidden |

The on-demand services must stop during the test, because their host agent refuses AI work beside a VM it does not know. The AI launcher needs that agent, so it runs without its drain during the test and keeps its lock. Both are restored afterwards.

## Size

Each VM has 2 CPUs and 5 GiB. A replay of the month, with 30 seconds to start and 10 to clean up:

| At most | Average memory | Time with no VM |
| --- | --- | --- |
| 2 | 2.0 GB | 77% |
| 3 | 2.0 GB | 80% |

Start with two. It excludes personal repositories and the spare VM that `min-runners = "auto"` keeps for five minutes after work. The replay uses durations from other machines, so it is an estimate. `concurrent` caps all sets together.

## What stays and what goes

| Rule | Decision | Reason |
| --- | --- | --- |
| Never paid | Keep | It is the purpose of the tool |
| Never cancel a running job | Keep | A cancelled job must run again |
| Jobs cannot reach the host, the home network or its credentials | Keep | One bad dependency could otherwise reach every machine |
| Private repositories only, one router per owner | Keep | Strangers must not run code at home, and two routers would overwrite each other |
| One AI job at a time | Keep | Two large models at once can exhaust memory |
| AI work at most 5% slower at p95, with 10 paired runs | Drop | With 10 samples, p95 is the slowest run. A few seconds change nothing for the operator |
| CI stops while AI runs | Drop | The VM limit bounds CI instead |
| Freeze until a usage shortfall is shown | Drop | The shortfall is shown |
| Gates for two and three on-demand slots | Drop | Runscaler replaces those slots |

## Alternatives

| Option | Why not |
| --- | --- |
| Two always-on runners | Works, but holds about 10 GB all month. It is the fallback plan |
| Extend ZeroBill's own on-demand runners | More custom code for what runscaler does |
| A new small scaler on GitHub's client | Only if runscaler is abandoned |
| Kubernetes with GitHub's controller | Needs an always-on Linux VM on the Mac, which holds the memory this change frees |
| Pay a hosted provider | Simple and not expensive. Reconsider it if this needs regular care |

## Later steps

**Platform repository.** Its jobs join the private network themselves. A clean VM per job makes that acceptable. A shared VM would not.

**Personal repositories.** GitHub has no account-wide runners for a personal account, so each repository needs its own set under the same `concurrent` limit, and the account needs its own router. The token needs administration rights on each repository, which is a strong permission. Add only private repositories that use noticeable minutes.

## Known limits

- The router checks once a minute, so a sudden burst can queue on the Mac first.
- If the Mac is off and the free minutes are spent, jobs wait for the Mac. GitHub drops a job after 24 hours in the queue.
- If the Mac sleeps or crashes, the jobs running on it fail and must run again.
- In runscaler, one set that fails for good stops the others. Check this before adding personal repositories.
