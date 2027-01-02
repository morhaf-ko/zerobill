# Test before releasing

## Local testing

To test unreleased changes, build the checkout. Installing `@latest` or pulling the
published image tests the latest release instead. Versions through v0.3.5 use the
old `runner` setting; newer configs use `self_hosted_label`.

With Go and Git installed, start from a checkout:

```sh
git clone https://github.com/morhaf-ko/zerobill.git
cd zerobill
go run ./cmd/zerobill version
```

Check out the branch you want to test. If you already have a checkout, use it directly. Create a separate
config so testing does not alter your existing setup:

```sh
export GH_CONFIG_DIR="${GH_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/gh}"
export XDG_CONFIG_HOME="$(mktemp -d)"
export XDG_STATE_HOME="$(mktemp -d)"
go run ./cmd/zerobill init
```

`GH_CONFIG_DIR` preserves your existing GitHub CLI login before changing the XDG
location; only zerobill's config and state are isolated. Run these commands in a separate test shell and close it when done.

Inspect `$XDG_CONFIG_HOME/zerobill/config.yaml`. Only your owner, selected options and
`github_reserve_percent: 0` should be active; optional defaults are commented. To use an existing config, copy
it into this isolated directory and rename `runner` to `self_hosted_label`.

Both commands use your normal GitHub credential and leave GitHub variables and
jobs unchanged. For a preview without webhook messages, leave `notify` unset
in the test config before starting.

```sh
go run ./cmd/zerobill status --refresh
go run ./cmd/zerobill run
```

