# Host measurements

`internal/hostmeter` implements `linuxhost.Meter` for a Linux host with systemd
unit slots and a Mac with Lima or Tart slots. It reads files, runs listing
commands and sends one request to the protected service. It starts, stops and
changes nothing. It has only run against fixtures.

A value it cannot read is never reported as zero. It becomes a failed
collection, a slot left out of `ResidentMiB`, or a zero `Watchdog`, and each of
those stops new starts. [A failed probe](#a-failed-probe) is handled apart from
these.

## Wiring contract

Build the meter with `New`. On a real host, pass `linuxhost.Exec`, `ReadFile`,
`HTTPProbe(url)` and `time.Now` as its readers, and give it the same slots and
program paths as `linuxhost.Config`.

Every five seconds, call `Collect` and then `supervisor.Tick(ctx, time.Now())`
from the same loop. `Sample` returns the last collection, dated when it began.
The supervisor rejects an observation dated after the time passed to `Tick`, so
measuring inside `Sample` would always look stale. It also rejects one that turns
15 seconds old while it reads the host. The host agent also does this early
while a [drain of an empty host](local-drain.md#what-a-receipt-means) waits.

`hostagent.Run` in `internal/hostagent` is that loop, beside the controller
connection. It collects and ticks whether or not the controller answers, ticks
after a failed collection too, and never overlaps ticks. A tick has 10 seconds
for its host and GitHub calls. On cancellation the loop finishes the tick in
progress and leaves every guest as it is, so idle listeners stay registered with
nothing watching the host. `zerobill host run` calls it only with `start_guests`.

`Sample` returns an error until there are 30 seconds of unbroken history, after
a collection that could not read something, and once a collection is 15 seconds
old. A reboot, a sleep, a clock step or a 15-second gap starts the history
again. The supervisor treats the error as a stale host and withdraws unused
listeners, which includes the first 30 seconds after its own restart. Running
jobs are not touched.

`Gaps` says why a slot or the watchdog is unproven, and which probe failure a
sample reports.

## A failed probe

A probe that returns an error, or has not answered when the collection's 10
seconds are up, says the protected service is unhealthy. `Collect` returns the
error. `Sample` still returns the measurement, with `supervisor.Unanswered` as
its `ServiceLatency`. The supervisor treats that as pressure under any configured
limit:

- The next `Tick` shuts admission with the reason `pressure`, not `stale`, and
  withdraws unused listeners. Running jobs are not touched.
- Stopped guests still release their memory while the probe keeps failing.
- The supervisor's ledger keeps the pressure across restarts. It reopens one
  slot after three continuous healthy minutes, then one more per window. A
  restart or a gap in the evidence starts the current window again.

So that a later good probe cannot hide a failure, the meter keeps reporting it
until 15 seconds after `Sample` first returned it. That includes a failure
during the first 30 seconds: a service that starts after the meter costs one
recovery window.

A probe that never ran because the other readings used up the time, and a
collection the caller cancelled, do not count as probe failures.

## Watchdog

`OpenWatchdog` and `Beat` are for a separate process, run as the same user as
the supervisor, that beats every five seconds. `Sample` reads the heartbeat each
time and sets `Watchdog` only when all of these hold:

- Another process still holds the lock beside the heartbeat file.
- The beat names the current boot and carries another process ID than the
  meter's.
- The beat is under 15 seconds old and at most 5 seconds ahead.
- The file is a regular file that only its owner can write.

The lock drops when the watchdog process exits, so a dead watchdog is noticed
before its last beat ages. A hung one is noticed after 15 seconds. The watchdog
proves only that it is alive. It does not check or stop guests.
[`zerobill host watchdog`](host-agent.md) runs it.

## What is measured

| Sample field | Linux | macOS |
| --- | --- | --- |
| Boot | `/proc/sys/kernel/random/boot_id` | `sysctl kern.bootsessionuuid` |
| Available memory | `MemAvailable` | a lower bound from `vm_stat`, [described below](#available-memory-on-macos) |
| Swap in use | `SwapTotal` less `SwapFree` | `sysctl vm.swapusage` |
| Pressure | PSI `some avg10` for memory and IO | `kern.memorystatus_vm_pressure_level`, and disk MB/s from `iostat` |
| CPUs | `/proc/stat` between two collections, less the slot units' `cpu.stat` | the second sample of `top -l 2` |
| Service latency | one timed probe | one timed probe |
| Growth | see below | see below |

`GrowthMiB` takes memory in use outside proven slot memory, subtracts its lowest
value in the last five minutes, and projects that rise over `Horizon`. It is
never less than `DeclaredGrowthMiB`. A one-off rise stays in the forecast until
it leaves the five-minute history.

`CPUs` is the host's logical CPUs less the cores in use outside the slots,
rounded up. Use of 0.1 core or less above a whole number is ignored.

## Available memory on macOS

The meter counts these `vm_stat` pages, rounded down to whole MiB:

```text
free + max(speculative, file-backed - active) + purgeable
```

XNU's file-backed count includes active file cache, and `vm_stat` does not split
it from inactive. The meter assumes every active page is file cache in use, up to
the whole file-backed count. Speculative pages are unused, file-backed and left
out of the free count, so they are the least the second term can be. They are
never added to it twice.

A collection fails instead of reporting a figure when:

- One of those five counters is missing, cut off or listed twice.
- The page size is neither 4096 nor 16384 bytes.
- A counter or the result is larger than `hw.memsize`.
- Speculative pages outnumber file-backed pages.

The counters are not one atomic snapshot, so the supervisor's OS margin still
applies. [Studio memory attribution](studio-attribution.md) has the sources.

## When a slot's memory is reported

With [Tart](host-agent.md#what-run-does-with-start_guests), the meter checks
the VM inventory before and after matching open disks. A running clone
costs its full profile. An unknown VM invalidates the sample. The following
Lima rules apply when no Tart home is configured.

On Linux, a unit reads zero only when systemd reports it loaded under that name,
inactive or failed, with no control group and no queued job. A unit with a
control group reports its anonymous, shared and unreclaimable kernel memory,
without file cache, and at least 1 MiB while the group holds anything. The
reading is dropped if the unit's invocation or control group changes while it is
read.

On macOS, a running instance is never reported, because macOS does not say which
instance a VM process holds memory for. A stopped or absent instance reads zero
only when:

- `limactl list` includes the base instance, which shows it read the right Lima
  home.
- Every instance is stopped with no process ID, or running.
- The number of VM processes in `ps` (Virtualization framework, QEMU or krunkit)
  equals the number of running instances.

With `ConservativeAccounting`, off by default, a stopped or absent instance also
needs `ps` to list no VM process at all.

The meter sets `VMsAccounted` when the base instance is stopped, no instance runs
and `ps` lists no VM process. Matching counts are not enough beyond that: an
unrelated VM that starts as a slot's VM process dies leaves them unchanged.

With `ConservativeAccounting`, the meter also sets it when
[every running VM is identified](studio-vm-identity.md#how-the-meter-uses-it) by
the disk it has open, and marks those slots `Unmeasured`. This runs `lsof`. It
reports no memory for them and releases nothing.

## Calibration

Nothing has a default. Set `Horizon` (boot plus drain time), the pressure limits
(`MemoryStall` and `IOStall` on Linux, `DiskMBps` on macOS), the probe URL and,
if wanted, `DeclaredGrowthMiB` from measurements on each host.

## Limits

- **By default a running Lima VM holds further starts.** Its slot is
  unattributed, so the supervisor starts no other guest and stops withdrawing
  idle listeners on the memory budget alone. Pressure still withdraws them. Only
  guests admitted before the first VM shows as running can overlap, each charged
  in full.
  [Conservative accounting](studio-attribution.md#what-the-option-does) lends
  around identified VZ guests, but
  [releases none while any VM runs](studio-attribution.md#how-a-real-mac-vouches-for-a-running-vm).
- **Other VMs on the Mac.** A VM from Docker Desktop, UTM or anything else that
  uses the Virtualization framework or QEMU breaks the process count. Stopped
  slots then keep their charge, and with conservative accounting no guest
  starts. Another hypervisor's process is not recognized.
- **Counts can cancel out.** By default, a stopped slot's leftover VM process
  beside a running instance that lost its own would read as released.
- **Processes outside a unit's control group.** A container that a separate
  daemon starts is not in the unit's group. The meter could report zero while it
  runs. Every unit must keep its processes in its own group.
- **VM and container overhead** is not measured. The supervisor's profile
  charges it.
- **macOS memory** is a lower bound that can be far below what is free. With
  many active anonymous pages, inactive file cache no longer counts and only the
  speculative pages of it remain, so fewer guests start. A running guest's active
  pages lower it too. A drop in the bound also counts as growth in the
  five-minute forecast, so the supervisor deducts it a second time. `meminfo` on
  macOS 27.3 splits cached files into active and inactive. The meter does not run
  it, and its output has not been captured.
- **macOS IO** has no stall measure. Disk throughput stands in for it.
- **CPU** on macOS counts a guest's own use as local work. On Linux, the CPU
  affinity or cpuset of the CI units is ignored.
- **Autostart** covers only the configured units and instances. A competing
  supervisor under another name goes unnoticed.
- **Declared demand** is one fixed number. A launcher that needs the host still
  sends a drain.
- **A probe failure lives in memory until a tick records it.** It is lost if the
  process stops first. It can also be lost if, for 15 seconds after `Sample`
  first returned it, no tick gets an observation from the adapter.
- **Slow collections.** If the probe times out and collections start 15 seconds
  or more apart, each starts the history again. The supervisor then sees a stale
  host until the probe answers, and stopped guests keep their charge.

## Before activation

Run these on each real host and record each as passed, failed or unrun.
Activation needs separate approval.

- **Output formats:** capture `vm_stat`, `top`, `iostat`, `sysctl`, `ps` and
  `limactl list` on the installed macOS and Lima, and `systemctl show`, PSI and
  the cgroup files on Casa. Compare them with the test fixtures.
- **VM process:** with one Lima guest running, confirm `ps` lists exactly one VM
  process under an expected name, and none after it stops. An unexpected name
  would let a leftover VM pass as released.
- **Unit groups:** with a job running, confirm every process and container of
  the unit is in its control group.
- **Memory release:** after a guest stops, confirm available memory recovers.
- **Calibration:** measure idle and loaded values, the horizon and the pressure
  limits, and check the macOS available-memory figure under a render.
- **Available memory:** log the bound for a working day with renders and AI work
  and record how often the planned guests fit. With a warm file cache, have a
  disposable process use the reported amount: swap must not grow and pressure
  must stay normal.
- **Watchdog:** kill it and suspend it, and confirm admission closes both times.
- **Probe:** stop the protected service, then make it hang. Both times, confirm
  the reason is `pressure`, a running job finishes and the first slot reopens
  only after three healthy minutes.
- **Sleep:** sleep and wake the Mac, and confirm nothing starts before 30 seconds
  of new history.
