package hostmeter

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	bootID     = "/proc/sys/kernel/random/boot_id"
	cgroupRoot = "/sys/fs/cgroup"
	unitFields = "Id,LoadState,ActiveState,ControlGroup,Job,InvocationID," +
		"UnitFileState,Restart,WantedBy,RequiredBy,UpheldBy,TriggeredBy"
)

func (m *Meter) linux(ctx context.Context) (reading, error) {
	got := reading{resident: map[string]int{}, gaps: map[string]string{}, ticks: ticks{guests: map[string]usage{}}}
	var err error
	if got.boot, err = linuxBoot(m.r); err != nil {
		return got, err
	}
	memory, err := m.fields("/proc/meminfo", "MemTotal:", "MemAvailable:", "SwapTotal:", "SwapFree:")
	if err != nil {
		return got, err
	}
	total, available, swapTotal, swapFree := memory[0], memory[1], memory[2], memory[3]
	if total == 0 || available > total || swapFree > swapTotal {
		return got, errors.New("/proc/meminfo is inconsistent")
	}
	got.totalMiB, got.availableMiB = int(total>>10), int(available>>10)
	got.swapMiB = int((swapTotal - swapFree + 1023) >> 10) // kB, rounded up
	for _, resource := range []struct {
		name   string
		limits Limits
	}{{"memory", m.cfg.MemoryStall}, {"io", m.cfg.IOStall}} {
		stall, err := m.stall("/proc/pressure/" + resource.name)
		if err != nil {
			return got, err
		}
		got.pressure = max(got.pressure, resource.limits.level(stall))
	}
	if got.ticks.busy, got.ticks.total, got.cores, err = m.cpuTicks(); err != nil {
		return got, err
	}
	for _, s := range m.cfg.Slots {
		if err := m.unit(ctx, s.Unit, &got); err != nil {
			got.gaps[s.Unit] = err.Error()
		}
	}
	return got, nil
}

func (l Limits) level(reading float64) int {
	switch {
	case reading >= l.Severe:
		return 2
	case reading >= l.Elevated:
		return 1
	}
	return 0
}

func linuxBoot(r Readers) (string, error) {
	raw, err := r.ReadFile(bootID)
	if err != nil {
		return "", err
	}
	if boot := strings.TrimSpace(string(raw)); boot != "" {
		return boot, nil
	}
	return "", errors.New("empty boot identity")
}

// fields returns the number following each key at the start of a line.
func (m *Meter) fields(file string, keys ...string) ([]uint64, error) {
	raw, err := m.r.ReadFile(file)
	if err != nil {
		return nil, err
	}
	found := map[string]uint64{}
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) > 1 {
			if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
				found[f[0]] = n
			}
		}
	}
	out := make([]uint64, len(keys))
	for i, key := range keys {
		n, ok := found[key]
		if !ok {
			return nil, fmt.Errorf("%s does not report %s", file, key)
		}
		out[i] = n
	}
	return out, nil
}