Press Ctrl+C to stop preview. A configured webhook receives routing changes
marked `[log only]`. With Blacksmith enabled, both commands can update the
usage cache in the isolated state directory. A successful `status --refresh`
also saves a local snapshot. With `hosted_first_repositories` set, neither
command writes a file or sends a message. See [preview behavior](reference.md#preview-without-applying-changes).

For a local installed command, run `go install ./cmd/zerobill`. This installs the
checkout, bypassing cached `@main` lookups. Only one applied controller may manage
an owner. Do not run this candidate with `--apply` alongside a deployed controller.
For unreleased Docker testing, build a local candidate image; do not use the old
published image with the new settings.

## Private-repository acceptance

Use a dedicated private test repository and a credential restricted to it, with the
organization runner and billing reads zerobill needs. A full-access credential could
let `--apply` discover and update other connected repositories under the owner.
Do not use an existing production controller or shut down a shared runner for this test.

Copy [the acceptance workflow](../examples/acceptance.yml) into
`.github/workflows/acceptance.yml` on the test repository's default branch. It is
manual-only, imports no actions, checks out no code, and runs one bounded diagnostic
job on `CI_RUNNER`. Set up the variable using status's command before dispatching it.
Keep private repository names, credentials and job logs out of public evidence.

Check this sequence with isolated controller config and state:

1. Run `init`; verify defaults, file permissions and overwrite refusal.
2. Run `status --refresh`; follow any access instructions and verify the expected owner,
   credential, private repository and self-hosted label.
3. Run `run --apply` and inspect its log plus the actual `CI_RUNNER` variable.
   Dispatch the acceptance workflow; inspect GitHub's job record to confirm the
   selected labels and successful execution on your self-hosted runner.
4. Pause `runner` on this isolated controller. Wait for its next successful check,
   verify `paused.runner` in the log, and read back the actual `CI_RUNNER` variable.
   Confirm hosted free capacity and provider spending limits before dispatching
   again. Verify actual job labels, runner assignment and execution in GitHub.
   Resume the runner and verify self-hosted preference returns.
5. Stop and restart the controller; verify it uses the same config/state and does
   not send another already-recorded low-capacity warning.

Do not consume an allowance to test exhaustion or send alerts to real operator
webhooks. The local HTTP-fixture journey covers reserve/exhaustion, runner offline,
low-capacity delivery/retry, restart deduplication and failed reads without spending
provider minutes. A live hosted job can still be billed. When a route uses the
intentional `zerobill-wait` label, leave the canary undispatched. The label must
stay unregistered. To inspect a recovery that already happened, compare the
original and rerun attempts in GitHub. Check the migrated job's name, replacement
label, runner assignment and started steps. A controller `rerun` log alone
confirms the label.

## Release gates

Run the repository checks:

```sh
go vet ./...
go test -race ./...
```

CI also checks GoReleaser configuration, workflow syntax and automation security.
The native CLI setup smoke, local container startup and private-repository job
acceptance are separate gates: a green test suite does not prove a deployed service
or a real job ran. Record each as passed, failed or unrun. The dynamic-capacity
[controller canary](controller.md#before-a-live-canary), the
[local drain checks](local-drain.md#before-activation) and the guest checks below
are further gates, and tests with fakes or fixtures pass none of them.

Before tagging: merge the reviewed exact head, verify main CI, and verify the
README and examples describe the release's supported config format. After tagging: verify release checksums and attestations, and smoke
the published binary and container image. Follow [security](../SECURITY.md) for
verification commands. A release candidate is not a published release or deployment.

Remote-client profiles and automatic hosted-outage failover are
outside this release's periodic-routing scope.

## Cross-host dispatch

`internal/dispatch` offers each queued attempt to one supervisor, Studio or Casa,
and `internal/control` carries status reads and signed leases to them over mutual
TLS. The opt-in [controller](controller.md) command runs the dispatcher and the
server end. [`zerobill host`](host-agent.md) is a host's end, but its `run` refuses.
The tests run real supervisors over fake guests and loopback connections.

An attempt leaves a host only after that host accepts a later lease and holds no
guest for it. A host that cannot be read, or that refuses new leases, keeps its
offers, so there is no automatic failover from a host that stays away. Rebooting
it is not enough: it has to come back and accept a lease.

A host gets a new offer only when its status shows all of these. Otherwise the
other host may take the job if it qualifies.

- it accepted the owner's lease from the previous renewal;
- it lists the job's repository for that owner;
- its clock is within 5 seconds of the controller's.

The first renewal after a restart sends leases without offering new work.
This wait is silent. If an owner's queue read fails every other renewal,
that owner can keep waiting. Check for two consecutive successful reads.
A failure that begins after an
accepted lease can still leave the next offer on that host until it accepts again.

To recover, synchronize the clocks, or add the repository to the host's config
and restart its supervisor. No dispatch state needs editing: the next accepted
lease reopens the host and releases what it no longer holds.

A host remembers the last lease it accepted until it reboots. Reboot both before
starting from a new dispatch state, or the dispatcher sends nothing.

Drain before removing an owner from the config: freeze, then wait until nothing
is held or unreadable. The dispatcher refuses to open a state that holds offers
of a missing owner, because only that owner's key can release them.

Still unrun on real hosts, and needed before activation: delivery over the
private network, a host outage and reboot, a controller restart, clock
synchronization and a frozen rollback.

## Linux guest gates

`internal/linuxhost` drives Lima instances and systemd container units for the
supervisor, `internal/registration` is its GitHub registrar and
[`internal/hostmeter`](hostmeter.md) takes its measurements.
`hostagent.OpenGuests` connects them, and
[`zerobill host run`](host-agent.md) refuses unless its config sets
`start_guests`. The adapter's config is disabled
unless set and no listener fence ships. [SDK withdrawal](sdk-withdrawal.md), also
off by default, replaces the fence. The `linuxhost` tests replace
`systemctl`, `limactl`, GitHub, the measurements and the fence with fakes. They
show which commands run and when a slot is kept. They cannot show that a guest
is isolated or that a command behaves as assumed on a real host.

### Driver contract

Missing evidence keeps the slot and its charge.

- A guest ends by itself when its unit or VM exits. A registration that
  disappears ends nothing.
- A running guest is stopped only after the fence reports, for that slot and
  runner, that the listener is excluded and no worker runs, and GitHub read
  after that shows no unfinished job. This is checked again before each stop.
  With [SDK withdrawal](sdk-withdrawal.md) a confirmed removal takes the fence's
  place, and the exclusion rules below do not apply.
- An exited guest still needs GitHub to show no unfinished job. Its slot then
  empties only on a measurement taken after the exit that reports exactly zero
  for that slot.
- After an unclear outcome the listener stays excluded, so a draining guest
  takes no new work. It is given back only when GitHub or the host shows a job.
  A job GitHub assigned but the runner had not accepted waits until GitHub can
  be read again.
- Once a stop was asked for, the listener is never given back. A job GitHub
  shows after that is alerted for the operator, and the slot is kept while the
  guest runs.
- systemd is asked only to show, start and stop units. A unit that failed and
  left no process or job frees its slot and stays `failed`, from where it can
  start again. `reset-failed` is never run: it also clears the unit's start rate
  limit.
- A unit that hits `StartLimitBurst` in `StartLimitIntervalSec` does not start.
  That start ends like a guest that exited at once and counts against its job.
  Wait out the interval, or have someone with the right run
  `systemctl reset-failed <unit>` after finding the cause, then rerun a job that
  was blocked.
- While a launch or shutdown is simply under way, the adapter reports
  `supervisor.ErrPending`. The supervisor alerts after 5 minutes of it, and at
  once on any other error.

### What private host IaC must provide

- **Registrar credential:** one GitHub client per owner, used by nothing else,
  in a trusted process outside every guest. Its repository permissions are
  Metadata, Actions and Contents read and Administration write. Runner
  endpoints need repository admin access, which reaches far beyond runners.
- **Registrar record:** a local file owned by the operator, written once by
  `zerobill host init`. Keep it across restarts. Without it no listed
  runner can be proved ours or removed.
- **Probe and watchdog** (`Meter`): `internal/hostmeter` implements it. The host
  supplies the service latency probe, calibrated values and a separate watchdog
  process, `zerobill host watchdog`. A slot the meter leaves out stops further
  starts and keeps a stopped guest's charge. On macOS it never reports a running
  VM's memory. [Conservative accounting](studio-attribution.md#what-the-option-does)
  lends around identified guests and releases none of them early. See
  [host measurements](hostmeter.md) and
  [Studio memory attribution](studio-attribution.md).
- **Listener fence** (`Fence`): a host-side control outside every guest. It
  excludes one runner's listener from new jobs only while no worker is active,
  never stops a process, keeps the exclusion across its own restarts and reports
  `NoWorker` or `Working` only from what the host can trust. A guest's own report
  is not evidence. systemd and Lima provide no such control, and a host cannot
  see the processes inside a VM natively. Without a fence or
  [SDK withdrawal](sdk-withdrawal.md), no running guest is stopped.
  [Withdrawing an idle runner](withdrawal.md) gives the evidence and the
  alternative.
- **Units:** one installed service per slot that runs one fresh container,
  keeps its processes in the unit's control group, reads
  `<CredentialDir>/<unit>.jit`, and has no persistent volume, host socket or
  path to the LAN or host. Set `Restart=no`, `SendSIGKILL=no`, `MemoryMax` to
  exactly the slot's memory and `CPUQuota` within its CPUs, with no `[Install]`
  section, timer or socket. [Memory limits](#memory-limits) says what else must
  leave room. Put `CredentialDir` on memory-backed storage.
- **Lima base:** one stopped instance with
  `plain: true`, with
  `networkOpts.hostLoopback`, `hostResolver.enabled`, `ssh.forwardAgent`,
  `ssh.forwardX11`, `ssh.loadDotSSHPubKeys` and `propagateProxyEnv` all set to
  `false`. It has no mounts, added networks or disks, block devices,
  `portForwards` (static ones included) or `copyToHost`. The adapter checks the
  base and each clone as `limactl list` shows them and starts neither on a
  missing or different value. Its `zerobill-runner.service` reads
  `/run/zerobill/jitconfig`, runs that one registration, powers the guest off
  when it ends and does not start at boot. Without the power-off, a finished VM
  keeps its slot.
- **Egress control:** a filter outside every guest that keeps a job off the
  host and the LAN. The Lima settings above do not filter the guest's outbound
  traffic, the adapter cannot check for a filter and none ships.
- **Configuration and records:** local configuration owned by the operator, and
  `zerobill host init` run once with every slot empty.

### Memory limits

A slot's memory is the profile's `memory_mib`, which the supervisor guarantees
to a job. Overhead is charged on top and is not part of it. A Lima clone must
have exactly that size, read after it is cloned, after it boots and before it
gets its registration. A unit is refused unless all of this holds, read before
registration and again before the start:

- its `MemoryMax` is exactly that size, and so is any finite `StartupMemoryMax`;
- its `MemoryHigh` and `StartupMemoryHigh` are unset or no lower;
- every slice above it is loaded as installed, and its `MemoryMax`,
  `MemoryHigh`, `StartupMemoryMax` and `StartupMemoryHigh` are unset or at least
  the sum of the configured slots below it;
- for user units, the same holds for the system manager's `user@<uid>.service`
  and its slices, which the user manager cannot see.

On Casa, a 2432 MiB profile with 128 MiB of overhead fits `shared_mib: 2560`
with `MemoryMax=2432M`. A slice of 2560 MiB, or of 5 GiB shared with the
infrastructure runner, leaves it room.

The adapter walks `Slice=` itself. systemd's
[`EffectiveMemoryMax`](https://github.com/systemd/systemd/blob/v258/man/systemd.resource-control.xml)
needs version 256, ignores startup limits and does not say how many slots share
a slice. These stay with the operator, because the adapter cannot check them:

- A limit is no reservation. The supervisor's admission keeps the memory free.
- Everything in the unit's control group shares `MemoryMax`, so a runtime helper
  there leaves the job less than the profile's memory. A container's own limit,
  such as `--memory`, is not read either.
- Only configured slots are counted in a slice. Give it room for the caps and
  overhead of every other unit there, the infrastructure runner included.
- Limits can change after the last read. Running units are not checked again.
- An explicit `StartupMemoryMax=infinity` reads like an unset one and lifts the
  cap while systemd boots or shuts down.
- Limits set outside systemd, such as around a virtualized host, are not seen.
- A guest started before a size change keeps its old size. Drain the host before
  changing a profile's memory.
- A Lima size is the instance's configuration. The guest kernel uses part of it.

### Registrar limits

`internal/registration` registers one repository-scoped just-in-time runner with
the labels `self-hosted`, `linux` and the shared label, in runner group 1. It
keeps the returned runner ID and never the configuration. These limits come from
GitHub's REST API and apply on real hosts:

- Run, job and runner lists are separate reads, not one snapshot, and no read is
  atomic with an assignment. `Idle` is safe to act on only after the fence.
- A listener takes any queued job in its repository whose labels it has. The
  registrar checks the queue before registering. A job queued afterwards can
  reach the listener before the next check, and is then only
  [checked after assignment](#check-after-assignment). Trust covers reviewed
  workflow files and events, not who can push.
- GitHub documents the ordinary REST `DELETE` on a runner as a forced removal, so
  it is not a busy guard, even if a busy runner happens to draw an error. The
  registrar reads jobs first, which is not atomic with assignment. The adapter
  removes a running guest's registration this way only after the fence, and
  never for an owner opted into [SDK withdrawal](sdk-withdrawal.md). See
  [native lifecycle](native-lifecycle.md#which-removal-can-serve-as-the-fence).
- A registration whose answer was lost cannot be fetched again. The name stays
  unproven, and its slot held, until GitHub drops the unused runner (documented
  as about a day for an ephemeral runner that never connected) or the operator
  removes it. The registrar deletes nothing it cannot prove by ID.
- A renamed, transferred or deleted repository, a revoked credential or a lost
  record also holds the slot until the operator resolves it. The registrar
  follows no redirect, so a rename cannot move a registration or a removal to
  another path.
- A finished job is named only if its run is still unfinished or among the 100
  newest completed runs. The registrar skips runs last updated more than a
  minute before registration. It still checks recent reruns and runs without
  timestamps. If it finds no job, the slot is freed without it, and the
  supervisor's count of unused starts for that attempt stays until `Retry`.
- Each check reads the repository, four run lists and the jobs of every
  unfinished run, plus workflow files for trust or the runner list for a runner. Answers must be under 15 seconds old.
  Unchanged `304` answers to conditional reads do not use the primary rate
  limit. Secondary limits still apply. A busy repository can make checks stale,
  which starts and stops nothing.
- While the host is observed, runner reads end before the measurement or the
  watchdog's beat is 10 seconds old, and within half of what the caller's
  deadline leaves. Occupied slots share that time equally. A read cut short is no
  answer: a running guest is kept and not reported ready. With three guests each
  read gets at most about 3 seconds, or 1.7 under a 10 second deadline. A check
  that always takes longer never shows its guest ready, and a starting guest is
  withdrawn after 5 minutes. Other calls in the same pass are not divided this
  way.
- A run list past GitHub's 1,000-result cap, or any count that does not add up,
  is treated as unknown.

### Check after assignment

GitHub can give a runner another job than the one it was started for. When the
registrar first sees the job GitHub put on a runner, it applies the queue's
repository, label and workflow checks to that job. It takes the run from the
read that found the job and adds only the repository and workflow file reads. A
reviewed job passes, whichever job demand asked for.

This runs after assignment, so **it prevents no execution**. Nothing cancels the
job, and `Runner` answers as before, so the host keeps the guest and frees it on
the same proof as always. What changes is that `Scope` and `Register` refuse the
repository. The host then starts nothing for it and withdraws its unused
listeners, and the registrar logs a warning. The repository is held when:

- the job's workflow, event, head repository or labels do not pass,
- the repository is no longer private, or is the wrong one,
- the workflow file cannot be read,
- a job names the runner's ID or name but not both,
- the runner is busy and GitHub shows no job for it, or
- the runner left without the registrar removing it and GitHub shows no job it
  ran, for example because the run was deleted.

The hold is in the registrar record, so it survives a restart and a deleted run.
It clears by itself in two cases. The job can be checked and passes: an
unreadable file is read again at the next `Scope`, and a job GitHub named late
is checked when `Runner` next sees it. Or no job was on record, and `Runner`
finds the runner still listed under its ID and idle. To accept a workflow revision, add its blob SHA to
the reviewed list and restart. Nothing else clears a hold, including a
`pull_request` run, a fork, a job GitHub never shows or a
[lost removal reply](#a-lost-removal-reply).
[No in-place recovery ships](#a-held-repository-stays-held) for these. An older
build rejects a record that holds these fields.

A busy flag can arrive before the job record names the runner. The repository is
then held, and its unused listeners withdrawn, until a later read shows the job.

### A lost removal reply

GitHub can remove a runner and the reply can still be lost, with the REST
`DELETE` or with [SDK withdrawal](sdk-withdrawal.md). A removal the registrar
could not save ends the same way. The next read finds the runner gone, not
removed by the registrar, and no job, so the repository is held with `the runner
left and GitHub shows no job it ran`. This is intended: a job that deleted its
own run looks the same.

The slot can still be released once the guest has stopped and its memory reads
zero. With SDK withdrawal the guest has to exit by itself. The hold outlasts the
slot and every restart. `Scope` and `Register` refuse that repository for its
owner, so the host starts no guest for it and withdraws its unused listeners.
Other repositories are not held.

### A held repository stays held

No command clears such a hold or rebuilds a record. Drain the host, then keep the
supervisor's ledger, the slot record and the registrar record as they are. Do not
delete or recreate any of them. The repository stays held until an authorized
reconciliation of those records with GitHub's runners and runs.

### Before activation

Run these on each real host with a private test repository. Record each as
passed, failed or unrun. None has a recorded result. Activation needs separate
approval.

A [removal drill](native-lifecycle.md#live-drill-results) ran on 2026-12-31 UTC
with operator approval, on temporary branches in an existing private repository.
It registered every runner, replacements included, through the repository REST
`generate-jitconfig` endpoint in runner group 1, then called the scale set SDK's
`RemoveRunner` against runners in disposable ARM64 Linux containers. No job
failed in its nine cases, six of them races. It used neither zerobill's fence nor
its registrar, so it passes none of the gates below, including registration and
the withdrawal race. It cannot prove removal atomic and did not test production
wiring, listener exit or VM memory return. The operator approved implementing
that removal with offline tests behind a disabled opt-in. Activation and
deployment are not approved.

On 2026-12-31 a local Mac ran one plain 2 GiB ARM64 guest without a runner.
With Lima 2.3.2 and VZ, `limactl stop` reported a stopped VM about one second
later. The process holding the guest disk exited and `lsof` found no remaining
handle. Swapouts held steady. Three `vm_stat` samples, counting free pages plus
the larger of speculative and file-backed minus active pages plus purgeable
pages, gave 1,145, 1,205 and 1,131 MiB available before shutdown and 1,761,
1,680 and 1,696 MiB after. The median rose 551 MiB. Other processes shared the
host, so this cannot establish the guest's footprint. Do not credit its
configured size on exit. The [VZ driver](https://github.com/lima-vm/lima/blob/v2.3.2/pkg/driver/vz/vz_driver_darwin.go#L535-L576)
waits 30 seconds for a graceful stop. A timeout and a Studio job still need
separate tests.

On the same Mac, a temporary Go test called the Linux adapter against
`limactl list --format=json`. For a two-CPU, 4 GiB slot it accepted the
stopped 4 GiB clone and rejected its 2 GiB base. The adapter discarded just
the clone and verified its absence. Neither instance booted in this check.

On 2026-12-31 a disposable Debian 13 ARM64 VM ran systemd 257.13 and
slirp4netns 1.2.1. `systemd-analyze verify` accepted all nine pilot units.
The credential socket delivered a synthetic marker. The start checks rejected
missing, empty and linked inputs. Neither link to a protected marker returned
data. Three host command tests and four host agent tests passed with simulated
GitHub responses.

A temporary Go test exposed the Linux adapter's fixed-unit control to a
systemd socket in that VM. Two simultaneous starts for one generation gave
one start and one refusal. A delayed release left the newer service running.
With `SendSIGKILL=no` and a two-second stop timeout, a child ignored SIGTERM
and held 104,755,200 bytes in the failed service's cgroup. The control refused
the next start until the child exited and the cgroup disappeared.
`MemAvailable` measured 1,787 MiB before, 1,676 MiB during and 1,775 MiB
after. These readings belong to the VM. No CI runner, live GitHub registration
or production control socket took part. The real host checks remain open.

On 2026-12-31 a separate Debian 13 ARM64 VM ran the
[control commands](host-agent.md#control-sockets) under systemd 257.13.
The host account could use the root-owned socket (mode `0660`) but could
not start the unit directly. The job account could not connect. A test
client used the host configuration, a signed lease and a synthetic GitHub
registration. It sampled the service's cgroup and ticked every 500 ms.
The service held 104,943,616 bytes during a three-second shutdown. The
drain returned with no cgroup and no charged guest. A late release for
`zb-1` left `zb-2` running with the same PID. This tested the command
with a stand-in process and simulated host load. It did not run a GitHub
job or measure production drain latency.

On a fresh VM the example socket and service passed `systemd-analyze verify`.
After a change of boot ID the socket returned with mode `0660`, the job
stayed inactive and the host account received `closed` for `release zb-1`.

- **Registration:** confirm GitHub accepts runner group 1 for each owner,
  returns the three requested labels on the new runner and matches the shared
  job to it. Measure check latency and request use.
- **Commands:** confirm the installed `systemctl` and `limactl` report the
  properties and JSON fields the adapter reads, and that `limactl shell` passes
  the registration on standard input.
- **One job:** one queued job starts from zero, runs once and leaves no runner,
  instance, container or registration file. A second job finds none of the
  first one's files.
- **Withdrawal race:** withdraw while GitHub assigns a job. The fence or the
  registrar must report the job, its listener must be given back and the job
  must finish. Also record whether GitHub refuses to remove a busy runner. A
  refusal does not make the REST `DELETE` a guard.
- **Unclear outcome:** cut the registrar off from GitHub right after the fence
  excludes a listener. The guest takes no job, keeps its slot, and resolves once
  GitHub is readable again.
- **Memory return:** after shutdown the host's available memory recovers and the
  probe reports zero for the slot, including on Apple's virtualization service.
- **Stop behaviour:** record whether `limactl stop` or the unit's stop falls
  back to a forced kill inside Lima or the container runtime.
- **Failure:** stop the watchdog, enable autostart, change the repository to
  public and interrupt a launch and a shutdown. Nothing new starts, no job is
  stopped and no process or VM is forced to exit.
- **Isolation:** from inside a job, host files, credentials, management sockets,
  the LAN and the host are unreachable, by name and by IPv4 address, including
  services the host binds to its LAN or wildcard address. IPv6 stays blocked.
  Only the egress control can pass this, not the Lima settings, so a Lima slot
  stays inactive until it does. A Tart guest uses `--net-softnet` for that
  control, with Softnet lists that block the guest gateway and allow DNS
  only to `1.1.1.1` and `9.9.9.9`. Bare `--net-softnet` still allows the
  gateway, and Softnet sends other DNS queries to the host resolver. The
  guest resolver must be `1.1.1.1` and `9.9.9.9`. Host control uses the
  Tart guest agent and `tart exec`. One-job registration uses GitHub's
  just-in-time configuration. The verified Tart lists are:

  ```
  --net-softnet-block='@host,@peers,0.0.0.0/8,10.0.0.0/8,100.64.0.0/10,127.0.0.0/8,169.254.0.0/16,172.16.0.0/12,192.168.0.0/16,224.0.0.0/4,240.0.0.0/4,out proto tcp port 53,out proto udp port 53,in 0.0.0.0/0'
  --net-softnet-allow='out proto tcp 1.1.1.1/32 port 53,out proto udp 1.1.1.1/32 port 53,out proto tcp 9.9.9.9/32 port 53,out proto udp 9.9.9.9/32 port 53'
  ```

## Pilot stop record

Use this for [R1](../openspec/changes/archive/2027-01-02-add-resource-aware-runner-routing/tasks.md#one-slot-qualification) and [R2](../openspec/changes/archive/2027-01-02-qualify-studio-runner-concurrency/tasks.md#r2-two-slot-comparison) on Studio with the #89 build. Its `host run` lines carry
no time and `pressure` does not say which condition fired, so the pilot's
existing external loop records why it stops. Replace that loop's combined test
with `guard`. This adds no second monitor and changes no condition. Each live
step still needs its own approval.

`guard` reads three private paths and values from the loop: `LEDGER`, the host
agent's `ledger.json`, `HOST_LOG`, the file holding `host run`'s standard output,
and for a window `SWAP_START`, the output of `swap_used` when it opened. It also
requires `AI_PROJECT_MARKER`, literal text found in the local AI project's command
path. Set it privately in the loop and do not commit it. Without it, `guard`
reports `input-unavailable` and does not clear.

```sh
swap_used() {
  LC_ALL=C sysctl -n vm.swapusage | sed -n 's/.*used = \([0-9]*\.[0-9]*\)M.*/\1/p'
}

# guard preflight|window: prints nothing when clear. Returns 1 otherwise.
guard() {
  at=$(date -u +%FT%TZ) verdict=STOP bad=0
  [ "$1" = preflight ] && verdict=HOLD
  say() { echo "$at $verdict $*"; bad=1; }

  level=$(sysctl -n kern.memorystatus_vm_pressure_level) || level=
  case $level in
    1) ;;
    2 | 4) say "code=memory-level threshold=!=1 reading=$level" ;;
    *) say "code=input-unavailable input=memory-level" ;;
  esac

  swap=$(swap_used) || swap=
  if [ -z "$swap" ]; then
    say "code=input-unavailable input=swap"
  elif [ "$1" = window ]; then
    case $SWAP_START in
      '' | *[!0-9.]*) say "code=input-unavailable input=swap-start" ;;
      *) awk -v now="$swap" -v start="$SWAP_START" 'BEGIN { exit !(now > start) }' &&
        say "code=swap-growth threshold=>${SWAP_START}M reading=${swap}M" ;;
    esac
  fi

  case $(jq -r '.Recovering | if type == "boolean" then . else error("type") end' "$LEDGER" 2>/dev/null) in
    false) ;;
    true) say "code=ledger-recovering threshold=true reading=true" ;;
    *) say "code=input-unavailable input=ledger" ;;
  esac

  [ -n "$AI_PROJECT_MARKER" ] || say "code=input-unavailable input=ai-project-marker"

  # Match the whole command path: the LTX executable is named just "python".
  if procs=$(LC_ALL=C ps -axww -o pcpu=,rss=,comm=) && [ -n "$procs" ]; then
    printf '%s\n' "$procs" | AI_PROJECT_MARKER=$AI_PROJECT_MARKER LC_ALL=C awk -v at="$at" -v verdict="$verdict" '
      BEGIN { marker = ENVIRON["AI_PROJECT_MARKER"] }
      function see(label, rule) {
        n[label]++; limit[label] = rule
        if ($1 + 0 > cpu[label]) cpu[label] = $1 + 0
        if ($2 + 0 > rss[label]) rss[label] = $2 + 0
      }
      /[.]venv.*python/ { see("venv-python", "present") }
      marker != "" && index($0, marker) { see("ai-project", "present") }
      /Twinmotion/ { see("twinmotion", "present") }
      /ComfyUI/ { see("comfyui", "present") }
      /mlx/ { see("mlx", "present") }
      /Blender/ && ($1 > 5 || $2 > 1000000) { see("blender", "cpu>5|rss_kib>1000000") }
      END {
        for (label in n) {
          printf "%s %s code=ai-process name=%s threshold=%s count=%d max_cpu=%.1f max_rss_kib=%d\n",
            at, verdict, label, limit[label], n[label], cpu[label], rss[label]
          hit = 1
        }
        exit hit
      }' || bad=1
  else
    say "code=input-unavailable input=processes"
  fi

  # The supervisor's own reason is context, not one of the triggers above.
  if [ "$bad" = 1 ]; then
    last=$(grep '"event":"tick"' "$HOST_LOG" 2>/dev/null | tail -n 1)
    reason=$(printf '%s\n' "$last" | sed -n 's/.*"reason":"\([a-z ]*\)".*/\1/p' | tr ' ' -)
    [ -n "$last" ] || reason=unavailable
    echo "$at INFO supervisor_reason=${reason:-none}"
  fi
  return "$bad"
}
```

- **Preflight:** run `guard preflight` until it prints nothing. A `HOLD` is not a
  stop. In particular, wait out `ledger-recovering` and do not edit the ledger.
  Then set `SWAP_START=$(swap_used)` and dispatch.
- **Window:** call `guard window` from the existing loop at its existing
  interval. On the first nonzero return, append its lines to the private pilot
  record and run the existing drain first. Never stop or kill a job or guest.
- **Other stops:** the loop's conditions do not replace R1's and R2's. Record
  uncertain drain or cleanup, a failed or repeated check and the end of the
  window as they happen, with `date -u`.

The output holds fixed codes, UTC times and readings, never paths, arguments or
the marker.
`supervisor_reason` comes from the last `tick` line and has no time of its own,
so it says what the supervisor last reported, not why the loop stopped. If no
`STOP` line explains a stop, record it as unattributed.

## Apple guest gates

No Apple host driver ships, and no command starts an Apple guest. The tests in
`internal/supervisor` run against a fake host. They check admission, memory and
CPU charges, clone names and discard requests. They cannot show that a real guest
is isolated, clean or able to run a simulator.

Before activating Apple jobs, the operator runs these on the Studio host with a
private test repository. Record each as passed, failed or unrun. Activation needs
separate approval after all of them pass.

- **Image:** record the trusted image's digest, macOS, Xcode and simulator
  runtime versions.
- **Clean clone:** run two jobs in a row. The first writes markers to the home
  directory, workspace, DerivedData, caches and keychain. The second finds none.
  Its registration runs one job only. If the driver reports a second job on a
  clone, the supervisor alerts, lets it finish and then discards the clone. That
  alert fails this gate.
- **Leftovers:** with no job running or queued, create an isolated disposable
  clone under an unused managed guest name, idle and without a runner
  registration. The inventory lists it, the supervisor alerts, leaves it in place
  and starts nothing, and the driver refuses to start a guest under that name.
  Delete only that clone, then confirm that admission resumes. Do not interrupt a
  job or force a restart to make a leftover.
- **Isolation:** from inside a job, host files, shared folders, broker and GitHub
  credentials, signing keys, management sockets, the LAN and the host are all
  unreachable.
- **Builds and simulator:** an unsigned build and the simulator tests pass with
  10 GiB, then with 8 GiB. No signing identity is present.
- **Sizing:** measure VM overhead, peak memory, time until the runner listens
  (limit 5 minutes) and time until it takes a job (idle limit 60 seconds).
  Compare success rate, throughput and p95 completion time with 12 GiB on
  identical jobs.
- **Sharing:** run Apple and Linux guests together. Both stay within the host
  budget, and deleting a clone returns its memory.
- **Rollback:** set the macOS guest cap to 0 and restart the supervisor process,
  not the host or a guest. Keep the `apple` profile defined: a lease that names
  an unknown profile is rejected whole, Linux jobs included. Running jobs
  finish, unused Linux listeners are replaced after a fresh lease, and queued
  Apple jobs wait without paid fallback.

### Studio Linux handoff trial

This operator-only test runs a real supervisor with one Linux slot, held by a
fresh Tart clone, without connecting to GitHub Actions. It is built only with
the `tarttrial` tag and leaves the Studio driver disabled.

#### Preflight

The preflight starts nothing and needs no Tart. It reads `sysctl` and
`vm_stat`, and fails on any error, on memory pressure above normal or with less
than 6400 MiB available: 4096 MiB for the guest, 256 MiB assumed overhead and a
2048 MiB assumed margin.

```sh
go test -tags tarttrial -count=1 -run '^TestTartPreflight$' -v ./internal/linuxhost
```

The trial runs the same check before it starts, before each clone, again after
the clone right before `tart run`, and before it resumes from the first job's
drain. A denial after the clone leaves it stopped in the home.

#### Trial

Use a dedicated temporary Tart home whose `vms` directory contains only a
stopped local Debian 13 arm64 base named `proof` with two CPUs and 4096 MiB
RAM. Prepare it with the Studio guest recipe and a fake runner. The unprivileged guest agent runs as
`admin`. The helper at `/usr/local/libexec/zerobill-handoff` accepts
`dummy` on standard input. The fake runner checks its input and that it cannot
read the original, writes exactly `passed` and a newline as `runner` to
`/tmp/handoff-passed` with mode 0644, then waits eight seconds.

Every VM process on the Mac must belong to a guest the trial can identify.
List the name of each running Lima VZ instance in `ZEROBILL_TART_TRIAL_LIMA`,
separated by spaces, or leave it unset when none runs. The names are looked up
in `~/.lima` only, and each instance needs its disk at `<name>/disk`. Any other
VM, including another Tart VM, stops the trial. The test reads the named guests'
processes and open disks with `ps` and `lsof` and sends them no command. Set
`TART_HOME` to a resolved path, as `pwd -P` prints it: a symbolic link is
refused.

Use reviewed binaries on a trusted PATH. The trial used Tart 2.43.0, Softnet
0.26.0 and Tart Guest Agent 0.16.0. Obtain operator approval for the guest
and privileged networking first. Softnet changes the Mac's Internet Sharing
DHCP preferences. Record the original settings and plan restoration before
running. Use an isolated test host with no other VM manager controlling the
test guests. The filter assumes private host and LAN addresses. Do not
use this test to qualify public host addresses or IPv6.

```sh
TART_HOME=/absolute/path/to/trial-home ZEROBILL_TART_TRIAL=dummy \
  ZEROBILL_TART_TRIAL_LIMA="instance-one instance-two" \
  go test -tags tarttrial -count=1 -run '^TestTartHandoff$' -v ./internal/linuxhost
```

For each of two jobs on the same slot, the trial:

1. accepts a signed lease, and the supervisor clones and boots the guest
2. once the guest listens, checks again that the home holds only `proof` and
   the running clone, and that its state, disk and VM process match, then sends
   the dummy input, which stands in for GitHub's assignment
3. drains while the job runs, and offers the next job, which must not start
4. waits for the release receipt, which must not come while the clone exists
5. resumes, after the preflight, and runs the next job

It ends drained, with no guest in the ledger and only `proof` in the home.

Demand, the repository and the assignment are synthetic. So are the CPU count,
the service latency and the watchdog heartbeat, and no autostart or disk
throughput is read. Memory, swap, pressure and the boot session are read for
every sample. The clone's memory is never read or added back. A receipt here
says that the supervisor's inventory shows no guest, not that the Mac's memory
returned. The trial does not test registration, withdrawal of a listener or an
AI workload. Swap that grows between two samples closes admission for longer than
the trial waits, so it fails.

The test [identifies the VM processes](studio-vm-identity.md) before each clone,
while the clone runs and before deleting it. The named Lima guests must keep the
same PIDs and the running clone's disk must be open in exactly one more VM
process. After `tart run` exits, `kill(pid, 0)` must answer `ESRCH` for that
process, the other VM processes must be the named guests' alone, and the clone's
disk must still be the same regular file, by device and inode, as when it was
cloned. Only then is the clone deleted. A mismatch before the input leaves the
clone running without it, and one after shutdown leaves it stopped.

The test checks the result before shutdown because both success and failure
power off the guest. It deletes each successful clone after Tart reports it
stopped. It never forces a guest off, and its ledger is removed when it exits. A
clone left in the home stops the next run. On failure, inspect the clone and
its processes before cleanup. Never send a second input to that clone. Remove temporary privileges
and restore the recorded DHCP settings even on failure. Keep the existing
runner pool in service until the separate admission and isolation checks pass.

### Studio Linux assignment trial

This operator-only test gives the same supervised Tart slot one real job from a
dedicated private repository. It is built only with the `tarttrial` tag, leaves
the Studio driver disabled and changes no routing variable. Keep a separate Tart
home from the dummy trial. The dummy base still uses a fake runner and must not
receive a registration.

#### Guest

Prepare a stopped Debian 13 arm64 base named `proof` with two CPUs and 4096 MiB
RAM, the same helper, path unit, service, accounts and Tart Guest Agent 0.16.0 as
the dummy recipe. Install the official Linux ARM64 Actions runner in
`/opt/actions-runner` and leave its `run.sh` in place. Set the guest resolver to
`1.1.1.1` and `9.9.9.9`. Do not install sudo, swap, host mounts or a registration.
Start clones with `--net-softnet` and the Softnet lists in the dummy trial.

The reviewed workflow must request only the trial label. From inside the job,
as the unprivileged runner, it must fail to reach the host, the LAN and IPv6,
then write exactly `passed RUN ATTEMPT SHA` and a newline as `runner` to
`/tmp/handoff-passed` with mode 0644. `RUN` and `ATTEMPT` are the decimal GitHub
run and attempt, and `SHA` is the commit. After that write, keep the job running for 45 seconds. The trial polls
GitHub every ten seconds and must see the assignment both before and after
the drain request.

For Debian 13, install `libicu76` and check `bin/Runner.Listener --version`
from a directory writable by the runner. Enable DHCPv4 on the clone's Ethernet
interface with systemd-networkd and set `UseDNS=no` under `[DHCPv4]`. Check the
resolver and HTTPS access to GitHub from a clean clone before queueing work.
Attach setup files on a read-only disk during provisioning only. A tar archive
preserves long package names on an ISO.

On 1 January 2027 one private job passed on a 4 GiB clone. GitHub showed it
running on both sides of the drain request. The supervisor withheld release
until the job passed, the registration disappeared and the clone was deleted.
The slot reopened empty after 82 seconds. Host available memory measured
20,425 MiB before and 20,382 MiB after. This single run does not establish
performance under load or exercise a withdrawal race.

#### Run

Build the test binary first. Running it through `go test` loses the stdin pipe.
Pipe a short-lived installation token scoped to the trial repository directly
to the binary. The test reads credentials only from a pipe or socket. Queue exactly
one first-attempt push of the reviewed workflow, with that job alone and no
existing runner. The repository, workflow blob SHA, commit, run, job, owner ID,
label and host name are required settings. The host name is the runner prefix,
so `studio` registers `studio-zb-1`.

```sh
# Use a private temporary directory outside the Tart home.
(
trial_dir=$(mktemp -d) || exit 1
trap 'rm -f "$trial_dir/assignment.test"; rmdir "$trial_dir"' EXIT
go test -c -tags tarttrial -o "$trial_dir/assignment.test" ./internal/linuxhost || exit 1
# Replace the placeholder with the restricted installation token issuer.
issue_trial_installation_token | TART_HOME=/absolute/path/to/assignment-home \
  ZEROBILL_TART_TRIAL=assignment \
  ZEROBILL_TART_TRIAL_LIMA="instance-one instance-two" \
  ZEROBILL_TART_TRIAL_HOST=studio \
  ZEROBILL_TART_TRIAL_REPO=owner/name \
  ZEROBILL_TART_TRIAL_OWNER_ID=1 \
  ZEROBILL_TART_TRIAL_REPO_ID=1 \
  ZEROBILL_TART_TRIAL_LABEL=trial-label \
  ZEROBILL_TART_TRIAL_WORKFLOW=.github/workflows/trial.yml \
  ZEROBILL_TART_TRIAL_WORKFLOW_SHA=reviewed-blob \
  ZEROBILL_TART_TRIAL_HEAD_SHA=commit \
  ZEROBILL_TART_TRIAL_RUN_ID=1 \
  ZEROBILL_TART_TRIAL_JOB_ID=1 \
  "$trial_dir/assignment.test" -test.run '^TestTartAssignment$' -test.v -test.timeout=20m
)
```

The trial boots one clone, registers one just-in-time runner, passes the
configuration on standard input, and drains only after GitHub shows that job in
progress on that runner. It requires the drain to stay held while the same job
is still in progress, then a release receipt after GitHub shows the job passed,
the runner gone and the clone deleted. It resumes only onto an empty queue and
ends with no guest in the ledger.

For a two-job trial, use two reviewed push branches with distinct trial labels
and the same workflow path. Set the second job's `SECOND_LABEL`,
`SECOND_WORKFLOW_SHA`, `SECOND_HEAD_SHA`, `SECOND_RUN_ID` and `SECOND_JOB_ID`
with the same `ZEROBILL_TART_TRIAL_` prefix. Include Colima in the inventory
with `ZEROBILL_TART_TRIAL_COLIMA` if it is running in its separate Lima home.
The test offers the second job during the drain, confirms it stayed queued
through the first guest's release and starts it only after resume. It requires
both disposable runners and clones to be gone at the end.

On 1 January 2027 the two-job trial passed in 167 seconds on one Studio slot.
The first job completed while the drain was active, and the second passed
after resume. Host available memory was 15,696 MiB before the trial and
15,742 MiB at the drain receipt. Both registrations and clones were removed.
This exercised the supervised active-job path with two real GitHub jobs.

A later isolated controller and host-driver run offered the first queued job
and booted its clone. The VM census changed during collection, and the host
refused registration handoff without a fresh sample. No runner registered.
The test job was cancelled and the existing routes and runners were restored.
The fix retries one complete census after an observed transition and waits for
a fresh sample before registration.

The isolated driver retest on 1 January 2027 used the actual Studio-only
controller and host agent. The controller started one job on demand. The
local drain held the first guest's charge while the job ran. A second job
joined the queue during the drain and stayed queued until resume. The first
job passed and its registration and clone were gone before the drain
receipt. The second job passed after resume and the slot returned to zero.
Brief GitHub read failures kept the slot charged and cleared on later
reads. The existing CI runners and routing were restored after the trial.
This qualifies the single-slot active-job sequence. It does not measure
the production effects of concurrency, unannounced pressure or AI load.

It does not withdraw a registered listener, race dispatch against removal, or
activate production routing. On failure, inspect the clone, remove any leftover
runner in GitHub, and do not send a second configuration to that clone. Remove
temporary privileges and restore the recorded DHCP settings even on failure.
