package hostmeter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/morhaf-ko/zerobill/internal/linuxhost"
)

const (
	sysctl = "/usr/sbin/sysctl"
	vmStat = "/usr/bin/vm_stat"
	top    = "/usr/bin/top"
	iostat = "/usr/sbin/iostat"
	ps     = "/bin/ps"

	bootSession = "kern.bootsessionuuid"
)

var (
	pageSize = regexp.MustCompile(`page size of (\d+) bytes`)
	swapUsed = regexp.MustCompile(`\bused = (\d+(?:\.\d+)?)M\b`)
	cpuIdle  = regexp.MustCompile(`(?m)^CPU usage: .*?(\d+(?:\.\d+)?)% idle`)
	// The kernel's memory pressure levels: normal, warning and critical.
	memoryLevels = map[string]int{"1": 0, "2": 1, "4": 2}
)

func (m *Meter) command(ctx context.Context, name string, args ...string) (string, error) {
	out, err := m.r.Run(ctx, nil, name, args...)
	switch {
	case err != nil:
		return "", err
	case len(out) > maxRead:
		return "", fmt.Errorf("%s answered more than %d bytes", name, maxRead)
	}
	return string(out), nil
}

// sysctls returns one value per name.
func sysctls(ctx context.Context, r Readers, names ...string) ([]string, error) {
	out, err := r.Run(ctx, nil, sysctl, append([]string{"-n"}, names...)...)
	if err != nil {
		return nil, err
	}
	values := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(values) != len(names) {
		return nil, fmt.Errorf("sysctl answered %d values for %d names", len(values), len(names))
	}
	for i := range values {
		if values[i] = strings.TrimSpace(values[i]); values[i] == "" {
			return nil, fmt.Errorf("sysctl %s is empty", names[i])
		}
	}
	return values, nil
}

func (m *Meter) darwin(ctx context.Context) (reading, error) {
	got := reading{resident: map[string]int{}, gaps: map[string]string{}, unmeasured: map[string]bool{}}
	v, err := sysctls(ctx, m.r, bootSession, "hw.memsize", "hw.logicalcpu", "kern.memorystatus_vm_pressure_level", "vm.swapusage")
	if err != nil {
		return got, err
	}
	got.boot = v[0]
	if m.cfg.Background != nil || m.cfg.Tart != nil {
		// A failed census lists no process, so nothing is verified against it.
		got.census, _ = vzProcesses(ctx, m.r)
	}
	memory, level, swap, err := memoryState(v[1], v[3], v[4])
	if err != nil {
		return got, err
	}
	got.totalMiB, got.swapMiB = int(memory>>20), swap
	if got.cores, err = strconv.Atoi(v[2]); err != nil || got.cores <= 0 {
		return got, errors.New("sysctl hw.logicalcpu is invalid")
	}
	if got.availableMiB, err = m.available(ctx, memory); err != nil {
		return got, err
	}
	if got.busyCores, err = m.busy(ctx, got.cores); err != nil {
		return got, err
	}
	disk, err := m.disk(ctx)
	if err != nil {
		return got, err
	}
	got.pressure = max(level, m.cfg.DiskMBps.level(disk))
	return got, m.instances(ctx, &got)
}

// memoryState reads hw.memsize as bytes, the kernel's memory pressure level and
// vm.swapusage as used MiB, rounded up.
func memoryState(memsize, pressure, swapusage string) (memory uint64, level, swapMiB int, err error) {
	memory, err = strconv.ParseUint(memsize, 10, 64)
	if err != nil || memory < 1<<20 {
		return 0, 0, 0, errors.New("sysctl hw.memsize is invalid")
	}
	level, ok := memoryLevels[pressure]
	if !ok {
		return 0, 0, 0, fmt.Errorf("unknown memory pressure level %q", pressure)
	}
	swap := swapUsed.FindStringSubmatch(swapusage)
	if swap == nil {
		return 0, 0, 0, fmt.Errorf("unreadable vm.swapusage %q", swapusage)
	}
	used, err := strconv.ParseFloat(swap[1], 64)
	if err != nil {
		return 0, 0, 0, err
	}
	swapMiB = int(used)
	if used > float64(swapMiB) {
		swapMiB++
	}
	return memory, level, swapMiB, nil
}

