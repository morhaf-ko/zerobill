# Withdrawing an idle runner

ZeroBill ships no `linuxhost.Fence`, and this review found no way to write an honest one for Lima or systemd. A host cannot prove from outside a guest that an idle runner holds no job, and GitHub documents no way to pause one. The [smaller option](#let-the-one-job-guest-end-itself) below never stops a running guest, and gives up idle expiry and reclaim under pressure.

This rests on public documentation and source read on 2026-12-31. Nothing ran against GitHub or a real host. The host side [runs only by opt-in](reference.md#dynamic-capacity-status).

## What the fence must prove

[`Fence`](../internal/linuxhost/linuxhost.go) has to cut a running guest's listener off so it can neither receive nor accept a job, show that no worker is active, and change nothing if it cannot tell. `Restore` must be able to undo the cut. The evidence comes from the host, because a job can control everything inside its guest.

## GitHub and the runner offer no drain

| Control | Why it is not a fence |
| --- | --- |
| Pause or disable | GitHub's [removal guide](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/remove-runners) offers only shutting down the machine or stopping the `run` application to pause assignment. |
| Stop the runner application | It [cancels the running job](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Listener/JobDispatcher.cs#L206-L219). |
| Idle timeout or drain flag | Runner 2.339.1 [accepts neither](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Listener/CommandSettings.cs). |
| Delete the registration | It cannot be undone. GitHub documents the ordinary REST `DELETE` as a [forced removal](https://docs.github.com/en/rest/actions/self-hosted-runners#delete-a-self-hosted-runner-from-a-repository), and its [REST description](https://github.com/github/rest-api-description/blob/f6e4f83cce295bae027f1e53bb6d36c97c945f5e/descriptions/api.github.com/api.github.com.json) lists `422` only as a validation failure and says nothing about busy runners. |
| Remove custom labels | It can be undone, but nothing says it recalls or blocks an assignment already under way. Read-only labels stay. |
| Runner groups | The REST API offers them to organizations, not to personal repositories. |
| Lower scale set capacity | It does not recall an accepted assignment. See the [milestone 1 comparison](native-feasibility.md#reproduce-the-offline-comparison). |

## The host cannot make up the difference

### A job is accepted before a worker exists

The listener [acknowledges the message, acquires the job](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Listener/Runner.cs#L712-L780), then [renews its lock](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Listener/JobDispatcher.cs#L394-L406). `Runner.Worker` starts only after the first renewal succeeds. If it fails, the listener retries five times, 1 to 10 seconds apart, and then abandons the job.

So a host that sees no worker may be looking at an accepted job. Cutting the network then can lose it, and cannot recall a request already sent. The adapter reads GitHub again after the fence, but that helps only if GitHub shows the assignment at once and `Restore` lands inside those retries. Neither is documented. GitHub [re-queues a job](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#routing-precedence-for-self-hosted-runners) that a runner does not pick up within 60 seconds, which covers a cut before acquisition only.

### Lima

- The host sees a VM, not its processes. The guest answers `limactl shell`, so its process list is a guest report. `NoWorker` can never come from the host.
- `limactl` 2.3.2 has no pause or suspend command, and the [VZ driver implements no snapshots](https://github.com/lima-vm/lima/blob/v2.3.2/pkg/driver/vz/vz_driver_darwin.go#L659-L673).
- No supported way to cut one running guest's network turned up. The default [user-mode network](https://github.com/lima-vm/lima/blob/v2.3.2/website/content/en/docs/config/network/user.md) hides the guest address from the host. Other networks need a `networks` entry, which the adapter refuses, and [`limactl edit` refuses a running instance](https://github.com/lima-vm/lima/blob/v2.3.2/cmd/limactl/edit.go#L69).

### systemd

A host can do more here, but not enough.

- [`IPAddressDeny=`](https://github.com/systemd/systemd/blob/v258/man/systemd.resource-control.xml) can filter the sockets of a unit's processes. It has no effect without eBPF control group support, and it misses container processes that run outside the unit's cgroup. The current unit contract does not require them to stay inside.
- [`systemctl freeze`](https://github.com/systemd/systemd/blob/v258/man/systemctl.xml) could hold the processes still while the host looks. The guest still chooses their names and arguments, and the acquisition window above remains.

A network cut could be built for one fixed unit layout. It still could not make `NoWorker` mean that no job was accepted.

## Let the one-job guest end itself

This works with the current adapter and supervisor. Like the rest of the adapter it needs an `Authority` and a `Meter`, which `internal/registration` and [`internal/hostmeter`](hostmeter.md) implement. `zerobill host run` wires them only with `start_guests`, and the host and image setup is not in this repository.

1. Register one just-in-time runner for verified queued work, as today.
2. Make the guest end when its runner exits. A systemd slot's container already should. A Lima base image needs [`SuccessAction=poweroff` and `FailureAction=poweroff`](https://github.com/systemd/systemd/blob/v258/man/systemd.unit.xml) on `zerobill-runner.service`. The [host requirements](testing.md#what-private-host-iac-must-provide) already ask for that power-off.
3. Never stop a running guest. Pass `Open` a `Fence` whose `Exclude` returns an empty `Exclusion` and whose `Restore` does nothing. No such value ships.
4. Release a slot only as the adapter does now: the host sees the unit or VM exited, GitHub shows no unfinished job, and a later measurement reports zero.

A compromised guest that refuses to power off keeps only its own charge. `TestOneJobThroughTheSupervisor` covers release after an exit with no exclusion or stop. `TestWithdrawNeedsProof/*/no_evidence` covers a running guest that is never stopped or deleted on an empty proof.

### Limits

- An idle runner waits until a job arrives. There is no idle expiry and no zero-guest floor. GitHub's [one-day removal](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/remove-runners) applies to runners that have not connected, not to a connected idle one.
- Memory pressure, a disabled host or an AI or render [drain](local-drain.md) cannot reclaim an idle guest, and that guest can still accept a job.
- Cancelled demand leaves a listener holding a slot and its full charge. After the idle grace the supervisor reports it as quarantined on every pass.
- A guest that finishes but stays powered on keeps its slot, possibly with no alert. Watch slot age.
- Stopping an idle guest by hand carries the same race as an automated stop.
- The specification's "All queues empty" and "An AI launcher requests exclusive access" scenarios cannot pass this way.

A timer that kills an idle listener is not a safe substitute. A guest timer, [`RuntimeMaxSec=`](https://github.com/systemd/systemd/blob/v258/man/systemd.service.xml) or a host stop can each hit a job between acquisition and worker start, or cancel one that is running.

## If idle reclaim is required

The ordinary REST `DELETE` cannot replace the fence. It forces the removal, so it is not a busy guard. A [third-party report](https://github.com/CloudSnorkel/cdk-github-runners/issues/1007) shows it answering `422` for a busy runner, which is not a documented contract. `internal/registration` uses it to remove a registration after reading GitHub, and the adapter asks for that only for an exited guest or after the fence.

The [native lifecycle note](native-lifecycle.md) names one candidate, the removal in GitHub's scale set SDK. [SDK withdrawal](sdk-withdrawal.md) implements it as an opt-in that is off by default. Activating it needs operator approval.

## Live checks before activation

These need operator approval and a disposable scope. None has a recorded result.

- A Lima guest whose job succeeds, whose job fails and whose listener crashes each ends as `Stopped` with no host agent or driver process, then measures zero. Lima's source suggests [the host agent exits with the VM](https://github.com/lima-vm/lima/blob/v2.3.2/pkg/hostagent/hostagent.go), untested here.
- A systemd slot becomes inactive with no control group when its container exits, then measures zero.
- Before using any removal as a guard, run the [removal drill](native-lifecycle.md#smallest-viable-path).
