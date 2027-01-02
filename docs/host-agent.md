# Host agent

`zerobill host` is the host's end of the [controller](controller.md). It is
disabled by default. **`host run` starts no guest unless the config also sets
`start_guests: true`**: without it, it checks the config and then fails.
The [Studio trial](testing.md#studio-linux-assignment-trial)
verified a single disposable guest. Studio waits for a registered runner to
finish. An idle listener can delay an AI drain indefinitely. Keep the service
disabled until the operator approves it and the [activation checks](#before-activation)
pass. The separate [`host control serve`](#control-sockets) command can start and stop its unit.

## Commands

```sh
zerobill host init     /etc/zerobill-host/host.yaml
zerobill host watchdog /etc/zerobill-host/host.yaml
zerobill host run      /etc/zerobill-host/host.yaml
```

| Command | Today |
| --- | --- |
| `init` | Checks the config and every file it names, then writes an empty `ledger.json`, `slots.json` and `runners.json`. It refuses if any of them exists. |
| `watchdog` | Writes a heartbeat every five seconds until `SIGINT` or `SIGTERM`. It reads this host's boot identity and no key. It exits on the first failed heartbeat. |
| `run` | Without `start_guests`, checks the config and each owner's token file, then exits with status 1. It opens no state, socket or connection and sends nothing to GitHub, so the controller sees the host as not connected. |

Run `watchdog` in a process of its own, as the same user as `run`. Its service
manager should restart it.

`init` checks nothing on the host beyond the named files. Run it only while no
slot holds a guest and no controller lease is outstanding. Do not delete a state
file to get past an error.
A [held repository stays held](testing.md#a-held-repository-stays-held): no
command clears the hold or rebuilds a record.

`host control init|serve` is the privileged end of one unit slot and reads no
config. See [control sockets](#control-sockets).

## Config

Every command above requires `enabled: true`. Unknown settings are errors, paths are
absolute and nothing that needs calibration has a default.

```yaml
enabled: true
# start_guests: true          # Casa or isolated Studio, off by default: lets run register runners and start guests
host: casa                     # casa or studio
controller: 10.0.0.2:7443      # literal private IP, named by its certificate
controller_certificate: /etc/zerobill-host/controller.crt
certificate: /etc/zerobill-host/casa.crt
key: /etc/zerobill-host/casa.key
state: /var/lib/zerobill-host  # mode 0700
launcher_public_key: /etc/zerobill-host/launcher.pub   # optional, see below
label: zerobill-shared         # the controller's shared label
profile: standard              # the one size its jobs get
credential_dir: /run/zerobill-host   # unit slots; mode 0700, memory-backed
owners:                        # one or two
  - id: 12345                  # numeric GitHub owner ID
    login: example-org
    token_file: /etc/zerobill-host/example-org.token
    signing_public_key: /etc/zerobill-host/owner.pub
    infrastructure_label: example-infra   # optional, must differ from label
    repositories:
      - id: 67890              # numeric repository ID
        name: example-org/example-app
        workflows:             # reviewed blob SHAs
          .github/workflows/ci.yml:
            - 0123456789abcdef0123456789abcdef01234567
profiles:
  standard:
    memory_mib: 2304
    cpus: 1
    overhead_mib: 256          # measured cost on top of the guest
    overhead_cpus: 0
slots:                         # one on casa; one to three on studio
  - {unit: zerobill-slot1.service, profile: standard}
systemctl: /usr/bin/systemctl  # unit slots; add user_units: true for user units
# limactl: /opt/homebrew/bin/limactl   # instance slots
# lima_base: zerobill-base
shared_mib: 2560               # ceiling over all managed guests, required on casa
# conservative_accounting: true  # studio only, off by default
# background_vm:                 # needs conservative_accounting, off by default
#   name: example                # a Lima VZ instance that is no slot
#   lima_home: /Users/ci/.lima   # the home limactl lists the slots from
#   autostart: io.lima-vm.autostart.example  # its autoStartedIdentifier
#   cpus: 4                      # as limactl lists it
#   memory_mib: 8192
#   overhead_mib: 2048           # measured, on top of memory_mib
#   overhead_cpus: 1
#   disk_device: 16777230        # stat -f '%d %i' <lima_home>/<name>/disk
#   disk_inode: 123456
calibration:                   # measure these; the values here are examples
  os_margin_mib: 2048
  service_url: http://127.0.0.1:8080/healthz   # the protected service
  service_limit: 500ms
  service_recover: 250ms
  horizon: 2m                  # one guest's boot plus drain time
  declared_growth_mib: 0
  memory_stall: {elevated: 5, severe: 20}      # Linux
  io_stall: {elevated: 10, severe: 40}         # Linux
  # disk_mbps: {elevated: 200, severe: 600}    # macOS
```

- The number of slots is the guest cap. A slot takes its memory and CPUs from
  its profile, which must be `profile`. No runner is registered for another size.
  A unit slot names a `.service` unit.
- A unit slot can also name `control`, the absolute path of its
  [control socket](#control-sockets). Without it, nothing changes.
- With `shared_mib`, every profile's `memory_mib` plus `overhead_mib` must fit
  it once for each slot.
- `label`, `profile` and every owner field except `signing_public_key` are
  spelled and checked as in the
  [controller's config](controller.md). Give both the same values, apart from
  `token_file`. No two owners may share a login, ID, token, signing key or
  repository.
- `token_file` holds that owner's token. The driver registers and removes runners
  with it, so it needs Metadata, Actions and Contents read and Administration
  write on the enrolled repositories. Give the host its own token, not the
  controller's.
- The driver hands each unit its registration as `<credential_dir>/<unit>.jit`,
  so the installed unit must read it from there. The directory must exist
  before `init` and `run`, also after a reboot empties `/run`.
- For Lima slots the driver looks for Lima autostart entries in
  `~/Library/LaunchAgents` and `/Library/LaunchDaemons`. Run the agent as the
  user that owns the instances.
- [`conservative_accounting`](studio-attribution.md#what-the-option-does) needs
  `host: studio`, no `shared_mib` and macOS. It makes the meter run `lsof` to
  [identify running VZ guests](studio-vm-identity.md#how-the-meter-uses-it). It
  holds starts with the reason `unaccounted` while the meter cannot tie every VM
  to a slot, such as while a guest boots or an unrelated VM runs. A guest on its
  way out holds them too, as `attribution` or `releasing`, until no VM runs. To
  roll back, remove the setting and restart `run`. Accepted jobs keep running and
  their charges stay. Idle listeners are withdrawn, as after any restart.
- [`background_vm`](studio-attribution.md#a-declared-background-vm) reserves
  capacity for a Lima VM outside CI. With Tart you can also declare
  `additional_background_vm` in a separate Lima home. Use the same fields
  for each. Set `no_autostart: true` instead of `autostart` when the VM has
  no autostart identifier. Lima slots stay observation only.
- [Casa has stricter limits](#casa-shares-its-ceiling), which every command but
  `watchdog` enforces.
- `service_url` must use a literal loopback or private IP and a port.
- `key` and each `token_file` must be mode `0600` or stricter. The config,
  certificates and public keys must not be writable by others. All belong to this
  user or root.
- Public keys are PEM `PUBLIC KEY` blocks with an Ed25519 key, one for each owner
  and one for the launcher:

  ```sh
  openssl pkey -in signing.key -pubout -out owner.pub
  ```

- `state` and `credential_dir` must each be a directory only this user can
  enter, reached through no symlink. A state or credential file that is a
  symlink, has a second name or is writable by others is an error.

The state directory holds `ledger.json`, `slots.json`, `runners.json`,
`heartbeat`, `drain.sock` and their lock files. The locks allow one `run` and
one `watchdog` for each directory. Point every host process at the same
directory: two directories give two writers that do not see each other.

## Control sockets

```yaml
slots:
  - {unit: zerobill-slot1.service, profile: standard, control: /run/zerobill-control/slot1.sock}
```

A slot with `control` is started and released through that socket. The host
never runs `systemctl start` or `stop` on its unit, but still reads it with
`systemctl show`. `init` and `run` refuse a control unless the slot names a
system unit (no `instance`, no `user_units`), the path is absolute and no other
slot names it. Drain the slot before you add, change or remove `control`.

The other end is two commands on a Linux host, both run as root:

```sh
zerobill host control init  UNIT STATE   # once, while UNIT is idle
zerobill host control serve UNIT STATE   # only from the socket's service
```

`UNIT` is the slot's system unit. `STATE` is a clean absolute path to its state
file, on storage that survives a reboot, in an existing directory with mode
`0700` that root owns. `init` refuses to replace the file and `serve` never
creates it. Losing it forgets every generation seen, so a late start could run.

`serve` takes one connected Unix stream socket as file descriptor 3, checks
`LISTEN_PID` and `LISTEN_FDS=1`, answers one `start zb-N` or `release zb-N` line
and exits. It never listens. It exits with status 1 when it refuses or cannot
tell whether `systemctl` acted. An example for one slot, which ZeroBill does not
install:

```ini
# zerobill-control-slot1.socket
[Socket]
ListenStream=/run/zerobill-control/slot1.sock
Accept=yes
SocketUser=root
SocketGroup=zerobill-host
SocketMode=0660

[Install]
WantedBy=sockets.target

# zerobill-control-slot1@.service
[Unit]
CollectMode=inactive-or-failed
[Service]
ExecStart=/usr/local/bin/zerobill host control serve zerobill-slot1.service /var/lib/zerobill-control/slot1/state.json
```

```sh
install -d -m 0700 /var/lib/zerobill-control/slot1
zerobill host control init zerobill-slot1.service /var/lib/zerobill-control/slot1/state.json
systemctl daemon-reload
systemctl enable --now zerobill-control-slot1.socket
```

Enable only the socket at boot. Keep the job unit disabled. Preserve the host
ledger and control state together across restarts. A fresh ledger starts at
`zb-1`, which old control state can refuse. For a replacement, drain every
slot, stop the old host and sockets, wait for all service instances and
queued requests to finish and verify the units are idle. Retire the old
writers and keep their state for rollback. Use a new socket path and fresh
control state with the new ledger so delayed requests cannot reach it.

These parts are native to systemd:

- **Socket activation.** `Accept=yes` runs one process per connection, so
  ZeroBill has no listener or long-running root process.
- **Access control.** The socket's ownership and mode alone decide who may ask.
  `serve` does not check who connected, and systemd's default `SocketMode` is
  `0666`. Make `zerobill-host` a dedicated group with only the trusted host
  agent's user in it. Keep the socket owned by `root`, so that user cannot
  `chmod` it open to guests, and keep its parent directory owned by `root` and
  writable by no one else. Never mount the socket or its directory into a guest.
- **Failed instances.** `CollectMode=inactive-or-failed` unloads an instance
  that exited with status 1.

systemd's `StopUnit` takes only a unit name and a job mode, so it cannot stop
one generation of a unit. The command keeps that
[generation guard](../internal/linuxhost/control.go) in `STATE` instead.

Limits:

- `serve` always runs `/usr/bin/systemctl` and reads
  `/proc/sys/kernel/random/boot_id`.
- A `start` or `stop` that `systemctl` never confirmed refuses new starts until
  the host reboots and the unit is idle.
- A unit with `StopWhenUnneeded=yes` helpers counts as idle only once each one it
  `BindsTo=`, at any depth, has stopped and none it directly `Wants=` has a job
  queued or is changing state. Until then the slot stays held. A wanted helper
  may stay active, as a refused start can leave a socket. Helpers named only in
  `Requires=` are not checked.
- A helper must serve one slot. Sharing it between units is not supported:
  another unit can keep it active, which holds this slot.
- Nothing checks that a slot's `control` is the socket of its own unit. Give
  each slot its own socket, service and state file.
- Nothing in ZeroBill connects to the socket unless the host's config sets
  `start_guests`. No run on a real host with a CI runner has a recorded result.

## Casa shares its ceiling

Casa has two slots under one 5120 MiB ceiling. In the pilot, `zerobill` manages
one of them. The other runs infrastructure that no supervisor charges or sees,
so the config is rejected unless:

- `slots` lists exactly one slot,
- `shared_mib` is between 1 and 2560, half the ceiling, and
- every profile's `memory_mib` plus `overhead_mib` fits within `shared_mib`,
  including a profile no slot uses.

This is conservative on purpose: the managed slot never borrows memory the other
slot leaves idle. These checks limit only what `zerobill` commits. They do not
cap the other slot, so the operator has to hold it to the remaining memory.
`studio` has none of these three limits.

The controller also counts queued and running infrastructure jobs. With exactly
one configured and open slot and a `shared_mib` between 1 and 2560, it
[takes the first one to be on the outside runner](controller.md#one-managed-casa-slot),
so the managed slot stays open. From the second, the managed slot gets nothing
new and its unused listener is left out of the next lease. While the count is
unknown, Casa gets nothing new.
[`TestTheFirstInfrastructureJobLeavesTheOnlyManagedCasaSlot`](../internal/dispatch/dispatch_test.go)
covers the first and second job. In the pilot, at most four shared jobs can
therefore overlap, three on Studio and one on Casa, plus one infrastructure job
outside the supervisor. It cannot run five shared jobs. A job on Casa needs a
`job_memory_mib` no higher than the profile's `memory_mib`.

## What `run` does with `start_guests`

The tests in [`internal/hostagent`](../internal/hostagent) run this path with the
real supervisor, Linux adapter, meter, watchdog process, controller link and
drain socket over a fake machine. The `OpenGuests` tests add the real registrar
and the pinned SDK against a fake GitHub. The command takes this path only with
`start_guests: true`. Studio also requires `conservative_accounting: true`,
`limactl` for inventory and a dedicated Tart home instead of `lima_base`.
For example, set `tart: {path: /opt/bin/tart, home: /private/ci/tart, base: clean}`.
Set the service’s `TART_HOME` to the same resolved directory. Keep only the
stopped Linux base and the configured slot clones there. All must match the
profile’s CPU and memory. Stop other Lima guests and disable their autostart
except for the declared background VM.

The driver uses the [trial’s](testing.md#studio-linux-assignment-trial)
IPv4 Softnet rules and passes the registration through standard input. It
charges each running guest in full. A drain stops admitting new guests. If a drain interrupts
registration before handoff, Studio uses the existing SDK withdrawal only
for an idle, offline runner with no recorded job and a saved unconfigured
listener. It checks GitHub again before releasing the slot. Once a guest
may have received its configuration, Studio waits for it to finish and
deregister. An idle registered
runner can hold the drain open. Studio checks the original disk, deregistration,
process exit and a fresh zero reading before deleting the clone. If the agent
restarts or loses proof, keep the slot unavailable and reconcile the VM and
GitHub job manually. After a restart, the host leaves an existing clone
untouched. Once the operator removes it, the host checks the inventory and
open disks again before releasing the slot. The [isolated controller retest](testing.md#studio-linux-assignment-trial)
verified active-job drain and resume on one slot.

`OpenGuests` connects the config to the
[registrar](testing.md#registrar-limits) and the Linux adapter:

- One owner entry gives the supervisor, the adapter and the registrar the same
  repositories.
- Casa uses [SDK withdrawal](sdk-withdrawal.md). Studio Tart guests use
  completion-only drain after handoff. Neither path sends the REST `DELETE` that forces a
  removal.
- The registrar
  [checks the job GitHub assigned](testing.md#check-after-assignment) and holds
  a repository whose work it cannot verify. It cannot stop that job.
  To find assignments it reads one page of workflow runs first. If fewer than
  100 distinct runs account for the entire history, it checks the unfinished
  runs directly. Otherwise it also reads the five status lists so an older
  rerun cannot disappear behind newer runs. Queue admission uses the same shortcut for one
  repository without an infrastructure label. Multi-repository and
  infrastructure scans still check all five lists.
- Opening it contacts nothing. On exit the adapter ends its background launches
  before the registrar closes.
- A registration in flight holds its owner's turn, so a tick, and with it
  `SIGTERM`, can wait up to 10 seconds.
- A lost answer to a registration, from a shutdown or the network, can leave a
  runner that GitHub made and ZeroBill never identified. Its slot stays charged
  until the operator removes that runner in GitHub.

`run` itself behaves as follows:

- It takes the registrar record, slot record, ledger and socket locks before it
  reaches anything else.
- It measures and ticks every five seconds, whether or not the controller
  answers. It takes no lease and gives no drain receipt before 30 seconds of
  history. A drain of an empty host takes its
  [receipt samples early](local-drain.md#what-a-receipt-means).
- With `launcher_public_key`, it serves `drain.sock` for the
  [local drain](local-drain.md). Without it, no socket exists. macOS limits the
  socket path to about 100 bytes.
- It writes one JSON line when what it reports changes: `running`, `tick`,
  `controller_lost` and `stopped`, each with `held`, the guests still charged.
  A `tick` refused for [memory](#memory-refusals) also shows the figures.
- On `SIGINT` or `SIGTERM` it finishes the tick in progress, closes the socket
  and exits. **It leaves every guest as it is**, so an idle listener stays
  registered with nothing watching the host and can still take a job. Drain and
  check for `held: 0` before you stop it. A second signal ends the process at
  once.

### Memory refusals

A `tick` with `"reason":"memory"` carries `memory`, in MiB, when the sampled
memory ran out. A profile or shared-ceiling refusal carries none.

```json
{"event":"tick","reason":"memory","memory":{"available_mib":15000,"resident_mib":0,"os_margin_mib":2048,"growth_mib":6000,"committed_mib":4352,"request_mib":4352},"held":1}
```

The guest needs `request_mib` to fit in
`available_mib + resident_mib - os_margin_mib - growth_mib - committed_mib`. In
the example 2600 MiB are left, and without the growth the guest would fit.

- `resident_mib` is the committed guests' memory added back. Conservative
  accounting adds nothing for a guest it cannot read.
- `growth_mib` is the larger of the declared and the
  [forecast](hostmeter.md) growth, plus each background VM's `memory_mib` and
  `overhead_mib` from the config. Subtract those: a rest above
  `declared_growth_mib` is forecast.
- The forecast does not say whose memory rose. A guest booted within the
  horizon and its history can be all of it.

A later tick that differs only in the figures writes nothing, so a held refusal
shows those of the first tick that had them. A refusal that gains or loses
figures writes a new line. A restart of `run` prints them again but also loses
the history behind the forecast.

## Not wired yet

| Missing | What it has to supply |
| --- | --- |
| Casa on its own | The [controller](controller.md#job-memory) offers nothing until both hosts have shown their guarantee. So `start_guests` on Casa alone gets no job unless the controller is [Casa-only](controller.md#casa-only). |
| Listener fence | A `linuxhost.Fence`. [None can be written](withdrawal.md) for an idle runner from outside the guest. Casa uses [SDK withdrawal](sdk-withdrawal.md), whose live checks are open. Studio waits for completion. |
| Operator retry | Nothing calls `supervisor.Retry`, so a job blocked after three starts needs a rerun. |
| Apple guests | No driver exists, so the macOS cap is zero. |

## Before expanding a pilot

1. Count recent runs by event for the candidate repository. Trace a busy
   workflow from its trigger to the runner label. Check every other workflow
   that reads the same variable. A manual test cannot qualify pull requests.
2. Check the [native client decision](native-feasibility.md) against the current
   release. Repeat a trial only if the relevant capability, workload or evidence
   changed. Keep unsupported events on their working routes.
3. Save the current route and slot configuration. Verify free capacity,
   spending blocks and rollback before granting access. Before dispatch,
   compare the repository ID, workflow paths and reviewed blob hashes on
   both the controller and the host. A mismatch can leave a job queued
   even after the controller offers it. Use one repository
   and one guest first. Verify the actual runner, job result, deregistration,
   memory return and AI drain. A variable change only affects future jobs.
4. Check the CPU budget before increasing the slot count. Subtract the
   measured busy cores and each background VM’s configured CPUs and overhead
   from the host total. Divide the remainder by the guest CPUs plus overhead
   and round down. Two slots at three cores each need six available cores.
   A configured slot count alone says nothing about overlap.
5. Change one thing at a time. Test two slots before three on the same
   workload. Measure overlap, queue time and local impact. Restore the prior
   settings after each trial. Stop expansion if any job is stranded, cleanup
   is uncertain or the performance limits fail.

## Before activation

Activation needs operator approval and these checks:

- the [SDK withdrawal checks](sdk-withdrawal.md#before-activation) for Casa,
- proof that a Casa guest is kept off the host and the LAN,
- the [guest gates](testing.md#linux-guest-gates),
- the [measurement checks](hostmeter.md#before-activation) and calibration on
  each host,
- the [drain checks](local-drain.md#before-activation),
- service definitions that restart the watchdog and keep guests from starting on
  their own, and
- the [controller canary](controller.md#before-a-live-canary).