// Memory is one reading of a Mac's memory, without history.
type Memory struct {
	Boot string
	// AvailableMiB and SwapMiB are as in linuxhost.Sample. Pressure is the
	// kernel's level alone: no disk throughput is read.
	AvailableMiB, SwapMiB, Pressure int
}

// ReadMemory takes one reading with sysctl and vm_stat through r.Run. It changes
// nothing, and the caller's context bounds the commands.
func ReadMemory(ctx context.Context, r Readers) (Memory, error) {
	m := &Meter{r: r}
	v, err := sysctls(ctx, r, bootSession, "hw.memsize", "kern.memorystatus_vm_pressure_level", "vm.swapusage")
	if err != nil {
		return Memory{}, fmt.Errorf("hostmeter: %w", err)
	}
	memory, level, swap, err := memoryState(v[1], v[2], v[3])
	if err != nil {
		return Memory{}, fmt.Errorf("hostmeter: %w", err)
	}
	available, err := m.available(ctx, memory)
	if err != nil {
		return Memory{}, fmt.Errorf("hostmeter: %w", err)
	}
	return Memory{Boot: v[0], AvailableMiB: available, SwapMiB: swap, Pressure: level}, nil
}

// available is a lower bound on the memory a new use could take, from a host
// with memory bytes of RAM: free + max(speculative, file-backed - active) +
// purgeable pages. vm_stat does not split file-backed pages into active and
// inactive, so every active page is assumed to be file cache in use.
// Speculative pages are unused file-backed pages that vm_stat leaves out of its
// free count. The counters are not one snapshot, so the OS margin still applies.
func (m *Meter) available(ctx context.Context, memory uint64) (int, error) {
	out, err := m.command(ctx, vmStat)
	if err != nil {
		return 0, err
	}
	size := pageSize.FindStringSubmatch(out)
	if size == nil {
		return 0, errors.New("vm_stat does not report the page size")
	}
	// Intel Macs have 4 KiB pages and Apple silicon 16 KiB.
	if size[1] != "4096" && size[1] != "16384" {
		return 0, fmt.Errorf("vm_stat reports an implausible page size of %s", size[1])
	}
	bytesPerPage, err := strconv.ParseUint(size[1], 10, 64)
	if err != nil {
		return 0, err
	}
	counts := map[string]uint64{}
	for line := range strings.Lines(out) {
		name, value, _ := strings.Cut(line, ":")
		// Every count ends in a period, so a cut-off one is not read as smaller.
		digits, whole := strings.CutSuffix(strings.TrimSpace(value), ".")
		n, err := strconv.ParseUint(digits, 10, 64)
		if !whole || err != nil {
			continue
		}
		if _, twice := counts[name]; twice {
			return 0, fmt.Errorf("vm_stat reports %q twice", name)
		}
		counts[name] = n
	}
	physical := memory / bytesPerPage
	for _, name := range []string{"Pages free", "Pages active", "Pages speculative", "Pages purgeable", "File-backed pages"} {
		n, ok := counts[name]
		switch {
		case !ok:
			return 0, fmt.Errorf("vm_stat does not report %q", name)
		case n > physical:
			return 0, fmt.Errorf("vm_stat reports more %q than physical memory", name)
		}
	}
	reclaimable, active, backed := counts["Pages speculative"], counts["Pages active"], counts["File-backed pages"]
	if reclaimable > backed {
		return 0, errors.New("vm_stat reports more speculative than file-backed pages")
	}
	if backed > active {
		reclaimable = max(reclaimable, backed-active)
	}
	pages := counts["Pages free"] + reclaimable + counts["Pages purgeable"]
	if pages > physical {
		return 0, errors.New("vm_stat reports more available pages than physical memory")
	}
	return int(pages * bytesPerPage >> 20), nil
}

