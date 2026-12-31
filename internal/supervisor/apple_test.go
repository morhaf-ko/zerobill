package supervisor

import (
	"slices"
	"testing"
)

func TestRunningAppleSizesAreChargedOnce(t *testing.T) {
	appleGuest := func(gib int) func(*Config) {
		return func(c *Config) {
			p := c.Profiles["apple"]
			p.RAMMiB = gib * 1024
			c.Profiles["apple"] = p
		}
	}
	// One running guest of each trial size, partly resident, in a 15 GiB
	// budget. Only the 8 GiB shape leaves room for a Linux guest.
	for gib, linuxGuests := range map[int]int{8: 1, 10: 0, 12: 0} {
		h := newHarness(t, appleGuest(gib))
		h.host.obs.CPUs = 8
		h.demand[1] = []Job{apple(10, 1)}
		h.tick()
		h.assign("zb-1", h.demand[1][0])
		h.host.set(func(f *fakeHost) {
			f.guests["zb-1"].ResidentMiB = 6000
			f.obs.AvailableMiB = 15360 - 6000 + 2048
		})
		h.demand[1] = append(h.demand[1], apple(10, 2), linux(10, 3), linux(10, 4))
		h.ticks(5)
		if got := len(h.names()) - 1; got != linuxGuests {
			t.Errorf("%d GiB: %d Linux guests, want %d", gib, got, linuxGuests)
		}
	}

	// Two Apple sizes still share the single macOS slot, however much is free.
	h := newHarness(t, func(c *Config) {
		small := c.Profiles["apple"]
		small.RAMMiB = 8 * 1024
		c.Profiles["apple-small"] = small
	})
	h.host.obs.AvailableMiB, h.host.obs.CPUs = 1<<20, 64
	second := apple(20, 2)
	second.Profile = "apple-small"
	h.demand[1] = []Job{apple(10, 1)}
	h.tick()
	h.assign("zb-1", h.demand[1][0])
	h.demand[2] = []Job{second}
	if r := h.ticks(5); r.Reason != "slots" {
		t.Fatalf("%+v", r)
	}
	h.want("zb-1")
}

// The tests below use fakeHost: they show which guests the supervisor asks for
// and discards, never that a real clone is isolated or clean. Those gates are in
// docs/testing.md.

func TestDisabledAppleIsDeniedWithoutAdmission(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.MacOS = 0 })
	h.host.obs.AvailableMiB, h.host.obs.CPUs = 1<<20, 64
	h.demand[1] = []Job{apple(10, 1)}
	h.demand[2] = []Job{apple(20, 2)}
	check := func(r Report) {
		t.Helper()
		if r.Reason != "slots" || len(h.host.started)+len(h.host.withdrew)+len(h.host.destroyed) != 0 ||
			len(h.s.state.Guests)+len(h.s.state.Tries)+len(h.s.state.Served) != 0 {
			t.Fatalf("%+v %+v %+v", r, h.host.started, h.s.state)
		}
	}
	check(h.ticks(40))
	h.restart()
	check(h.ticks(5))
}

func TestAppleTrialSizesPayOverhead(t *testing.T) {
	for _, gib := range []int{12, 10, 8} {
		charge := (gib + 2) * 1024
		for _, c := range []struct {
			name, reason   string
			freeMiB, cpus  int
			overheadMiB    int
			wantAdmissions int
		}{
			{"exact fit", "", charge, 5, 2048, 1},
			{"one MiB short", "memory", charge - 1, 5, 2048, 0},
			{"no CPU for the overhead", "cpu", charge, 4, 2048, 0},
			{"overhead not measured", "uncalibrated", charge, 5, 0, 0},
		} {
			h := newHarness(t, func(cfg *Config) {
				p := cfg.Profiles["apple"]
				p.RAMMiB, p.OverheadMiB = gib*1024, c.overheadMiB
				cfg.Profiles["apple"] = p
			})
			h.host.obs.AvailableMiB, h.host.obs.CPUs = c.freeMiB+h.cfg.OSMarginMiB, c.cpus
			h.demand[1] = []Job{apple(10, 1)}
			r := h.tick()
			if r.Reason != c.reason || len(h.host.started) != c.wantAdmissions || len(h.s.state.Guests) != c.wantAdmissions {
				t.Errorf("%d GiB, %s: %+v %+v", gib, c.name, r, h.host.started)
				continue
			}
			if c.wantAdmissions == 1 && (h.host.started[0].RAMMiB != charge || h.host.started[0].CPUs != 5) {
				t.Errorf("%d GiB: charged %+v", gib, h.host.started[0])
			}
		}
	}
}

