package supervisor

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// charge is one guest of the linux profile with its overhead.
const charge = 4096 + 256

// newStudio is a host that opted in to conservative accounting. It has free MiB
// safely available before any guest, after the OS margin.
func newStudio(t *testing.T, free int) *harness {
	t.Helper()
	h := newHarness(t, func(c *Config) { c.ConservativeAccounting = true })
	h.studio(free)
	return h
}

// studio makes every guest run with its whole charge resident and unreadable,
// as a Mac shows a Lima VM, and takes that memory out of what is available.
func (h *harness) studio(free int) {
	h.host.set(func(f *fakeHost) {
		for _, g := range f.guests {
			g.ResidentMiB, g.Unmeasured = -1, true
		}
		f.obs.VMsAccounted = true
		f.obs.AvailableMiB = free + h.cfg.OSMarginMiB - len(f.guests)*charge
	})
}

// settle ticks several times, keeping the host's figures up with its guests.
func (h *harness) settle(free int) (last Report) {
	h.t.Helper()
	for range 6 {
		h.studio(free)
		last = h.tick()
	}
	h.studio(free)
	return last
}

func queued(n int) (jobs []Job) {
	for i := range n {
		jobs = append(jobs, linux(10, int64(i+1)))
	}
	return jobs
}

func TestByDefaultAnUnreadableGuestHoldsFurtherStarts(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = queued(3)
	h.tick()
	r := h.settle(1 << 20)
	h.want("zb-1")
	if r.Reason != "attribution" {
		t.Fatalf("%+v", r)
	}
}

// A running guest comes out of the available memory and stays charged in full,
// so the second guest needs room for three charges and the third for five.
func TestConservativeAccountingFillsSlotsOnlyWithTheWholeHeadroom(t *testing.T) {
	for _, c := range []struct {
		free, guests int
	}{
		{charge - 1, 0}, {charge, 1},
		{3*charge - 1, 1}, {3 * charge, 2},
		{5*charge - 1, 2}, {5 * charge, 3},
		{100 * charge, 3}, // the slot cap
	} {
		h := newStudio(t, c.free)
		h.demand[1] = queued(4)
		r := h.settle(c.free)
		want := "memory"
		if c.guests == h.cfg.Linux {
			want = "slots"
		}
		if got := len(h.names()); got != c.guests || r.Reason != want {
			t.Errorf("%d MiB free: %d guests, %+v; want %d, %s", c.free, got, r, c.guests, want)
		}
		if ram, _ := h.committed(); ram != c.guests*charge {
			t.Errorf("%d MiB free: %d MiB committed", c.free, ram)
		}
		// The double count must not take back the listeners it let start.
		if len(h.host.destroyed) != 0 {
			t.Errorf("%d MiB free: withdrew %v", c.free, h.host.destroyed)
		}
	}
}

func TestSimultaneousRequestsForTheLastHeadroomStartOneGuest(t *testing.T) {
	const free = 3 * charge // one guest runs and there is room for one more
	h := newStudio(t, free)
	h.demand[1] = queued(1)
	h.tick()
	h.assign("zb-1", h.demand[1][0])
	h.studio(free)
	h.demand[1] = append(h.demand[1], linux(10, 2))
	h.demand[2] = []Job{linux(20, 3)}

	for range 3 {
		h.studio(free)
		h.contend()
		if ram, _ := h.committed(); ram > 2*charge {
			t.Fatalf("overcommitted %d MiB with %v", ram, h.names())
		}
	}
	h.want("zb-1", "zb-2")

	// A restart drops the leases, so the idle listener is withdrawn and may be
	// replaced, never added to.
	h.restart()
	for range 6 {
		h.studio(free)
		h.tick()
		if ram, _ := h.committed(); ram > 2*charge {
			t.Fatalf("overcommitted %d MiB after a restart with %v", ram, h.names())
		}
	}
	if len(h.names()) != 2 {
		t.Fatal(h.names())
	}
}

