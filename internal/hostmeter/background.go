package hostmeter

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// maxReserve bounds each size the operator pins, in MiB or CPUs, so that no sum
// of two, even in 32 bits, and no conversion to bytes overflows.
const maxReserve = 1 << 29

// BackgroundVM is a Lima VZ instance, not a CI guest, that the operator
// declares on a Studio with conservative accounting. The meter only reads it. It
// reserves the VM's whole size as local growth and never adds any back. No
// stopped Lima slot reads zero while one is declared.
type BackgroundVM struct {
	Name, LimaHome string
	Autostart      string // the autoStartedIdentifier limactl lists
	NoAutostart    bool
	CPUs           int
	MemoryMiB      int
	OverheadMiB    int
	OverheadCPUs   int
	Device, Inode  uint64 // of <LimaHome>/<Name>/disk
}

func (b *BackgroundVM) validate() error {
	switch {
	case b.Name == "" || b.Name == "." || b.Name == ".." || strings.HasPrefix(b.Name, "-") || strings.ContainsRune(b.Name, '/'):
		return errors.New("the background VM needs an instance name")
	case !filepath.IsAbs(b.LimaHome) || filepath.Clean(b.LimaHome) != b.LimaHome:
		return errors.New("the background VM's Lima home must be a clean absolute path")
	case (b.Autostart == "") != b.NoAutostart || b.Device == 0 || b.Inode == 0:
		return errors.New("the background VM needs an explicit autostart expectation and its disk's device and inode")
	case min(b.CPUs, b.MemoryMiB, b.OverheadMiB) <= 0 || b.OverheadCPUs < 0 ||
		max(b.CPUs, b.MemoryMiB, b.OverheadMiB, b.OverheadCPUs) > maxReserve:
		return errors.New("the background VM needs its CPUs, memory and measured overhead")
	}
	return nil
}

// autostarts reports whether i is the declared VM starting as declared, the only
// autostart that does not count as a competing one.
func (b *BackgroundVM) autostarts(i instance) bool {
	return b != nil && i.Name == b.Name && i.AutoStartedIdentifier == b.Autostart
}

// guest checks the declared VM as limactl lists it, for the identity check to
// verify its path, process and disk.
func (b *BackgroundVM) guest(i instance) (VZGuest, error) {
	var wrong string
	switch {
	case i.Status != "Running" || i.HostAgentPID <= 0 || i.DriverPID <= 0:
		wrong = "is not listed as running"
	case i.LimaHome != b.LimaHome:
		wrong = "is not in its declared Lima home"
	case i.CPUs != b.CPUs || i.Memory != int64(b.MemoryMiB)<<20:
		wrong = "does not have its declared size"
	case i.AutoStartedIdentifier != b.Autostart:
		wrong = "does not have its declared autostart identifier"
	default:
		return VZGuest{Instance: b.Name, Dir: i.Dir, VMType: i.VMType, home: b.LimaHome, pin: fileID{b.Device, b.Inode}}, nil
	}
	return VZGuest{}, fmt.Errorf("the declared background VM %s", wrong)
}
