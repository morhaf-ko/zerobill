package hostmeter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const (
	lsof = "/usr/sbin/lsof"
	// vzProgram is the XPC service that runs one Virtualization framework VM.
	vzProgram = "/System/Library/Frameworks/Virtualization.framework/Versions/A/XPCServices/" +
		"com.apple.Virtualization.VirtualMachine.xpc/Contents/MacOS/com.apple.Virtualization.VirtualMachine"
)

// VZGuest is a running slot instance as `limactl list --format=json` shows it,
// or a running Tart Linux clone.
type VZGuest struct {
	Instance string // name
	Dir      string // dir
	VMType   string // vmType
	Tart     bool   // a Tart clone, which has a name only: Dir and VMType are empty
	home     string // only for a background disk pinned in its own Lima home
	pin      fileID // when set, the disk must be this file
}

type fileID struct{ device, inode uint64 }

// PinLimaVZGuest records the disk identity before a trial launches any guest.
func PinLimaVZGuest(home, name string) (VZGuest, error) {
	if !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return VZGuest{}, errors.New("the Lima home must be a clean absolute path")
	}
	g := VZGuest{Instance: name, Dir: filepath.Join(home, name), VMType: "vz", home: home}
	disk, err := guestDisk(home, "", g)
	if err != nil {
		return VZGuest{}, err
	}
	g.pin, err = vzDisk(os.Lstat, disk)
	return g, err
}