// Each case starts from a host that would start a second guest, then takes one
// piece of evidence or permission away.
func TestConservativeAccountingStillHolds(t *testing.T) {
	const free = 100 * charge
	guest := func(change func(*GuestState)) func(*harness) {
		return func(h *harness) { h.host.set(func(f *fakeHost) { change(f.guests["zb-1"]) }) }
	}
	host := func(change func(*fakeHost)) func(*harness) {
		return func(h *harness) { h.host.set(change) }
	}
	for name, c := range map[string]struct {
		change func(*harness)
		reason string
	}{
		"an unrelated or unaccounted VM": {host(func(f *fakeHost) { f.obs.VMsAccounted = false }), "unaccounted"},
		"a VM outside the ledger":        {host(func(f *fakeHost) { f.guests["other"] = &GuestState{Name: "other", ResidentMiB: -1} }), "orphan"},
		"a missing guest": {host(func(f *fakeHost) {
			delete(f.guests, "zb-1")
			f.destroyErr = errFake
		}), "releasing"},
		"an incomplete inventory":    {host(func(f *fakeHost) { f.obs.Complete = false }), "inventory"},
		"no reading, VM not known":   {guest(func(g *GuestState) { g.Unmeasured = false }), "attribution"},
		"a reading above the charge": {guest(func(g *GuestState) { g.ResidentMiB = charge + 1 }), "attribution"},
		"a negative measurement":     {guest(func(g *GuestState) { g.ResidentMiB = -2 }), "attribution"},
		"an exit without a reading": {host(func(f *fakeHost) {
			f.guests["zb-1"].Done, f.destroyErr = true, errFake
		}), "attribution"},
		"a macOS guest":              {func(h *harness) { h.s.state.Guests[0].MacOS = true }, "attribution"},
		"memory pressure":            {host(func(f *fakeHost) { f.obs.Pressure = 2 }), "pressure"},
		"swap growth":                {host(func(f *fakeHost) { f.obs.SwapMiB = 1 }), "pressure"},
		"a silent protected service": {host(func(f *fakeHost) { f.obs.ServiceLatency = Unanswered }), "pressure"},
		"an expired watchdog":        {func(h *harness) { h.noBeat = true; h.host.obs.Watchdog = h.now.Add(-sampleFresh) }, "watchdog"},
		"competing autostart":        {host(func(f *fakeHost) { f.obs.Autostart = true }), "autostart"},
		"an unreadable host":         {host(func(f *fakeHost) { f.observeErr = errFake }), "stale"},
		"a stale sample": {func(h *harness) {
			h.host.entering = func(call string) {
				if call == "observe" {
					h.host.set(func(f *fakeHost) { f.obs.At = h.now.Add(-sampleFresh) })
				}
			}
		}, "stale"},
		"an AI drain": {func(h *harness) {
			if err := h.drain("ai", false); err != nil {
				h.t.Fatal(err)
			}
		}, "exclusive"},
		"an unwritable ledger": {func(h *harness) { h.s.path += "/ledger.json" }, "ledger"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStudio(t, free)
			h.demand[1] = queued(1)
			h.tick()
			h.assign("zb-1", h.demand[1][0])
			h.studio(free)
			h.tick()
			h.demand[1] = queued(2)
			c.change(h)
			h.advance()
			if name != "an unwritable ledger" {
				if err := h.accept(h.lease(1)); err != nil {
					t.Fatal(err)
				}
			} else {
				// The lease has to arrive before writes fail.
				path := h.s.path
				h.s.path = h.path
				if err := h.accept(h.lease(1)); err != nil {
					t.Fatal(err)
				}
				h.s.path = path
			}
			r, err := h.s.Tick(context.Background(), h.now)
			if failed := name == "an unwritable ledger"; (err != nil) != failed {
				t.Fatal(err)
			}
			if r.Started != "" || len(h.host.started) != 1 || r.Reason != c.reason {
				t.Fatalf("%+v, %d starts; want %s", r, len(h.host.started), c.reason)
			}
			// The charge is retained and the accepted job is left to run.
			if len(h.s.state.Guests) != 1 || h.s.state.Guests[0].RAMMiB != charge || len(h.host.destroyed) != 0 {
				t.Fatalf("commitments %+v, destroyed %v", h.s.state.Guests, h.host.destroyed)
			}
		})
	}
}

// The control for the cases above.
func TestConservativeAccountingStartsASecondGuestWithAllEvidence(t *testing.T) {
	const free = 100 * charge
	h := newStudio(t, free)
	h.demand[1] = queued(1)
	h.tick()
	h.assign("zb-1", h.demand[1][0])
	h.studio(free)
	h.tick()
	h.demand[1] = queued(2)
	if r := h.tick(); r.Started != "zb-2" {
		t.Fatalf("%+v", r)
	}
}

