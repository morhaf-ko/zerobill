package linuxhost

import (
	"context"
	"os"
	"strconv"
	"testing"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

func mib(n int) string { return strconv.FormatInt(int64(n)<<20, 10) }

func slice(parent, memory string) map[string]string {
	return map[string]string{"LoadState": "loaded", "ActiveState": "active", "NeedDaemonReload": "no",
		"Slice": parent, "MemoryMax": memory, "MemoryHigh": "infinity"}
}

// casa is the managed Casa slot: a 2432 MiB job cap whose 2560 MiB charge holds
// 128 MiB of overhead, and a CPUQuota of 150% under two CPUs.
func casa(dir string) Config {
	c := unitConfig(dir)
	c.Slots[0].MemoryMiB = 2432
	return c
}

func casaRig(t *testing.T, config func(string) Config) *rig {
	t.Helper()
	r := newRig(t, config)
	p := r.native.units[unit]
	p["MemoryMax"], p["CPUQuotaPerSecUSec"], p["Slice"] = mib(2432), "1.500000s", "ci.slice"
	r.native.units["ci.slice"] = slice("system.slice", mib(2560))
	r.native.units["system.slice"] = slice("-.slice", "infinity")
	return r
}

func casaGuest() supervisor.Guest {
	g := guest("zb-1")
	g.RAMMiB = 2560
	return g
}

// refused reports that nothing was registered or started, whether Start itself
// or the launch behind it said no.
func refused(t *testing.T, r *rig) {
	t.Helper()
	err := r.host.Start(context.Background(), casaGuest())
	r.host.work.Wait()
	if err == nil && r.host.failed[unit] == nil {
		t.Error("launch neither refused nor failed")
	}
	if len(r.auth.registered) != 0 || r.native.called(" start ") != 0 {
		t.Errorf("registered %v after %v", r.auth.registered, r.native.calls)
	}
}

func started(t *testing.T, r *rig) {
	t.Helper()
	if err := r.host.Start(context.Background(), casaGuest()); err != nil {
		t.Fatal(err)
	}
	r.host.work.Wait()
	if r.native.called(" start ") != 1 {
		t.Fatal(r.host.failed[unit])
	}
}

func TestTheSlotsMemoryMustBeAttainable(t *testing.T) {
	set := func(name, key, value string) func(map[string]map[string]string) {
		return func(units map[string]map[string]string) { units[name][key] = value }
	}
	for name, change := range map[string]func(map[string]map[string]string){
		"unit cap one byte short":     set(unit, "MemoryMax", "2550136831"),
		"unit cap far short":          set(unit, "MemoryMax", mib(512)),
		"unit cap takes the overhead": set(unit, "MemoryMax", mib(2560)),
		"unit cap not reported":       set(unit, "MemoryMax", ""),
		"unit throttled":              set(unit, "MemoryHigh", mib(2048)),
		"throttle not reported":       set(unit, "MemoryHigh", ""),
		"startup cap short":           set(unit, "StartupMemoryMax", mib(1024)),
		"startup cap over":            set(unit, "StartupMemoryMax", mib(4096)),
		"startup throttle":            set(unit, "StartupMemoryHigh", mib(1024)),
		"slice not reported":          set(unit, "Slice", ""),
		"slice cap short":             set("ci.slice", "MemoryMax", mib(2431)),
		"slice cap not reported":      set("ci.slice", "MemoryMax", ""),
		"slice throttled":             set("ci.slice", "MemoryHigh", mib(2048)),
		"slice startup cap":           set("ci.slice", "StartupMemoryMax", mib(2048)),
		"slice not reloaded":          set("ci.slice", "NeedDaemonReload", "yes"),
		"slice not loaded":            set("ci.slice", "LoadState", "masked"),
		"grandparent cap short":       set("system.slice", "MemoryMax", mib(2048)),
		"slice unknown":               func(units map[string]map[string]string) { delete(units, "system.slice") },
		"slices in a loop":            set("system.slice", "Slice", "ci.slice"),
	} {
		t.Run(name, func(t *testing.T) {
			r := casaRig(t, casa)
			change(r.native.units)
			refused(t, r)
		})
	}
	for name, change := range map[string]func(map[string]map[string]string){
		"slice holds the charge":   func(map[string]map[string]string) {},
		"slice holds both runners": set("ci.slice", "MemoryMax", "5368709120"),
		"limits above the cap":     set(unit, "MemoryHigh", mib(4096)),
		"startup limits at the cap": func(units map[string]map[string]string) {
			units[unit]["StartupMemoryMax"], units[unit]["StartupMemoryHigh"] = mib(2432), "infinity"
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := casaRig(t, casa)
			change(r.native.units)
			started(t, r)
		})
	}
}