// busy takes top's second sample: the first has no interval behind it. It counts
// guests' own CPU as local, since the OS cannot attribute it.
func (m *Meter) busy(ctx context.Context, cores int) (float64, error) {
	out, err := m.command(ctx, top, "-l", "2", "-n", "0", "-s", "1")
	if err != nil {
		return 0, err
	}
	samples := cpuIdle.FindAllStringSubmatch(out, -1)
	if len(samples) != 2 {
		return 0, errors.New("top did not report two CPU samples")
	}
	idle, err := strconv.ParseFloat(samples[1][1], 64)
	if err != nil || idle > 100 {
		return 0, errors.New("top reported an invalid idle share")
	}
	return (100 - idle) * float64(cores) / 100, nil
}

// disk sums the MB/s of every listed device over one second. The first row of
// figures averages since boot and is not used.
func (m *Meter) disk(ctx context.Context) (float64, error) {
	out, err := m.command(ctx, iostat, "-d", "-c", "2", "-w", "1", "-n", "8")
	if err != nil {
		return 0, err
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		return 0, errors.New("iostat did not report one interval")
	}
	devices, figures := len(strings.Fields(lines[0])), strings.Fields(lines[3])
	if devices == 0 || len(figures) != 3*devices {
		return 0, errors.New("iostat figures do not match its devices")
	}
	var total float64
	for i := 2; i < len(figures); i += 3 {
		n, err := strconv.ParseFloat(figures[i], 64)
		if err != nil || !(n >= 0) {
			return 0, errors.New("iostat reported an invalid throughput")
		}
		total += n
	}
	return total, nil
}

type instance struct {
	Name                  string `json:"name"`
	Status                string `json:"status"`
	CPUs                  int    `json:"cpus"`
	Memory                int64  `json:"memory"` // bytes
	HostAgentPID          int    `json:"hostAgentPID"`
	DriverPID             int    `json:"driverPID"`
	AutoStartedIdentifier string `json:"autoStartedIdentifier"`
	// Only identify reads these. LimaHome is the home limactl listed from, with
	// links resolved.
	Dir      string `json:"dir"`
	VMType   string `json:"vmType"`
	LimaHome string `json:"LimaHome"`
}

func (i instance) stopped() bool {
	return i.Status == "Stopped" && i.HostAgentPID == 0 && i.DriverPID == 0
}

// hypervisor reports whether a process holds the memory of a VM that one of
// Lima's drivers could have started.
func hypervisor(command string) bool {
	name := path.Base(strings.TrimSpace(command))
	return name == "com.apple.Virtualization.VirtualMachine" || name == "krunkit" || strings.HasPrefix(name, "qemu-system-")
}

func (m *Meter) list(ctx context.Context) (map[string]instance, error) {
	all := map[string]instance{}
	homes := []string{""}
	if b := m.cfg.AdditionalBackground; b != nil {
		homes = []string{m.cfg.Background.LimaHome, b.LimaHome}
	}
	for _, home := range homes {
		if err := m.listHome(ctx, all, home); err != nil {
			return nil, err
		}
	}
	return all, nil
}

func (m *Meter) listHome(ctx context.Context, all map[string]instance, home string) error {
	program, args := m.cfg.Limactl, []string{"--tty=false", "list", "--format=json"}
	if home != "" {
		args = append([]string{"LIMA_HOME=" + home, program}, args...)
		program = "/usr/bin/env"
	}
	out, err := m.command(ctx, program, args...)
	if err != nil {
		return err
	}

	for d := json.NewDecoder(bytes.NewReader([]byte(out))); ; {
		var i instance
		if err := d.Decode(&i); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("limactl list: %w", err)
		}
		if home != "" && i.LimaHome != home {
			return errors.New("unexpected Lima home")
		}
		if _, twice := all[i.Name]; twice || i.Name == "" || i.Status == "" {
			return errors.New("limactl list: instances need one name and a status each")
		}
		all[i.Name] = i
	}
}