// IdentifyVZGuests returns, by instance name, the PID of the Apple VM process
// that holds each guest's disk open. Meter calls it only with
// Config.ConservativeAccounting. It says which process runs a guest, never how
// much memory the guest holds, and it proves no stop or release.
//
// guests must be every slot instance that runs, limaHome the Lima home limactl
// listed them from and tartHome the dedicated Tart home of any Tart clone, both
// without links. A Lima guest's disk is <limaHome>/<name>/disk and a Tart
// clone's <tartHome>/vms/<name>/disk.img. No other disk path is accepted, and
// nothing here checks that a Tart clone runs Linux. The host's VM processes must
// match the guests one to one. Anything else is an error that identifies no
// guest. lstat is os.Lstat on a real host. The caller's context bounds the commands.
//
// The open disk is observed behaviour, not an API.
// docs/studio-vm-identity.md lists what it cannot prove.
func IdentifyVZGuests(ctx context.Context, r Readers, lstat func(string) (fs.FileInfo, error), limaHome, tartHome string, guests []VZGuest) (found map[string]int, err error) {
	defer func() {
		if err != nil {
			found, err = nil, fmt.Errorf("hostmeter: VZ identity: %w", err)
		}
	}()
	if r.Run == nil || r.Now == nil || lstat == nil {
		return nil, errors.New("command runner, clock and lstat required")
	}
	if !filepath.IsAbs(limaHome) || filepath.Clean(limaHome) != limaHome {
		return nil, errors.New("the Lima home must be a clean absolute path")
	}
	began := r.Now().Round(0)
	named := map[string]bool{}
	var disks []string
	var ids []fileID
	owners := map[fileID]string{}
	for _, g := range guests {
		disk, err := guestDisk(limaHome, tartHome, g)
		if err != nil {
			return nil, err
		}
		id, err := vzDisk(lstat, disk)
		if err != nil {
			return nil, err
		}
		if g.pin != (fileID{}) && id != g.pin {
			return nil, fmt.Errorf("instance %q does not have its declared disk", g.Instance)
		}
		if _, twice := owners[id]; twice {
			return nil, fmt.Errorf("instance %q shares its disk with another", g.Instance)
		}
		// The result is keyed by name, so a Lima and a Tart guest cannot share one.
		if named[g.Instance] {
			return nil, fmt.Errorf("two guests are named %q", g.Instance)
		}
		named[g.Instance] = true
		owners[id] = g.Instance
		disks, ids = append(disks, disk), append(ids, id)
	}

	pids, err := vzProcesses(ctx, r)
	if err != nil {
		return nil, err
	}
	if len(pids) != len(guests) {
		return nil, fmt.Errorf("%d VM processes for %d running guests", len(pids), len(guests))
	}
	found = map[string]int{}
	if len(pids) > 0 {
		list := make([]string, len(pids))
		for i, pid := range pids {
			list[i] = strconv.Itoa(pid)
		}
		// lsof exits 1, an error here, if any disk is open in none of them.
		out, err := r.Run(ctx, nil, lsof, append([]string{"-nP", "-a", "-p", strings.Join(list, ","), "-FpfDi", "--"}, disks...)...)
		if err != nil {
			return nil, err
		}
		held, err := vzHeld(out, pids)
		if err != nil {
			return nil, err
		}
		for _, pid := range pids {
			name, ours := owners[held[pid]]
			if !ours {
				return nil, fmt.Errorf("process %d holds none of the disks", pid)
			}
			if _, twice := found[name]; twice {
				return nil, fmt.Errorf("two processes hold the disk of instance %q", name)
			}
			found[name] = pid
		}
	}

	// The disks and the VM processes must be the same after lsof as before it.
	for i, disk := range disks {
		if id, err := vzDisk(lstat, disk); err != nil || id != ids[i] {
			return nil, errors.Join(fmt.Errorf("%s changed during the check", disk), err)
		}
	}
	after, err := vzProcesses(ctx, r)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(pids, after) {
		return nil, errors.New("the VM processes changed during the check")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if age := r.Now().Round(0).Sub(began); age < 0 || age >= fresh {
		return nil, fmt.Errorf("the check took %s, so its evidence is stale", age)
	}
	return found, nil
}

// guestDisk is the one path the guest's layout puts its disk at.
func guestDisk(limaHome, tartHome string, g VZGuest) (string, error) {
	if !g.Tart {
		if g.home != "" {
			limaHome = g.home
		}
		if g.VMType != "vz" {
			return "", fmt.Errorf("instance %q has VM type %q, not vz", g.Instance, g.VMType)
		}
		if filepath.Join(limaHome, g.Instance) != g.Dir || filepath.Dir(g.Dir) != limaHome || filepath.Base(g.Dir) != g.Instance {
			return "", fmt.Errorf("instance %q is not in the Lima home", g.Instance)
		}
		return filepath.Join(g.Dir, "disk"), nil
	}
	if !filepath.IsAbs(tartHome) || filepath.Clean(tartHome) != tartHome {
		return "", errors.New("the Tart home must be a clean absolute path")
	}
	if g.Dir != "" || g.VMType != "" {
		return "", fmt.Errorf("Tart clone %q takes a name only", g.Instance)
	}
	vms := filepath.Join(tartHome, "vms")
	dir := filepath.Join(vms, g.Instance)
	if filepath.Dir(dir) != vms || filepath.Base(dir) != g.Instance {
		return "", fmt.Errorf("Tart clone %q is not a name in the Tart home", g.Instance)
	}
	return filepath.Join(dir, "disk.img"), nil
}

// vzDisk identifies a disk that only its own path names: a regular file with one
// hard link, under directories none of which is a symbolic link.
func vzDisk(lstat func(string) (fs.FileInfo, error), disk string) (fileID, error) {
	info, err := lstat(disk)
	if err != nil {
		return fileID{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 {
		return fileID{}, fmt.Errorf("%s is not a regular file with one link", disk)
	}
	for dir := filepath.Dir(disk); ; dir = filepath.Dir(dir) {
		parent, err := lstat(dir)
		if err != nil {
			return fileID{}, err
		}
		if !parent.IsDir() {
			return fileID{}, fmt.Errorf("%s is a link or not a directory", dir)
		}
		if dir == filepath.Dir(dir) {
			return fileID{uint64(stat.Dev), uint64(stat.Ino)}, nil
		}
	}
}

// vzProcesses returns the PIDs of the host's VM processes in order. Another
// hypervisor, or Apple's from another path, is a VM no slot accounts for.
func vzProcesses(ctx context.Context, r Readers) ([]int, error) {
	out, err := r.Run(ctx, nil, ps, "-axww", "-o", "pid=", "-o", "comm=")
	if err != nil {
		return nil, err
	}
	if len(out) > maxRead || !strings.HasSuffix(string(out), "\n") {
		return nil, errors.New("ps output is cut off or too long")
	}
	var pids []int
	seen := map[int]bool{}
	for line := range strings.Lines(string(out)) {
		number, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		command = strings.TrimSpace(command)
		pid, err := strconv.Atoi(number)
		if err != nil || pid <= 0 || command == "" || seen[pid] {
			return nil, fmt.Errorf("unreadable ps line %q", line)
		}
		seen[pid] = true
		if !hypervisor(command) {
			continue
		}
		if command != vzProgram {
			return nil, fmt.Errorf("unrelated VM process %d: %s", pid, command)
		}
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	return pids, nil
}

// vzHeld reads `lsof -FpfDi`, which must show exactly one numbered descriptor
// for each process, as the lines p<pid>, f<descriptor>, D0x<device> and
// i<inode>. A mapping, a second descriptor or an unknown process is refused.
func vzHeld(out []byte, pids []int) (map[int]fileID, error) {
	text, whole := strings.CutSuffix(string(out), "\n")
	lines := strings.Split(text, "\n")
	if len(out) > maxRead || !whole || len(lines) != 4*len(pids) {
		return nil, errors.New("lsof did not report one open disk for each VM process")
	}
	held := map[int]fileID{}
	for record := range slices.Chunk(lines, 4) {
		var values [4]uint64
		for i, field := range []struct {
			prefix string
			base   int
		}{{"p", 10}, {"f", 10}, {"D0x", 16}, {"i", 10}} {
			digits, ok := strings.CutPrefix(record[i], field.prefix)
			n, err := strconv.ParseUint(digits, field.base, 64)
			if !ok || err != nil {
				return nil, fmt.Errorf("unreadable lsof line %q", record[i])
			}
			values[i] = n
		}
		pid := int(values[0])
		if _, twice := held[pid]; twice || !slices.Contains(pids, pid) {
			return nil, fmt.Errorf("lsof reports process %d twice or unasked", pid)
		}
		held[pid] = fileID{values[2], values[3]}
	}
	return held, nil
}
