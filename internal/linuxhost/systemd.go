package linuxhost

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
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
)

// The operator installs each unit. It must run one fresh container with no
// writable state that outlives it, read <CredentialDir>/<unit>.jit, never
// restart or start on its own, set MemoryMax to its slot's memory and CPUQuota
// within its slot's CPUs, and set SendSIGKILL=no.
type systemd struct {
	run       Run
	path, dir string
	user      bool
	units     []string
	memory    map[string]uint64 // each unit's slot, in bytes
}

const unitProperties = "Id,LoadState,ActiveState,UnitFileState,Restart,WantedBy,RequiredBy,UpheldBy,TriggeredBy," +
	"Wants,BindsTo,StopWhenUnneeded,ControlGroup,Job,NeedDaemonReload,SendSIGKILL,CPUQuotaPerSecUSec," +
	"Slice,MemoryMax,MemoryHigh,StartupMemoryMax,StartupMemoryHigh"

func (s *systemd) systemctl(ctx context.Context, args ...string) ([]byte, error) {
	if s.user {
		args = append([]string{"--user"}, args...)
	}
	return s.run(ctx, nil, s.path, args...)
}

// show returns each unit's properties. A missing answer is an error, never an
// idle unit.
//
// The "--" lets it name units such as -.mount.
func (s *systemd) show(ctx context.Context, units ...string) (map[string]map[string]string, error) {
	out, err := s.systemctl(ctx, append([]string{"show", "--property=" + unitProperties, "--"}, units...)...)
	if err != nil {
		return nil, err
	}
	all := map[string]map[string]string{}
	for block := range strings.SplitSeq(string(out), "\n\n") {
		p := map[string]string{}
		for line := range strings.Lines(block) {
			key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
			p[key] = value
		}
		all[p["Id"]] = p
	}
	for _, unit := range units {
		if p := all[unit]; p["LoadState"] == "" || p["ActiveState"] == "" {
			return nil, fmt.Errorf("linuxhost: systemd did not describe %s", unit)
		}
	}
	return all, nil
}

func unitNative(p map[string]string) native {
	// A failed unit can leave processes behind, which keep its control group.
	running := p["ActiveState"] != "inactive" && p["ActiveState"] != "failed" ||
		p["ControlGroup"] != "" || p["Job"] != "" && p["Job"] != "0"
	return native{present: running, running: running,
		autostart: p["Restart"] != "" && p["Restart"] != "no" || strings.HasPrefix(p["UnitFileState"], "enabled") ||
			p["WantedBy"]+p["RequiredBy"]+p["UpheldBy"]+p["TriggeredBy"] != ""}
}