// identify ties every VM on the host to a healthy running slot instance or the
// declared background VM, which must be among them, or none. The base must be
// stopped, every other instance stopped, such a slot or that VM, and a second
// list must show the same instances as all.
func (m *Meter) identify(ctx context.Context, all map[string]instance) (map[string]int, error) {
	base, listed := all[m.cfg.LimaBase]
	if !listed || !base.stopped() {
		return nil, errors.New("the base instance is not listed as stopped")
	}
	var guests []VZGuest
	b := m.cfg.Background
	if b != nil {
		g, err := b.guest(all[b.Name])
		if err != nil {
			return nil, err
		}
		guests = append(guests, g)
	}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		i := all[name]
		slot := slices.ContainsFunc(m.cfg.Slots, func(s linuxhost.Slot) bool { return s.Instance == name })
		switch {
		case i.LimaHome != base.LimaHome:
			return nil, errors.New("limactl list names more than one Lima home")
		case i.stopped() || b != nil && name == b.Name:
		case !slot || i.Status != "Running" || i.HostAgentPID <= 0 || i.DriverPID <= 0:
			return nil, fmt.Errorf("instance %q is not a healthy running slot", name)
		default:
			guests = append(guests, VZGuest{Instance: name, Dir: i.Dir, VMType: i.VMType})
		}
	}
	found, err := IdentifyVZGuests(ctx, m.r, os.Lstat, base.LimaHome, "", guests)
	if err != nil {
		return nil, err
	}
	again, err := m.list(ctx)
	if err == nil && !maps.Equal(all, again) {
		err = errors.New("the instances changed during the check")
	}
	if err != nil {
		return nil, err
	}
	return found, nil
}

var errTartCensusChanged = errors.New("Tart VM census changed during sampling")

// instances reports zero for a slot only when its instance does not run and the
// VM processes match the running instances one for one, so none is left over
// that could still be its memory. macOS does not say which instance a VM process
// belongs to, so a running slot is never reported. With ConservativeAccounting a
// zero also needs no VM process at all.
//
// VMsAccounted needs no VM at all, or, with ConservativeAccounting, identify.
// Matching counts cannot tie a process to an instance: an unrelated VM can take
// the place of a slot's crashed one. An identified slot is reported Unmeasured.
// Its memory stays unread and identify plays no part in a release.
//
// With Config.Background, VMsAccounted needs identify even when nothing runs, and
// no stopped slot reads zero, whatever the counts: nothing yet ties an exit, or
// memory returned, to one run of a guest. Its release therefore waits.
func (m *Meter) instances(ctx context.Context, got *reading) error {
	all, err := m.list(ctx)
	if err != nil {
		return err
	}
	if m.cfg.Tart != nil {
		found, err := m.tartOwners(ctx, all)
		if err != nil {
			return err
		}
		for _, pid := range found {
			if !slices.Contains(got.census, pid) {
				return errTartCensusChanged
			}
		}
		if len(got.census) != len(found) {
			return errTartCensusChanged
		}
		if b := m.cfg.Background; b != nil {
			got.background[0] = found[b.Name]
		}
		if b := m.cfg.AdditionalBackground; b != nil {
			got.background[1] = found[b.Name]
		}
		got.vmsAccounted = true
		for _, slot := range m.cfg.Slots {
			if found[slot.Instance] > 0 {
				got.unmeasured[slot.Instance] = true
				got.gaps[slot.Instance] = "Tart guest charged in full"
			} else {
				got.resident[slot.Instance] = 0
			}
		}
		return nil
	}
	processes, err := m.command(ctx, ps, "-axww", "-o", "comm=")
	if err != nil {
		return err
	}
	if strings.TrimSpace(processes) == "" {
		return errors.New("ps listed no process")
	}
	vms, running, settled := 0, 0, true
	for command := range strings.Lines(processes) {
		if hypervisor(command) {
			vms++
		}
	}
	for _, i := range all {
		got.autostart = got.autostart || i.AutoStartedIdentifier != "" && !m.cfg.Background.autostarts(i)
		switch {
		case i.Status == "Running":
			running++
		case !i.stopped():
			settled = false
		}
	}
	// The base proves this list is the right Lima home, not an empty one.
	base, based := all[m.cfg.LimaBase]
	got.vmsAccounted = based && base.stopped() && settled && running == 0 && vms == 0
	var identified map[string]int
	var unidentified error
	if m.cfg.ConservativeAccounting && (running > 0 || m.cfg.Background != nil) {
		identified, unidentified = m.identify(ctx, all)
		if b := m.cfg.Background; b != nil && unidentified == nil {
			if pid := identified[b.Name]; slices.Contains(got.census, pid) {
				got.background[0] = pid
			} else {
				identified, unidentified = nil, errors.New("the background VM's process was not running before the readings")
			}
		}
		got.vmsAccounted = unidentified == nil
	}
	for _, s := range m.cfg.Slots {
		i, listed := all[s.Instance]
		switch {
		case !based:
			got.gaps[s.Instance] = "limactl does not list the base instance, so this may not be its Lima home"
		case listed && !i.stopped():
			got.gaps[s.Instance] = "macOS cannot attribute a running VM's memory to its instance"
			if _, ok := identified[s.Instance]; ok {
				got.unmeasured[s.Instance] = true
			} else if unidentified != nil {
				got.gaps[s.Instance] += "; " + unidentified.Error()
			}
		case m.cfg.Background != nil:
			got.gaps[s.Instance] = "no slot is released while a background VM is declared"
			if unidentified != nil {
				got.gaps[s.Instance] += "; " + unidentified.Error()
			}
		case !settled || vms != running:
			got.gaps[s.Instance] = fmt.Sprintf("%d VM processes for %d running instances, so its release is unproven", vms, running)
		case m.cfg.ConservativeAccounting && vms > 0:
			got.gaps[s.Instance] = fmt.Sprintf("conservative accounting ties no VM process to an instance, so its release waits for none of %d", vms)
		default:
			got.resident[s.Instance] = 0
		}
	}
	return nil
}

