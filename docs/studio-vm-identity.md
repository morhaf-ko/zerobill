# Studio VM identity

`IdentifyVZGuests` in `internal/hostmeter` says which Apple VM process runs each
running Lima VZ slot, and can check a Tart Linux clone in the same pass. The
macOS meter passes it Lima slots only, and calls it only with
[`conservative_accounting`](host-agent.md#config), which is off by default, and
no command starts a guest. It gives no memory figure, so a running guest still
adds nothing back and never counts as released.

## How the meter uses it

When the option is on and an instance runs, one collection:

1. Reads `limactl --tty=false list --format=json`.
2. Requires the base instance stopped and every other instance either stopped or
   a configured slot with status `Running`, a host agent PID and a driver PID. A
   [declared background VM](studio-attribution.md#a-declared-background-vm) must
   be running too, and is checked against its pinned size, autostart identifier
   and disk.
3. Takes the Lima home from the list's `LimaHome` field, which every instance
   must share. `limactl` resolves `LIMA_HOME`, or `~/.lima`, with links
   followed, in the same invocation and environment that listed the instances.
   No config setting names it.
4. Passes every running slot, with its `dir` and `vmType`, to the check below.
5. Lists the instances again and requires the same answer.

On success the sample sets `VMsAccounted` and marks each running slot
`Unmeasured`. Any failure leaves both unset, so the supervisor starts nothing and
`Gaps` names the reason on each running slot. A collection that runs out of time
fails as a whole, as for any other reading. The adapter adds its own conditions:
a finished launch, an online runner and no stop or withdrawal under way.

## Observed

One session on macOS 27.3.1 with Lima 2.3.2 and lsof 4.91 ran two empty VZ
guests under Colima. The code and its tests were written from that report.

- Each guest had its own `com.apple.Virtualization.VirtualMachine` XPC process.
- Each process had its own `<instance dir>/disk` open on a numbered descriptor.
- `/usr/sbin/lsof -nP -a -p <pid>,<pid> -FpfDi -- <disk> <disk>` printed the
  `p`, `f`, `D` and `i` lines for each process. The device and inode equalled
  `stat` of that disk.
- A reboot changed the PIDs and kept each disk's device and inode.
- After one guest stopped, only the other remained.
- `lsof` exited 0 when asked for running guests' disks, and 1 when a stopped
  guest's disk was among them.

A later trial on macOS 27.3.1 with Lima 2.3.2, on a disposable local VM, ran
`IdentifyVZGuests` itself:

- `limactl list --format=json` carried `dir` and `vmType: vz`.
- The check matched one running guest and refused beside an unrelated VM, in
  three separate trials of 0.22 to 0.25 seconds each.

`limactl` 2.3.2 also printed `LimaHome` with a linked `LIMA_HOME` resolved, for a
stopped instance in a throwaway home. The wired meter has not run against a real
VM. The [Tart dummy trial](testing.md#studio-linux-handoff-trial) identified four
running Lima VZ guests and one Tart clone together with this code.

This adds to the `lsof` row in
[Studio memory attribution](studio-attribution.md#mechanisms-checked). The `lsof`
manual documents the output format. No Apple or Lima contract reviewed says that
the XPC process holds the disk, so treat the match as observed behaviour that an
upgrade can change.

## What the check requires

Any failure identifies no guest.

- Every guest passed in has a disk at one of two fixed paths: `<Lima
  home>/<name>/disk` for a Lima guest, which must be `vz`, or `<Tart
  home>/vms/<name>/disk.img` for a Tart clone, which the caller gives by name
  only. No name is used twice.
- Each disk is a regular file with one hard link and no symbolic link in its
  path.
- `ps` lists as many VM processes as there are guests, all of them Apple's XPC
  service at its system path. QEMU, krunkit or another path fails.
- `lsof` reports one numbered descriptor for each VM process, and processes and
  disks match one to one. A mapping or a second descriptor fails.
- The disks and VM PIDs are the same after `lsof` as before it, and the whole
  check takes less than 15 seconds.

## Limits

- It proves no resident memory, stop or release. The
  [release rule](hostmeter.md#when-a-slots-memory-is-reported) is unchanged.
- The caller must pass every running slot from a fresh `limactl list`, with the
  Lima home that command used, and must call it only when the host opted in. The
  meter [does that](#how-the-meter-uses-it).
- The census knows Virtualization framework, QEMU and krunkit process names.
  Another hypervisor goes unnoticed.
- `ps` names are not a code signature check.
- A PID reused by a new VM process between the two censuses looks unchanged.
- The result is one point in time. A VM can start right after it. The adapter
  checks the instance status again before the supervisor decides, not the VM
  processes, so a VM swapped after the collection is seen by the next one.
- A Lima instance whose disk has another name, such as `diffdisk`, fails.
- The Tart layout follows [Tart 2.43.0's
  source](https://github.com/cirruslabs/tart/blob/2.43.0/Sources/tart/VMDirectory.swift).
  The operator-only [dummy trial](testing.md#studio-linux-handoff-trial) ran on
  Apple silicon with Tart 2.43.0 and Softnet 0.26.0, on two consecutive
  disposable Debian 13 Linux clones with dummy input. Each running clone had
  exactly one additional Apple VM process holding its `disk.img`, and that
  process was gone before the clone was deleted. The PIDs of four existing Lima
  VZ guests stayed the same throughout. The production meter still passes Lima
  guests only, and the trial measured no guest memory.
- Nothing reads a Tart clone's `config.json`, so the caller must pass only Linux
  clones.

## Before activation

Run these on Studio after separate approval. Record each as passed, failed or
unrun, and repeat them after a macOS or Lima upgrade.

1. With slot clones made by Lima itself running, confirm
   `ps -axww -o pid= -o comm=` shows the XPC service's full system path.
2. Confirm each VM process has its disk open on exactly one numbered descriptor
   and no mapping, while booting, under load and while shutting down.
3. Run the check from the supervisor's own launch context, not a terminal.
4. Start an unrelated VM and confirm the check fails.
5. Stop each guest and reboot the Mac. Confirm the check never names a process
   for a stopped guest.