func TestASharedSliceMustHoldEverySlotBelowIt(t *testing.T) {
	const second = "zerobill-slot2.service"
	pair := func(dir string) Config {
		c := casa(dir)
		c.Slots = append(c.Slots, Slot{Profile: "linux", MemoryMiB: 2432, CPUs: 2, Unit: second})
		return c
	}
	for limit, fits := range map[int]bool{4863: false, 4864: true, 5120: true} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			r := casaRig(t, pair)
			r.native.units[second] = idleUnit()
			r.native.units[second]["Slice"] = "ci.slice"
			r.native.units["ci.slice"]["MemoryMax"] = mib(limit)
			if fits {
				started(t, r)
			} else {
				refused(t, r)
			}
		})
	}
}

func TestUserUnitsAreCappedByTheSystemManagerToo(t *testing.T) {
	manager := "user@" + strconv.Itoa(os.Getuid()) + ".service"
	for limit, fits := range map[int]bool{2048: false, 8192: true} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			r := casaRig(t, func(dir string) Config {
				c := casa(dir)
				c.UserUnits = true
				return c
			})
			r.native.units[manager] = slice("-.slice", mib(limit))
			if !fits {
				refused(t, r)
				return
			}
			started(t, r)
			if r.native.called("--user show --property="+unitProperties+" -- "+manager) != 0 || r.native.called(manager) == 0 {
				t.Fatalf("the system manager was not asked: %v", r.native.calls)
			}
		})
	}
}

// A limit can change while GitHub registers the runner, which no earlier read
// shows. The registration is then never handed to the guest.
func TestLimitsAreReadAgainBeforeTheGuestIsStarted(t *testing.T) {
	for name, test := range map[string]struct {
		config func(string) Config
		change func(*fakeNative)
	}{
		"unit":  {unitConfig, func(f *fakeNative) { f.units[unit]["MemoryMax"] = mib(2048) }},
		"slice": {unitConfig, func(f *fakeNative) { f.units[unit]["Slice"] = "small.slice" }},
		"clone": {limaTestConfig, func(f *fakeNative) { f.instances[lane].Memory = 2048 << 20 }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, test.config)
			r.native.units["small.slice"] = slice("-.slice", mib(2048))
			r.auth.onRegister = func() { r.native.set(test.change) }
			r.start()
			if r.host.failed[unit] == nil && r.host.failed[lane] == nil {
				t.Fatal("the launch did not fail")
			}
			if r.native.called(" start --no-block ") != 0 || r.native.called(" shell ") != 0 || r.credential() != "" {
				t.Fatalf("the registration reached the guest: %v", r.native.calls)
			}
			if g := r.only(); !g.Done || g.Ready {
				t.Fatalf("%+v", g)
			}
		})
	}
}

func TestACloneResizedBeforeItBootsIsNotRegistered(t *testing.T) {
	r := newRig(t, limaTestConfig)
	r.native.afterBoot = func() { r.native.instances[lane].Memory = 2048 << 20 }
	r.start()
	if len(r.auth.registered) != 0 || r.host.failed[lane] == nil {
		t.Fatalf("registered %v, %v", r.auth.registered, r.host.failed[lane])
	}
}