// TartOwners rechecks the kernel's open disks at handoff and release. A
// previous sample cannot certify a clone created since that sample.
func (m *Meter) TartOwners(ctx context.Context, starting bool) (map[string]int, error) {
	if m.cfg.Tart == nil {
		return nil, errors.New("no Tart inventory configured")
	}
	all, err := m.list(ctx)
	if err != nil {
		return nil, err
	}
	found, err := m.tartOwners(ctx, all)
	if err != nil || !starting || m.cfg.Background == nil {
		return found, err
	}
	// A restarted background VM must complete the healthy window before handoff.
	m.mu.Lock()
	defer m.mu.Unlock()
	age := m.now().Sub(m.sample.At)
	if m.err != nil || m.sample.At.IsZero() || age < 0 || age >= fresh {
		return nil, linuxhost.ErrTartSampleWarming
	}
	for i, b := range []*BackgroundVM{m.cfg.Background, m.cfg.AdditionalBackground} {
		if b != nil && found[b.Name] != m.verifiedBackground[i] {
			return nil, errors.New("background VM changed since sampling")
		}
	}
	return found, nil
}

func (m *Meter) tartOwners(ctx context.Context, all map[string]instance) (map[string]int, error) {
	var guests []VZGuest
	for _, b := range []*BackgroundVM{m.cfg.Background, m.cfg.AdditionalBackground} {
		if b == nil {
			continue
		}
		g, err := b.guest(all[b.Name])
		if err != nil {
			return nil, err
		}
		guests = append(guests, g)
	}
	for name, i := range all {
		if m.cfg.Background != nil && name == m.cfg.Background.Name || m.cfg.AdditionalBackground != nil && name == m.cfg.AdditionalBackground.Name {
			continue
		}
		if !i.stopped() || i.AutoStartedIdentifier != "" {
			return nil, fmt.Errorf("unexpected active or autostart Lima guest %q", name)
		}
	}
	t := m.cfg.Tart
	slots, err := t.Inventory(ctx, m.r.Run, m.cfg.Slots)
	if err != nil {
		return nil, err
	}
	for name, running := range slots {
		if running {
			guests = append(guests, VZGuest{Instance: name, Tart: true})
		}
	}
	found, err := IdentifyVZGuests(ctx, m.r, os.Lstat, "/", t.Home, guests)
	if err != nil {
		return nil, err
	}
	after, err := t.Inventory(ctx, m.r.Run, m.cfg.Slots)
	if err != nil || !maps.Equal(slots, after) {
		return nil, errors.Join(errors.New("Tart inventory changed"), err)
	}
	again, err := m.list(ctx)
	if err != nil || !maps.Equal(all, again) {
		return nil, errors.Join(errors.New("Lima inventory changed"), err)
	}
	return found, nil
}
