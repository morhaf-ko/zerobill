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

Runscaler names every runner `runner-` and eight characters, whatever its set. ZeroBill's two name prefixes must not overlap, so they cannot tell two sets apart. Use one set with both labels.

The test showed that GitHub accepts jobs for both labels but lists these runners with no labels at all. Set `self_hosted_name_prefix: runner-` for the first choice, so the router sees a busy Mac, and no prefix for the last resort. The router's own decision code then gave the right label in five cases: empty pool, running with nothing waiting, busy for over 2 minutes, busy with no free minutes, and busy with the last resort also waiting. No runner in the organization outside this set may have a name that starts with `runner-`. Recent jobs show none. The full list needs organization administration rights, so task 3.4 checks it.

The same five cases pass with the code of v0.16.0. Its decision code is the same as in v0.15.0, which routes the organization today. All needed settings exist there as environment variables.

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

Run on 2 January 2027 with runscaler v0.27.0 from the commit above, and one private test repository.

| Check | Passes when | Result |
| --- | --- | --- |
| Cold start | The first job starts within about a minute with no VM running | Pass: 12 seconds from queue to start |
| Memory | The VM is gone and its memory is back after the job | Pass: no VM process left |
| Docker | A job runs a service container and builds an amd64 image | Pass: PostgreSQL and an amd64 build in one job |
| Isolation | A job cannot reach the Mac, the home network, the private network or IPv6 | Pass: all blocked, while the Mac itself reached each one |
| Limit | With three jobs, two run and the third waits | Pass |
| Labels | GitHub reports both labels, or the router works without them | Pass without them, see above |
| Restart | A running job finishes after runscaler receives SIGTERM, and a new start accepts jobs | Pass |
| Crash | After SIGKILL no VM keeps memory once it starts again. A lost job is recorded, not hidden | Pass: the leftover VM was removed at the next start and a new job passed. The lost job failed |

**Decision: go.** Every condition passed and nothing needs code around runscaler. The services and the launcher are restored, and one AI job ran through the normal launcher.

After a crash, GitHub kept the lost job for 11 minutes, and runscaler held one spare VM for it until then. That job had a 6-minute limit, so others may take longer. The first connection after the crash also failed for a short time and then recovered by itself.

Not tested: a job over an hour, sleep and restart of the Mac, organization registration, and an AI job beside two busy VMs. Tasks 3.1 to 5.1 cover the last three partly or fully.

The on-demand services must stop during the test, because their host agent refuses AI work beside a VM it does not know. The AI launcher needs that agent, so it runs without its drain during the test and keeps its lock. Both are restored afterwards.

## Going live for the organization

The organization's router is a deployment in the platform repository. Its settings change through a pull request there, and merging it deploys. The change sets two new labels, the `runner-` prefix, `on demand` and the last-resort label. The platform repository stays hosted-only until task 4.1.

Self-hosted routing is paused today. Keep it paused until runscaler accepts jobs, then resume it. That order never sends a job to a label nobody serves.

Pausing the self-hosted route does not pause the last resort. To stop all routing to the Mac, pause `runner` and `fallback`.

When another route opens, the router cancels runs that still wait on the last-resort label and reruns them there, so they lose their place in the queue. Runs with a job on a runner are left alone. This happens only after the free minutes are spent, and jobs on `zerobill-wait` are moved the same way, so it is accepted.

**Image.** The test image has Docker, Buildx and amd64 emulation. The organization's jobs also expect what the earlier runners had: PostgreSQL 18, browser libraries, `ffmpeg`, `rsync`, a current `gh`, and Node and Bun. Add them with the packages and acceptance checks the organization already uses for its runners. Jobs have passwordless sudo inside their own VM.

**Found while preparing.** The image stays on Ubuntu 24.04, which hosted jobs use today, and takes only PostgreSQL 18 and what it needs from PostgreSQL's own repository, because 24.04 has no such package. A fresh clone passed the shared database and browser checks and ran an amd64 container, with the tools on the PATH a job gets. The settings and service file passed every check that works without a token.

**Earlier runners.** Three older runner VMs on the Mac are stopped and their start-up is disabled, so they hold no memory. Leave them as they are for the recorded week, as a way back. The spare machine's runners are retired from routing. Use new labels, so none of these can take a job meant for runscaler.

**Service.** Run runscaler as a login service, like the services it replaces. Its stop timeout must be longer than runscaler's own drain, or the system kills it while jobs run.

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
- After a restart or power cut, runners return only when the operator logs in, because the disk is encrypted and automatic login is off. Until then the Mac counts as off.
- The router cannot tell an idle pool from a Mac that is off. The first job then waits 2 minutes before new jobs go hosted, and it stays queued on the Mac until the router recovers it or the Mac returns.
- If the Mac sleeps or crashes, the jobs running on it fail and must run again.
- In runscaler, one set that fails for good stops the others. Check this before adding personal repositories.