func TestEveryAppleAttemptGetsItsOwnClone(t *testing.T) {
	h := newHarness(t)
	h.host.obs.AvailableMiB, h.host.obs.CPUs = 1<<20, 64
	first, second := apple(10, 1), apple(10, 2)
	h.demand[1] = []Job{first}
	h.tick()
	h.assign("zb-1", first)
	h.tick()

	// A finished clone that cannot be deleted keeps the macOS slot. The next job
	// gets neither that clone nor a second one beside it.
	h.host.destroyErr = errFake
	h.finish("zb-1")
	h.demand[1] = []Job{first, second}
	if r := h.ticks(20); r.Reason != "slots" || len(h.host.started) != 1 {
		t.Fatalf("%+v %+v", r, h.host.started)
	}
	h.host.set(func(f *fakeHost) { f.destroyErr = nil })
	h.ticks(2)
	h.want("zb-2")
	h.assign("zb-2", second)
	h.tick()
	h.finish("zb-2")

	// A queue read that still lists finished attempts starts nothing, before or
	// after a restart.
	h.ticks(3)
	h.restart()
	h.ticks(3)
	h.want()
	if len(h.host.started) != 2 {
		t.Fatal("served an attempt twice", h.host.started)
	}

	rerun := first
	rerun.Attempt = 2
	h.demand[1] = []Job{rerun}
	h.tick()
	h.want("zb-3")
	if !slices.Equal(h.host.destroyed, []string{"zb-1", "zb-2"}) {
		t.Fatal(h.host.destroyed)
	}
}

func TestRestartDiscardsAnUnusedAppleClone(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{apple(10, 1)}
	h.ticks(2) // listening, no job yet
	h.restart()
	h.ticks(3)
	h.want("zb-2")
	if !slices.Equal(h.host.destroyed, []string{"zb-1"}) {
		t.Fatal(h.host.destroyed)
	}
}

func TestAppleRollsBackAloneAndReturns(t *testing.T) {
	h := newHarness(t)
	h.host.obs.AvailableMiB, h.host.obs.CPUs = 1<<20, 64
	h.demand[1] = []Job{apple(10, 1)}
	h.tick()
	h.demand[1] = append(h.demand[1], linux(10, 2))
	h.tick()
	h.demand[1] = append(h.demand[1], linux(10, 3))
	h.tick()
	h.assign("zb-1", h.demand[1][0])
	h.assign("zb-2", h.demand[1][1])
	h.tick()

	// The cap changes only through a restart, which also replaces the unused
	// Linux listener once a fresh lease arrives. Both running jobs stay.
	h.cfg.MacOS = 0
	h.restart()
	queued := apple(10, 4)
	h.demand[1] = append(h.demand[1], queued)
	h.ticks(4)
	h.want("zb-1", "zb-2", "zb-4")
	if !slices.Equal(h.host.destroyed, []string{"zb-3"}) {
		t.Fatal(h.host.destroyed)
	}

	// The Apple job drains with no replacement while Linux keeps admitting.
	h.finish("zb-1")
	h.demand[1] = append(h.demand[1], linux(10, 5))
	h.ticks(4)
	h.want("zb-2", "zb-4", "zb-5")
	if i := slices.IndexFunc(h.host.started[1:], func(g Guest) bool { return g.MacOS }); i >= 0 {
		t.Fatal("started a disabled Apple guest", h.host.started)
	}

	h.cfg.MacOS = 1
	h.restart()
	h.ticks(6)
	var macOS []Job
	for _, g := range h.host.started {
		if g.MacOS {
			macOS = append(macOS, g.Want)
		}
	}
	if !slices.Equal(macOS, []Job{apple(10, 1), queued}) {
		t.Fatalf("%+v", macOS)
	}
}