// helpersHold reports whether a helper of unit still keeps its slot. A helper is
// a StopWhenUnneeded= unit, which systemd stops only after the unit has gone.
//
// A helper the unit binds to, at any depth, must have stopped: until then systemd
// refuses a --job-mode=fail start. One it only wants must have no job or
// transition left: meanwhile systemd starts the unit without it. A refused start
// can leave that one active for good, which harms no later start.
func (s *systemd) helpersHold(ctx context.Context, unit map[string]string) (bool, error) {
	helper := func(name string) (map[string]string, bool, error) {
		all, err := s.show(ctx, name)
		return all[name], all[name]["StopWhenUnneeded"] == "yes", err
	}
	for _, name := range strings.Fields(unit["Wants"]) {
		p, ours, err := helper(name)
		if err != nil {
			return false, err
		}
		settled := slices.Contains([]string{"active", "inactive", "failed"}, p["ActiveState"]) &&
			(p["Job"] == "" || p["Job"] == "0")
		if ours && !settled {
			return true, nil
		}
	}
	seen := map[string]bool{}
	for next := strings.Fields(unit["BindsTo"]); len(next) > 0; {
		name := next[0]
		next = next[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		p, ours, err := helper(name)
		if err != nil {
			return false, err
		}
		if !ours {
			continue
		}
		if unitNative(p).running {
			return true, nil
		}
		next = append(next, strings.Fields(p["BindsTo"])...)
	}
	return false, nil
}

func (s *systemd) inspect(ctx context.Context) (map[string]native, error) {
	all, err := s.show(ctx, s.units...)
	if err != nil {
		return nil, err
	}
	found := map[string]native{}
	for _, unit := range s.units {
		found[unit] = unitNative(all[unit])
	}
	return found, nil
}

func (s *systemd) credential(unit string) string { return filepath.Join(s.dir, unit+".jit") }

// cappedBelow names the first limit of p that keeps it under need bytes, or
// cannot be read. systemd before 254 has no startup limits to print.
func cappedBelow(p map[string]string, need uint64) string {
	for _, key := range []string{"MemoryMax", "MemoryHigh", "StartupMemoryMax", "StartupMemoryHigh"} {
		v := p[key]
		if v == "infinity" || v == "" && strings.HasPrefix(key, "Startup") {
			continue
		}
		if n, err := strconv.ParseUint(v, 10, 64); err != nil || n < need {
			return key
		}
	}
	return ""
}

type sliceID struct {
	user bool // which manager's
	name string
}

// slices reads everything above a unit, up to the root slice, which has no limit
// of its own. A user manager cannot see what caps it, so the walk goes on from
// the system manager's user@<uid>.service.
func (s *systemd) slices(ctx context.Context, unit map[string]string) (map[sliceID]map[string]string, error) {
	found := map[sliceID]map[string]string{}
	manager, name := *s, unit["Slice"]
	for {
		if name == "-.slice" {
			if !manager.user {
				return found, nil
			}
			manager.user, name = false, "user@"+strconv.Itoa(os.Getuid())+".service"
		}
		key := sliceID{manager.user, name}
		if name == "" || found[key] != nil {
			return nil, errors.New("linuxhost: systemd did not name a path to the root slice")
		}
		all, err := manager.show(ctx, name)
		if err != nil {
			return nil, err
		}
		found[key], name = all[name], all[name]["Slice"]
	}
}

// room checks every slice above the slot's unit. A slice's limit is shared by all
// below it, so it must cover every configured slot there at once.
func (s *systemd) room(ctx context.Context, unit string) error {
	units, err := s.show(ctx, s.units...)
	if err != nil {
		return err
	}
	need, mine := map[sliceID]uint64{}, map[sliceID]map[string]string{}
	for _, name := range s.units {
		above, err := s.slices(ctx, units[name])
		if err != nil {
			return fmt.Errorf("unit %s: %w", name, err)
		}
		for key := range above {
			need[key] += s.memory[name]
		}
		if name == unit {
			mine = above
		}
	}
	for key, p := range mine {
		if p["LoadState"] != "loaded" || p["NeedDaemonReload"] != "no" {
			return fmt.Errorf("%s above unit %s is not loaded as installed", key.name, unit)
		}
		if limit := cappedBelow(p, need[key]); limit != "" {
			return fmt.Errorf("unit %s needs %s of %s unset or at least %d MiB for the slots below it", unit, limit, key.name, need[key]>>20)
		}
	}
	return nil
}

// prepare only reads. The unit can reach its slot's memory and no more: the
// supervisor guarantees that much to a job, and charges for no more.
func (s *systemd) prepare(ctx context.Context, slot Slot) error {
	all, err := s.show(ctx, slot.Unit)
	if err != nil {
		return err
	}
	p := all[slot.Unit]
	n := unitNative(p)
	need := s.memory[slot.Unit]
	want, startup := strconv.FormatUint(need, 10), p["StartupMemoryMax"]
	// systemd prints time spans such as "2s" or "1min 30s".
	quota, quotaErr := time.ParseDuration(strings.NewReplacer("min", "m", " ", "").Replace(p["CPUQuotaPerSecUSec"]))
	switch {
	case p["LoadState"] != "loaded" || p["NeedDaemonReload"] != "no":
		return fmt.Errorf("unit %s is not loaded as installed", slot.Unit)
	case n.running || n.autostart:
		return fmt.Errorf("unit %s is running or can start on its own", slot.Unit)
	case p["SendSIGKILL"] != "no":
		return fmt.Errorf("unit %s would be killed on stop; it needs SendSIGKILL=no", slot.Unit)
	case p["MemoryMax"] != want || startup != "" && startup != "infinity" && startup != want:
		return fmt.Errorf("unit %s needs MemoryMax, and any StartupMemoryMax, of exactly %d MiB", slot.Unit, slot.MemoryMiB)
	case cappedBelow(p, need) != "":
		return fmt.Errorf("unit %s needs %s unset or at least %d MiB", slot.Unit, cappedBelow(p, need), slot.MemoryMiB)
	case quotaErr != nil || quota <= 0 || quota > time.Duration(slot.CPUs)*time.Second:
		return fmt.Errorf("unit %s needs CPUQuota within %d CPUs", slot.Unit, slot.CPUs)
	}
	return s.room(ctx, slot.Unit)
}

func (s *systemd) launch(ctx context.Context, slot Slot, guest string, jit []byte) error {
	// GitHub was asked since prepare, and a reload or set-property may have
	// changed the unit or a slice meanwhile.
	if err := s.prepare(ctx, slot); err != nil {
		return err
	}
	if err := atomicfile.Write(s.credential(slot.Unit), jit); err != nil {
		return err
	}
	if slot.Control != "" {
		return startUnit(ctx, slot.Control, guest)
	}
	_, err := s.systemctl(ctx, "start", "--no-block", slot.Unit)
	return err
}

func (s *systemd) stop(ctx context.Context, slot Slot) error {
	_, err := s.systemctl(ctx, "stop", "--no-block", slot.Unit)
	return err
}

// discard leaves a failed unit failed, as it can be started again like that.
// reset-failed would take more rights than show, start and stop, and would clear
// the start rate limit.
func (s *systemd) discard(ctx context.Context, slot Slot) error {
	all, err := s.show(ctx, slot.Unit)
	if err != nil {
		return err
	}
	if unitNative(all[slot.Unit]).running {
		return fmt.Errorf("unit %s still runs", slot.Unit)
	}
	if err := os.Remove(s.credential(slot.Unit)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
