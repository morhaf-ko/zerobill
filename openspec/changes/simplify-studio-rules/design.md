# Design

## What stays and what goes

| Rule | Decision | Reason |
| --- | --- | --- |
| Free minutes first, never paid | Keep | It is the purpose of the tool |
| Never cancel a running job | Keep | A cancelled job must run again |
| Jobs cannot reach the host, the home network or its credentials | Keep | A bad dependency in one job could otherwise reach every machine |
| Private repositories only, one router per owner | Keep | Strangers must not run code at home, and two routers would overwrite each other |
| A way back for each live step | Keep | It costs one line per step |
| AI work at most 5% slower at p95 | Drop | With 10 samples, p95 is the slowest run, so one unlucky run decides. A few seconds change nothing for the operator |
| 10 paired runs per workload | Drop | It existed only for the 5% limit |
| Separate rules for planned and unexpected AI work | Drop | AI work no longer waits for CI |
| Freeze until a usage shortfall is shown | Drop | The shortfall is shown |
| Two and three slots | Drop | Three windows gave no result. Queues can reopen the question |
| Memory forecasts, leases and drain receipts | Stop using, if the trial passes | A fixed VM size gives the same protection |

## Decisions

**A fixed size replaces coordination.** One VM with 2 CPUs and 5 GiB is the most CI can take. The host needs no forecast, and AI jobs need no drain. One measured transcription took about the same time beside a CI job as alone. That is a single run with one workload, so task 1.3 checks a render too.

**Use the ordinary runner.** The on-demand pool starts a clean VM for each job, but it needs a controller, a host agent, reviewed workflow hashes that change with each workflow edit, and a guest without Docker. The ordinary runner needs none of that. The cost is that consecutive jobs share one VM, so the VM serves one owner's private repositories and is rebuilt from its base image when in doubt.

**Use Tart with Softnet, not the older Lima VMs.** The Lima guests could reach the home network. A Tart guest with the recorded Softnet lists passed the IPv4 tests and kept IPv6 blocked.

**Keep a manual off switch.** If one AI job needs the whole machine, the operator stops the runner after its job. Queued jobs wait. Nothing detects this automatically.

## Risks

- **Slow or failing AI work:** stop the runner service. This is one command and needs no router change.
- **Jobs that build amd64 images** need emulation on an arm64 guest. Test one before relying on it. Otherwise keep that repository on hosted minutes only.
- **A reboot** must bring the VM back, or the fallback disappears unnoticed. Task 1.1 tests it.
- **More work than one runner can do:** jobs wait. Measure the wait for a week before adding a second VM.
