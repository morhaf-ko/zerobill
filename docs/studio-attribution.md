# Studio memory attribution

This offline review asks how Studio could run three Linux VM slots when
[the meter cannot attribute a running VM's memory](hostmeter.md#limits). The
conservative option it proposed is now built, off by default, and its admission
is tested only against synthetic hosts. No guest memory was measured on a Mac and
live behaviour stays disabled.

## Conclusion

This review found no documented macOS or Lima interface that proves how much
physical memory a running VZ guest holds. A running guest must stay out of
`ResidentMiB`.

Admission does not need that figure if the supervisor adds nothing back for a
running guest and keeps charging it in full.
[`conservative_accounting`](#what-the-option-does) does that. It still needs
evidence of which VM belongs to which slot. No documented interface gives it, so
the meter relies on [observed behaviour](#how-a-real-mac-vouches-for-a-running-vm):
which VM process has which slot's disk open. **Three guests beside each other
remain a result on synthetic hosts only,** and no command starts any.

## What admission needs

The supervisor computes free memory as available memory plus the resident memory
of its guests, less the OS margin. It then subtracts the growth forecast and
every full charge. A charge is the guest's RAM plus its VM overhead.

Only the sum of the add-back matters for admission, so a per-VM number is not
required there. The sum must be a lower bound: physical pages the guests hold
that are already missing from available memory. An overestimate admits a guest
into memory that does not exist. Per-slot values matter at release, where a
stopped slot needs exactly zero. The meter proves that by matching VM processes
to running instances. [Those counts have a gap](#how-a-real-mac-vouches-for-a-running-vm).

A configured guest size is not such a bound. Apple describes
[`memorySize`](https://developer.apple.com/documentation/virtualization/vzvirtualmachineconfiguration/memorysize)
as memory the host reserves but does not allocate immediately.

## Mechanisms checked

| Mechanism | What it gives | Why it does not qualify |
| --- | --- | --- |
| Virtualization framework | Configured size and a [memory balloon](https://developer.apple.com/documentation/virtualization/vzvirtiotraditionalmemoryballoondevice) | The balloon asks the guest to give memory back voluntarily. A search of the framework headers in the macOS 27.3 SDK for process ID, resident and footprint names found nothing. |
| Lima `driverPID` with `vmType: vz` | The PID of the Lima process that runs the driver | Lima writes [its own `os.Getpid()`](https://github.com/lima-vm/lima/blob/v2.3.2/pkg/driver/vz/vm_darwin.go#L176). It does not name a separate VM process. |
| Lima `driverPID` with `vmType: qemu` | QEMU's own PID, one per instance | Lima passes [`-pidfile` to QEMU](https://github.com/lima-vm/lima/blob/v2.3.2/pkg/driver/qemu/qemu.go#L1128), so this maps a process to a slot. It gives no resident lower bound. |
| Process footprint (`top` column `mem`, `footprint`, `proc_pid_rusage`) | A per-process charge | XNU [includes compressed memory](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/osfmk/kern/task.c#L1226-L1241), which is not resident, so the figure can exceed what the process holds in RAM. |
| Footprint less compressed memory | Closer to resident anonymous memory | A [third-party reproduction](https://github.com/libkrun/libkrun/issues/938) shows Hypervisor.framework guest RAM counted about twice for one allocation method. The report was open and unanswered when read. How Virtualization.framework allocates guest RAM is unpublished. |
| Process coalitions | A [summed footprint](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/osfmk/mach/coalition.h#L148) and a [PID lookup](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/bsd/sys/proc_info_private.h#L63) | Neither header is in the public SDK. The sum is the same footprint. No source found says how VM processes are grouped. |
| `launchctl print` | Service and process details | `man launchctl` says the output is "NOT API in any sense at all". |
| Open files of a VM process (`lsof`) | The disk image, and so the instance | No documented contract says which process holds the image. [Observed](studio-vm-identity.md#observed) on one macOS and Lima version, and it gives no memory bound. |
| Dedicated macOS user for CI | `ps -U` and `top -U` can select that user's processes | It could keep unrelated VMs out of the release count. It gives no per-slot mapping and no resident bound. It needs an operator-created account, and VZ without a desktop login is unverified. |
| One shared VM with three job containers | One VM to account for | It still needs a resident figure and gives up one disposable VM per job. |

A footprint divided by two, or footprint less an assumed overhead, would be a
guess. Summing footprints across all VM processes has the same faults as reading
them one at a time.

## Admission without attribution

The option treats a running guest with no reading as adding **zero back** to free
memory, while its slot stays unreported and its full charge stays committed.
Available memory already excludes whatever the guest holds, and the charge
reserves room for the whole guest again. The error is on the safe side: resident
guest memory counts twice.

Zero add-back is different from reporting zero residency. `ResidentMiB` must
still omit the running slot, because zero there means released.

### Capacity cost

`c` is one guest's full charge. The table gives the memory that must be safely
available with no guest running, after the OS margin and unrelated growth, for
the last guest to start. Later columns assume earlier guests are fully resident.

| Guests | Exact add-back | No add-back | No add-back, within five minutes of the boots |
| --- | --- | --- | --- |
| 1 | c | c | c |
| 2 | 2c | 3c | 4c |
| 3 | 3c | 5c | 7c |

The last column exists because the meter's five-minute growth forecast cannot
tell guest memory from local growth, so it counts a recently booted guest's
memory a third time. The table assumes available memory falls only by what the
guests hold. The lower bound below can fall further, because active guest pages
also raise `active`.
With 4 GiB guests, ignoring overhead, the third start needs 20 GiB instead of 12,
or 28 GiB during a burst. A smaller host admits fewer guests.

CPU already behaves this way: the meter counts a guest's CPU use as local work
and the supervisor also subtracts its committed CPUs.

### Available memory must change too

At the time of this review the meter counted free, file-backed and purgeable
pages as available. XNU's
[file-backed count](https://github.com/apple-oss-distributions/xnu/blob/f6217f891ac0bb64f3d375211650a4c1ff8ca1ea/osfmk/kern/host.c#L871)
covers all pageable file pages, active ones included, so that figure counted
active file cache as free. It must not, with one slot or three.

`vm_stat` does not split file-backed pages into active and inactive. The meter
now [uses a lower bound](hostmeter.md#available-memory-on-macos) from the same
output:

```text
free + max(speculative, file-backed - active) + purgeable
```

At most `active` of the file-backed pages can be active. Speculative pages are
read ahead and unused, and `vm_stat`
[leaves them out of its free count](https://github.com/apple-oss-distributions/system_cmds/blob/408bba7453608006b89772db185defbac8fe2fd0/vm_stat/vm_stat.c#L132-L144).
The counters are not an atomic snapshot, so the OS margin still applies.

This can be severe. With many active anonymous pages, the second term falls to
the speculative count, and three slots might rarely fit. Measure that before
relying on three slots.

### What the option does

Set `conservative_accounting: true` in the [host config](host-agent.md#config).
It is off by default, needs `host: studio` without `shared_mib`, and needs the
macOS meter. With it, the supervisor starts a guest beside one with no reading
only when all of these hold, on top of every default gate:

- The host says every VM on it belongs to a managed guest. Otherwise the reason
  is `unaccounted`, even when no CI guest runs.
- Each guest without a reading is a Linux guest that the host positively reports
  as running and unmeasured. The Lima adapter requires status `Running` with
  both processes, a finished launch, an online runner and no stop or withdrawal
  under way. A negative or oversized reading is invalid, not missing, and holds
  with `attribution`.
- No commitment is draining, withdrawn or awaiting its removal from the
  inventory. Otherwise the reason is `releasing`.

The memory-budget withdrawal of idle listeners stays off while a reading is
missing, since the double count would take back the listeners just started.
Pressure, swap growth and drains still withdraw them.

The option releases nothing early. A slot still empties only on an exact zero
measured after its VM exited. For Lima slots, the macOS meter reports that
zero only when no VM process runs at all, so a finished guest stays charged, and
new starts wait, until the other VMs exit.

### A declared background VM

[`background_vm`](host-agent.md#config) lets conservative accounting count one
Lima VZ instance that is not a slot as local demand, so that its presence alone
does not hold starts. The meter only reads it. Each sample requires `limactl` to
list it as running in the pinned Lima home with the pinned CPUs, memory and
autostart identifier, and the [identity check](studio-vm-identity.md) to find one
VM process holding the disk with the pinned device and inode. It may have any
PID, but that process must already run before the sample's readings. A VM whose
process changes, or that a collection cannot verify, restarts the meter's
30-second warm-up once it is verified again. A guest that boots or stops can
cause this too, since identification covers every VM or none. Its autostart
identifier then does not count as something else that can start CI guests. Its whole memory and
CPUs, with the overhead, are reserved on top of what the readings already show,
and nothing of it is added back.

Lima slots stay observation only. The [Tart driver](host-agent.md#what-run-does-with-start_guests)
checks the background VM again at handoff. A fresh census can show a stopped
Tart slot at zero while another identified VM continues running. The driver
also requires its own child to exit, the original VM process to disappear
and the disk to match before returning the slot. Restarting the agent loses
the child handle and requires manual reconciliation.

Keep `background_vm` in the default Lima inventory. With Tart, use
`additional_background_vm` for a second VM in another Lima home. The meter
sets `LIMA_HOME` separately for both `limactl list` processes. Pin each disk
at `<lima_home>/<name>/disk`. Give each VM its own name and disk. Set either
the exact `autostart` identifier or `no_autostart: true`. Omitting both
fails validation.

For example, pin Immich in the default home and Colima in its own home.
Check each inventory and measure each VM’s overhead separately. The meter
reserves both budgets. If either VM restarts, wait for a fresh 30-second
window before launching a guest or handing it a registration. Cleanup
still requires a fresh disk and process check. A changed disk device or
inode blocks starts until you verify the replacement and update its pin.

## How a real Mac vouches for a running VM

`limactl list` says which instances run. `ps` says how many VM processes run.
Neither ties one to the other for VZ. If a slot's VM process dies and an
unrelated VM starts, both answers stay the same, so matching counts would pass a
host that runs something unmanaged.

With the option on, the meter therefore asks `lsof` which slot's disk each VM
process has open, and [identifies](studio-vm-identity.md#how-the-meter-uses-it)
all running slots or none. An identified slot is reported `Unmeasured`, never
with a memory figure. A substituted or unrelated VM holds no slot's disk, so it
holds new starts. The match is observed behaviour that a macOS or Lima upgrade
can change. A change that hides the disk holds starts. One that let another
process keep a slot's disk open while the guest ran elsewhere would pass.

Without identification the meter vouches for the host only when the base instance
is stopped, no instance runs and `ps` lists no VM process.

For Lima slots, identification releases nothing. A finished guest keeps its charge until no VM
process is left, and the supervisor starts nothing while it waits. Three slots
therefore fill one at a time, then take no new job after the first exit until the
Mac runs no VM at all. Under steady demand that wait can outweigh the extra
slots, so measure throughput before relying on the option.

The default release rule still compares counts: a stopped slot reads zero when
the VM processes match the running instances. Its leftover process beside a
running instance that lost its own would pass. The option closes that path, the
default keeps it.

QEMU would give a documented mapping instead. Lima records QEMU's own PID for
each instance, which a meter could match against `ps`. That adds a dependency and
new isolation, performance and overhead gates, so it needs a separate decision.
No QEMU meter is built.

## Two measured Tart exits

On an Apple silicon Mac with Tart 2.43.0 and Softnet 0.26.0, two disposable
Debian 13 Linux clones with 2 CPUs and 4 GiB ran one after the other. Each ran a
dummy that allocated 1 GiB of random data for 8 seconds. From the last sample
with the guest running to the first with it stopped, the host's estimated
available memory rose by 3173 MiB and 3182 MiB. Swap did not change, pressure
stayed normal and the four Lima VM processes already running stayed the same.

The estimate covers the whole host, so other work moves it, and it says nothing
about one VM's memory. It is not a release signal on its own.

A later run of the [dummy trial](testing.md#studio-linux-handoff-trial) on the
same Mac, at commit `34490fa`, used two more disposable clones one after the other,
with the normal dummy and no forced allocation. For each, `kill(pid, 0)` showed
the clone's VM process gone and its disk passed the recheck before deletion. The
four Lima guests already running were kept. Neither run is production proof, and
no slot's charge was released from them.

## Validation plan

Fixture tests cover these, on synthetic hosts:

- By default a running guest with no reading holds further starts.
- With the option and positive evidence, one, two and three guests need `c`, `3c`
  and `5c`, and 1 MiB less denies the last one.
- Simultaneous requests for the last headroom start one guest.
- An unaccounted or unrelated VM, a missing or repeated guest, an invalid
  reading, incomplete inventory, pressure, an expired watchdog, stale evidence,
  an AI drain and an unwritable ledger each hold starts.
- A finished guest keeps its charge until its shutdown is confirmed and it has
  left the inventory.
- Through the real meter, adapter and supervisor, three guests start one at a
  time, a substituted or unrelated VM holds starts, and no slot is released until
  no VM process is left.
- Through the same path, the default reads no disk, and turning the option off
  again holds starts beside accepted jobs, which keep running.
- `vm_stat` fixtures with more active pages than file-backed pages report no
  active file cache as available.

The operator runs these on Studio after separate approval. Record each as passed,
failed or unrun, and repeat them after a macOS or Lima upgrade. All are unrun.
Checks 4 and 5 need several guests, which no command starts.

1. **Available figure, before changing admission.** Log both formulas for a
   working day with renders and AI work. Record the share of samples with room
   for `5c` under each. The operator decides whether the lower bound's share justifies
   the change.
2. **Figure under load.** With a warm file cache, have a disposable process use
   the reported amount. Pass: no swap growth and pressure stays normal.
3. **Charge.** Fill one guest's memory and record the system-wide change and the
   VM processes' footprint. Pass: the system-wide cost stays within the
   configured charge. Treat footprint as information only.
4. **Three slots.** Run three memory-filling jobs, then repeat just below the
   third start's threshold. Pass: three run with normal pressure and no swap
   growth, the third is denied below the threshold, no job is interrupted, and
   paired AI and render p95 stay within the design's 5% limit.
5. **Growth.** Queue three jobs at once and record when each starts. Pass: the
   delay is acceptable and no start exceeds the budget.
6. **Release.** Stop each guest. Pass: its slot reads zero only on a later sample
   with matching VM and instance counts, and with the option on only once no VM
   process is left. Repeat while other guests boot and power off, and compare
   each zero with the process list. With a Docker Desktop VM running, stopped
   slots keep their charge.

## Limits of this review

- The XNU and `system_cmds` links are pinned source snapshots. They may differ
  from the kernel and tools installed on Studio.
- Apple forum pages refused automated fetches, so none is cited. macOS release
  notes were not reviewed.
- Absence of an interface in these sources does not prove that none exists.
- The review ran no Lima guest and measured no memory.