// stall reads the "some avg10" percentage of a PSI file.
func (m *Meter) stall(file string) (float64, error) {
	raw, err := m.r.ReadFile(file)
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(raw)) {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "some" {
			if value, ok := strings.CutPrefix(f[1], "avg10="); ok {
				n, err := strconv.ParseFloat(value, 64)
				if err == nil && n >= 0 && n <= 100 {
					return n, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("%s does not report some avg10", file)
}

// cpuTicks reads /proc/stat. Idle and iowait are not busy, and guest time is
// already part of user time.
func (m *Meter) cpuTicks() (busy, total uint64, cores int, err error) {
	raw, err := m.r.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, 0, err
	}
	for line := range strings.Lines(string(raw)) {
		f := strings.Fields(line)
		switch {
		case len(f) == 0 || !strings.HasPrefix(f[0], "cpu"):
		case f[0] != "cpu":
			cores++
		case len(f) >= 9:
			for i, value := range f[1:9] {
				n, err := strconv.ParseUint(value, 10, 64)
				if err != nil {
					return 0, 0, 0, fmt.Errorf("/proc/stat: %w", err)
				}
				total += n
				if i != 3 && i != 4 {
					busy += n
				}
			}
		}
	}
	if cores == 0 || total == 0 {
		return 0, 0, 0, errors.New("/proc/stat does not report the CPUs")
	}
	return busy, total, cores, nil
}

// localCores is how many cores something other than the slots kept busy between
// two collections. A slot's use is deducted only if the same run of its unit was
// measured both times, or its unit was proven empty the first time, which puts
// all of the run's use in between. Anything unsure counts as local.
func localCores(prev ticks, got reading, elapsed time.Duration) (float64, error) {
	now := got.ticks
	if now.total <= prev.total || now.busy < prev.busy || prev.total == 0 || elapsed <= 0 {
		return 0, errors.New("CPU counters did not advance")
	}
	busy := float64(now.busy-prev.busy) / float64(now.total-prev.total) * float64(got.cores)
	for name, g := range now.guests {
		if p, ok := prev.guests[name]; ok && (p == usage{} || p.invocation == g.invocation && g.usec >= p.usec) {
			busy -= float64(g.usec-p.usec) / float64(elapsed.Microseconds())
		}
	}
	return max(0, busy), nil
}

func (m *Meter) show(ctx context.Context, unit string) (map[string]string, error) {
	args := []string{"show", "--property=" + unitFields, "--", unit}
	if m.cfg.UserUnits {
		args = append([]string{"--user"}, args...)
	}
	out, err := m.r.Run(ctx, nil, m.cfg.Systemctl, args...)
	if err != nil {
		return nil, err
	}
	p := map[string]string{}
	for line := range strings.Lines(string(out)) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		p[key] = value
	}
	// An alias answers under another Id.
	if p["Id"] != unit || p["LoadState"] != "loaded" || p["ActiveState"] == "" {
		return nil, fmt.Errorf("systemd did not describe %s as a loaded unit of that name", unit)
	}
	return p, nil
}

// unit records what a slot's control group holds. It counts only memory the
// kernel cannot simply drop, so the figure never exceeds what the slot holds.
func (m *Meter) unit(ctx context.Context, unit string, got *reading) error {
	p, err := m.show(ctx, unit)
	if err != nil {
		return err
	}
	got.autostart = got.autostart || p["Restart"] != "" && p["Restart"] != "no" || strings.HasPrefix(p["UnitFileState"], "enabled") ||
		p["WantedBy"]+p["RequiredBy"]+p["UpheldBy"]+p["TriggeredBy"] != ""
	group := p["ControlGroup"]
	if group == "" {
		if state := p["ActiveState"]; state != "inactive" && state != "failed" || p["Job"] != "" && p["Job"] != "0" {
			return fmt.Errorf("%s is %s without a control group", unit, state)
		}
		got.resident[unit] = 0
		got.ticks.guests[unit] = usage{} // the baseline of the next run
		return nil
	}
	if !path.IsAbs(group) || path.Clean(group) != group || path.Base(group) != unit {
		return fmt.Errorf("control group %q is not %s's own", group, unit)
	}
	dir := cgroupRoot + group
	current, err := m.r.ReadFile(dir + "/memory.current")
	if err != nil {
		return err
	}
	used, err := strconv.ParseUint(strings.TrimSpace(string(current)), 10, 64)
	if err != nil {
		return fmt.Errorf("%s/memory.current: %w", dir, err)
	}
	stat, err := m.fields(dir+"/memory.stat", "anon", "shmem", "slab_unreclaimable", "kernel_stack", "pagetables")
	if err != nil {
		return err
	}
	cpu, err := m.fields(dir+"/cpu.stat", "usage_usec")
	if err != nil {
		return err
	}
	// The same run of the unit must own the group after it was read.
	after, err := m.show(ctx, unit)
	if err != nil {
		return err
	}
	if p["InvocationID"] == "" || after["InvocationID"] != p["InvocationID"] || after["ControlGroup"] != group {
		return fmt.Errorf("%s changed while it was measured", unit)
	}
	var held uint64
	for _, n := range stat {
		held += n
	}
	got.resident[unit] = 0
	if used > 0 {
		// A group that still holds anything is never rounded down to empty.
		got.resident[unit] = max(1, int(min(held, used)>>20))
	}
	got.ticks.guests[unit] = usage{p["InvocationID"], cpu[0]}
	return nil
}