// The second entry would otherwise overwrite the first, however it differs.
func TestAGuestListedTwiceHoldsStartsAndReleases(t *testing.T) {
	for name, conservative := range map[string]bool{"default": false, "conservative": true} {
		h := newHarness(t, func(c *Config) { c.ConservativeAccounting = conservative })
		h.host.set(func(f *fakeHost) { f.obs.VMsAccounted = true })
		h.demand[1] = queued(1)
		if r := h.tick(); r.Started != "zb-1" {
			t.Fatalf("%s: %+v", name, r)
		}
		h.demand[1] = queued(2)
		h.host.set(func(f *fakeHost) {
			f.obs.Guests = []GuestState{{Name: "zb-1", ResidentMiB: -2}} // listed again, ahead of the guest itself
		})
		if r := h.tick(); r.Started != "" || r.Reason != "inventory" || !h.s.inventoried.IsZero() {
			t.Fatalf("%s: %+v", name, r)
		}
		h.host.set(func(f *fakeHost) { f.obs.Guests = nil })
		if r := h.tick(); r.Started != "zb-2" {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}

// A guest on its way out keeps its charge and holds new starts, whether or not
// it has a reading, until the host confirms the shutdown and stops listing it.
func TestConservativeAccountingWaitsForAGenuineRelease(t *testing.T) {
	const free = 3 * charge
	h := newStudio(t, free)
	h.demand[1] = queued(2)
	h.settle(free)
	h.want("zb-1", "zb-2")
	for i, name := range []string{"zb-1", "zb-2"} {
		h.assign(name, h.demand[1][i])
	}
	h.tick()
	h.demand[1] = queued(3)

	// zb-1 exits and reads zero, but its shutdown stays unconfirmed.
	h.host.set(func(f *fakeHost) {
		f.guests["zb-1"].Done, f.guests["zb-1"].ResidentMiB, f.guests["zb-1"].Unmeasured = true, 0, false
		f.destroyErr = errors.New("may still hold memory")
		f.obs.AvailableMiB = 100 * charge
	})
	for range 3 {
		if r := h.tick(); r.Started != "" || r.Reason != "releasing" {
			t.Fatalf("%+v", r)
		}
	}
	if ram, _ := h.committed(); ram != 2*charge {
		t.Fatalf("%d MiB committed", ram)
	}

	// Confirmed, then gone from the next inventory.
	h.host.set(func(f *fakeHost) { f.destroyErr = nil })
	if r := h.tick(); r.Started != "" || r.Reason != "releasing" {
		t.Fatalf("released before fresh evidence: %+v", r)
	}
	h.studio(free)
	if r := h.tick(); r.Started != "zb-3" {
		t.Fatalf("%+v", r)
	}
	h.want("zb-2", "zb-3")
	if !slices.Equal(h.host.destroyed, []string{"zb-1"}) {
		t.Fatal(h.host.destroyed)
	}
}

func TestConservativeAccountingIsOnlyForStudio(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"casa":             func(c *Config) { c.Host = "casa" },
		"a shared ceiling": func(c *Config) { c.MacOS, c.SharedMiB = 0, 1<<20 },
	} {
		cfg := testConfig()
		cfg.ConservativeAccounting = true
		change(&cfg)
		if s, err := Open(cfg, t.TempDir()+"/ledger.json", &fakeHost{}); err == nil {
			s.Close()
			t.Errorf("%s: accepted", name)
		} else if got := err.Error(); got != "supervisor: conservative accounting is for studio, which has no shared ceiling" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// An unrelated VM may stand where a managed one did, so an empty managed list
// releases no charge and earns no receipt until every VM is accounted for.
func TestConservativeAccountingReleasesNothingWhileAVMIsUnaccounted(t *testing.T) {
	const free = 3 * charge
	h := newStudio(t, free)
	h.demand[1] = queued(1)
	h.tick()
	h.assign("zb-1", h.demand[1][0])
	h.studio(free)
	h.tick()
	h.finish("zb-1")
	h.demand[1] = nil
	h.host.set(func(f *fakeHost) { f.obs.VMsAccounted = false })
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		h.tick()
		if len(h.s.state.Guests) != 1 || h.s.Released(h.now, "ai") {
			t.Fatalf("%+v", h.s.state.Guests)
		}
	}
	h.want() // the guest itself was shut down
	h.host.set(func(f *fakeHost) { f.obs.VMsAccounted = true })
	h.tick()
	if len(h.s.state.Guests) != 0 || !h.s.Released(h.now, "ai") {
		t.Fatalf("%+v", h.s.state.Guests)
	}
	// With the ledger empty, an unrelated VM still withholds the receipt.
	h.host.set(func(f *fakeHost) { f.obs.VMsAccounted = false })
	h.tick()
	if h.s.Released(h.now, "ai") {
		t.Fatal("receipt beside an unaccounted VM")
	}
}
