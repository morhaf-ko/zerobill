package supervisor

import (
	"context"
	"crypto/ed25519"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLeaseAuthentication(t *testing.T) {
	h := newHarness(t)
	sent := func(key ed25519.PrivateKey, l Lease) error {
		raw, sig, err := SignLease(key, l)
		if err != nil {
			t.Fatal(err)
		}
		return h.s.Accept(h.now, raw, sig)
	}
	h.demand[1] = []Job{linux(10, 1)}
	good := h.lease(1)
	if err := h.accept(good); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		change func(*Lease)
		want   string
	}{
		"replay":           {func(l *Lease) { l.Seq = good.Seq }, "replayed"},
		"competing writer": {func(l *Lease) { l.Writer = "second" }, "competing writer"},
		"other host":       {func(l *Lease) { l.Host = "casa" }, "wrong host"},
		"earlier boot":     {func(l *Lease) { l.Boot = "boot-0" }, "stale boot"},
		"expired":          {func(l *Lease) { l.Expires = h.now }, "expired"},
		"too long":         {func(l *Lease) { l.Expires = h.now.Add(time.Hour) }, "lifetime"},
		"negative limit":   {func(l *Lease) { l.Limit = -1 }, "malformed"},
		"other repository": {func(l *Lease) { l.Jobs = []Job{linux(20, 1)} }, "outside scope"},
		"unknown size":     {func(l *Lease) { l.Jobs = []Job{{Repo: 10, Run: 1, ID: 1, Attempt: 1, Profile: "huge"}} }, "outside scope"},
		"unknown owner":    {func(l *Lease) { l.Owner = 3 }, "not authenticated"},
	} {
		l := h.lease(1)
		c.change(&l)
		if err := sent(testKey(1), l); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := sent(testKey(2), h.lease(1)); err == nil {
		t.Error("accepted another owner's key")
	}

	// A signed drain cannot pass as a lease, and a lease cannot carry a command.
	raw, sig, _ := SignDrain(testKey(1), DrainRequest{Host: "studio", Boot: "boot-1"})
	if err := h.s.Accept(h.now, raw, sig); err == nil {
		t.Error("accepted a drain signature as a lease")
	}
	raw = []byte(`{"owner":1,"host":"studio","command":"limactl delete personal"}`)
	sig = ed25519.Sign(testKey(1), append([]byte(leaseContext), raw...))
	if err := h.s.Accept(h.now, raw, sig); err == nil || !strings.Contains(err.Error(), "command") {
		t.Error("accepted an unknown field:", err)
	}
	if err := h.s.Accept(h.now, make([]byte, maxMessage+1), sig); err == nil {
		t.Error("accepted an oversized message")
	}

	// A new writer takes over only after the old authority expires.
	h.now = h.now.Add(MaxLease + time.Second)
	next := h.lease(1)
	next.Writer = "second"
	if err := h.accept(next); err != nil {
		t.Fatal(err)
	}

	// Replay protection outlives the supervisor, and it accepts nothing before
	// it knows the boot session.
	h.restart()
	if err := h.accept(h.lease(1)); err == nil || !strings.Contains(err.Error(), "stale boot") {
		t.Fatal("accepted before the first sample:", err)
	}
	h.demand = map[int64][]Job{}
	h.tick()
	if err := h.accept(next); err == nil || !strings.Contains(err.Error(), "replayed") {
		t.Fatal("replay after restart:", err)
	}
}

func TestOpenNeedsAnExclusiveInitializedLedger(t *testing.T) {
	h := newHarness(t)
	if _, err := Open(h.cfg, h.path, h.host); err == nil {
		t.Fatal("second supervisor opened the same ledger")
	}
	if err := Init(h.path); err == nil {
		t.Fatal("overwrote a ledger")
	}
	if _, err := Open(h.cfg, h.path+".missing", h.host); err == nil {
		t.Fatal("a missing ledger looked like a new host")
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, damaged := range []string{"", "{", `{"Version":2}`, `{"Version":1,"Extra":true}`} {
		if err := os.WriteFile(h.path, []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(h.cfg, h.path, h.host); err == nil {
			t.Errorf("opened %q", damaged)
		}
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.MacOS = 2 },
		func(c *Config) { c.Linux = 4 },
		func(c *Config) { c.Owners[2] = c.Owners[1] },
		func(c *Config) { c.Launcher = c.Owners[1].Key },
	} {
		cfg := testConfig()
		change(&cfg)
		if _, err := Open(cfg, h.path, h.host); err == nil {
			t.Errorf("accepted %+v", cfg)
		}
	}
}

func TestLinuxBudget(t *testing.T) {
	for _, c := range []struct {
		guestMiB, want int
	}{{15360, 3}, {10240, 2}, {5120, 1}, {4095, 0}} {
		h := newHarness(t)
		h.host.obs.AvailableMiB = c.guestMiB + 2048
		for i := range 5 {
			h.demand[1] = append(h.demand[1], linux(10, int64(i+1)))
		}
		h.ticks(8)
		if got := len(h.names()); got != c.want {
			t.Errorf("%d MiB admitted %d guests, want %d", c.guestMiB, got, c.want)
		}
	}
}

func TestPartialResidencyIsChargedInFull(t *testing.T) {
	h := newHarness(t)
	h.running(2)
	// Both guests hold 5 GiB of their 8.5 GiB charge, out of a 10 GiB budget.
	h.host.set(func(f *fakeHost) {
		f.obs.AvailableMiB = 10240 - 5120 + 2048
		f.guests["zb-1"].ResidentMiB, f.guests["zb-2"].ResidentMiB = 2560, 2560
	})
	h.demand[1] = append(h.demand[1], linux(10, 3))
	if r := h.tick(); r.Reason != "memory" {
		t.Fatalf("%+v", r)
	}
	h.want("zb-1", "zb-2")

	// Residency that cannot be attributed adds nothing and stops new starts
	// without draining.
	for _, resident := range []int{-1, 1 << 20} {
		h.host.set(func(f *fakeHost) {
			f.obs.AvailableMiB = 1 << 20
			f.guests["zb-1"].ResidentMiB = resident
		})
		if r := h.tick(); r.Reason != "attribution" {
			t.Fatalf("%d: %+v", resident, r)
		}
		h.want("zb-1", "zb-2")
	}
}

func TestActiveGuestsAreNotCountedTwice(t *testing.T) {
	h := newHarness(t)
	h.running(2)
	h.host.set(func(f *fakeHost) {
		f.obs.AvailableMiB, f.obs.CPUs = 1<<20, 64
		f.guests["zb-1"].ResidentMiB = 4000
	})
	h.demand[1] = append(h.demand[1], linux(10, 3), linux(10, 4), linux(10, 5))
	h.ticks(5)
	h.want("zb-1", "zb-2", "zb-3")

	// Exactly enough memory for three: residency goes back into the budget once
	// and each charge comes out once.
	h = newHarness(t)
	h.running(2)
	h.host.set(func(f *fakeHost) {
		f.guests["zb-1"].ResidentMiB, f.guests["zb-2"].ResidentMiB = 4352, 4352
		f.obs.AvailableMiB = 3*4352 - 2*4352 + 2048
	})
	h.demand[1] = append(h.demand[1], linux(10, 3))
	h.ticks(3)
	h.want("zb-1", "zb-2", "zb-3")
}

func TestMixedSizesShareOneBudget(t *testing.T) {
	// A 10 GiB Apple guest plus 2 GiB overhead takes 12 of 15 GiB.
	h := newHarness(t)
	h.host.obs.CPUs = 16
	h.demand[1] = []Job{apple(10, 1), linux(10, 2)}
	h.demand[2] = []Job{apple(20, 3)}
	r := h.ticks(5)
	h.want("zb-1")
	if !h.host.started[0].MacOS || r.Reason == "" {
		t.Fatalf("%+v %+v", h.host.started, r)
	}

	// Abundant memory and CPU still allow one macOS guest and three Linux.
	h = newHarness(t)
	h.host.obs.AvailableMiB, h.host.obs.CPUs = 1<<20, 64
	h.demand[1] = []Job{apple(10, 1), apple(10, 2), linux(10, 3), linux(10, 4)}
	h.demand[2] = []Job{apple(20, 5), linux(20, 6), linux(20, 7)}
	h.ticks(12)
	macOS := 0
	for _, g := range h.host.started {
		if g.MacOS {
			macOS++
		}
	}
	if macOS != 1 || len(h.host.started) != 4 {
		t.Fatalf("%d macOS of %+v", macOS, h.host.started)
	}

	// The disabled profile never starts, and it does not block Linux.
	h = newHarness(t, func(c *Config) { c.MacOS = 0 })
	h.demand[1] = []Job{apple(10, 1), linux(10, 2)}
	h.ticks(3)
	h.want("zb-1")
	if h.host.started[0].MacOS {
		t.Fatal("started a disabled profile")
	}
}

func TestOwnersAlternateAndLeaseLimits(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1), linux(10, 2), linux(10, 3)}
	h.demand[2] = []Job{linux(20, 4), linux(20, 5), linux(20, 6)}
	h.ticks(5)
	var owners []int64
	for _, g := range h.host.started {
		owners = append(owners, g.Owner)
	}
	if len(owners) != 3 || owners[0] != 1 || owners[1] != 2 || owners[2] != 1 {
		t.Fatal(owners)
	}

	// A lower limit from the controller withdraws unused listeners.
	h.host.set(func(f *fakeHost) { f.guests["zb-1"].Job = &h.host.started[0].Want })
	l := h.lease(1)
	l.Limit = 0
	if err := h.accept(l); err != nil {
		t.Fatal(err)
	}
	delete(h.demand, 1)
	h.demand[2] = nil
	h.tick()
	h.want("zb-1", "zb-2")
}

func TestConcurrentOwnersNeverExceedTheBudget(t *testing.T) {
	h := newHarness(t)
	h.host.obs.CPUs = 64
	h.demand[1] = []Job{linux(10, 1), apple(10, 2), linux(11, 3)}
	h.demand[2] = []Job{linux(20, 4), apple(20, 5), linux(20, 6)}
	for range 20 {
		h.now = h.now.Add(5 * time.Second)
		h.host.set(func(f *fakeHost) { f.obs.At, f.obs.Watchdog = h.now, h.now })
		var leases [2][2][]byte
		for i, owner := range []int64{1, 2} {
			raw, sig, err := SignLease(h.keys[owner], h.lease(owner))
			if err != nil {
				t.Fatal(err)
			}
			leases[i] = [2][]byte{raw, sig}
		}
		var wg sync.WaitGroup
		for _, l := range leases {
			wg.Go(func() {
				if err := h.s.Accept(h.now, l[0], l[1]); err != nil {
					t.Error(err)
				}
			})
		}
		for range 2 {
			wg.Go(func() {
				if _, err := h.s.Tick(context.Background(), h.now); err != nil {
					t.Error(err)
				}
				h.s.Released(h.now, "ai")
			})
		}
		wg.Wait()
		charged := 0
		h.host.mu.Lock()
		for name := range h.host.guests {
			for _, g := range h.host.started {
				if g.Name == name {
					charged += g.RAMMiB
				}
			}
		}
		h.host.mu.Unlock()
		if charged > 15360 {
			t.Fatalf("%d MiB committed", charged)
		}
	}
	if len(h.host.started) == 0 {
		t.Fatal("nothing started")
	}
}

func TestPressureRecoversOneSlotPerWindow(t *testing.T) {
	h := newHarness(t)
	h.host.assignAtStart = true
	h.host.obs.Pressure = 2
	for i := range 5 {
		h.demand[1] = append(h.demand[1], linux(10, int64(i+1)))
	}
	if r := h.ticks(3); r.Reason != "pressure" {
		t.Fatalf("%+v", r)
	}
	h.want()

	// A brief healthy sample cannot reopen a slot, even across a restart.
	h.host.obs.Pressure = 0
	h.tick()
	h.restart()
	h.ticks(2)
	h.want()

	// One slot per three healthy minutes.
	count := func() (at []int) {
		for i := 1; i <= 120; i++ {
			h.tick()
			if len(h.names()) > len(at) {
				at = append(at, i)
			}
		}
		return at
	}
	at := count()
	if len(at) != 3 || at[0] < 30 || at[0] > 37 || at[1]-at[0] != 36 || at[2]-at[1] != 36 {
		t.Fatalf("slots opened at samples %v", at)
	}
}

func TestPressureSignalsAndContinuity(t *testing.T) {
	for name, interrupt := range map[string]func(*harness){
		"severe pressure": func(h *harness) { h.host.obs.Pressure = 2; h.tick(); h.host.obs.Pressure = 0 },
		"swap growth":     func(h *harness) { h.host.obs.SwapMiB = 128; h.tick() },
		"slow service": func(h *harness) {
			h.host.obs.ServiceLatency = time.Second
			h.tick()
			h.host.obs.ServiceLatency = time.Millisecond
		},
		// Between the thresholds is not pressure, but it is not healthy either.
		"elevated pressure": func(h *harness) { h.host.obs.Pressure = 1; h.tick(); h.host.obs.Pressure = 0 },
		"latency above recovery": func(h *harness) {
			h.host.obs.ServiceLatency = 60 * time.Millisecond
			h.tick()
			h.host.obs.ServiceLatency = time.Millisecond
		},
		"sleep":            func(h *harness) { h.now = h.now.Add(time.Hour); h.tick() },
		"stale sample":     func(h *harness) { h.host.observeErr = os.ErrDeadlineExceeded; h.tick(); h.host.observeErr = nil },
		"repeated samples": func(h *harness) { h.s.Tick(context.Background(), h.now) },
	} {
		h := newHarness(t)
		h.host.obs.Pressure = 2
		h.tick()
		h.host.obs.Pressure = 0
		h.demand[1] = []Job{linux(10, 1)}
		h.ticks(30)
		interrupt(h)
		h.ticks(10)
		if len(h.names()) != 0 {
			t.Errorf("%s: reopened after an interrupted window", name)
		}
		h.ticks(37)
		if len(h.names()) != 1 {
			t.Errorf("%s: never recovered", name)
		}
	}
}

func TestLostAuthorityOrEvidenceWithdrawsUnusedListeners(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		lose         func(*harness)
	}{
		{"watchdog", "watchdog", func(h *harness) { h.noBeat = true; h.now = h.now.Add(sampleFresh) }},
		{"observation failed", "stale", func(h *harness) { h.host.observeErr = os.ErrDeadlineExceeded }},
		{"invalid sample", "stale", func(h *harness) { h.host.obs.CPUs = -1 }},
		{"autostart", "autostart", func(h *harness) { h.host.obs.Autostart = true }},
		{"calibration", "uncalibrated", func(h *harness) { h.s.cfg.OSMarginMiB = 0 }},
		{"severe pressure", "pressure", func(h *harness) { h.host.obs.Pressure = 2 }},
		{"lease expiry", "lease", func(h *harness) { h.demand = map[int64][]Job{}; h.ticks(6) }},
		{"memory", "memory", func(h *harness) { h.host.obs.GrowthMiB = 12000 }},
		{"cpu", "cpu", func(h *harness) { h.host.obs.CPUs = 2 }},
	} {
		h := newHarness(t)
		h.running(2)
		c.lose(h)
		if h.demand[1] != nil {
			h.demand[1] = append(h.demand[1], linux(10, 3))
		}
		r := h.tick()
		h.ticks(2)
		if r.Reason != c.reason {
			t.Errorf("%s: %+v", c.name, r)
		}
		if got := h.names(); len(got) != 1 || got[0] != "zb-1" {
			t.Errorf("%s: guests %v, want only the assigned one", c.name, got)
		}
	}
}

func TestMissingOverheadCalibrationStartsNothing(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Profiles["linux"] = Profile{RAMMiB: 4096, CPUs: 2} })
	h.demand[1] = []Job{linux(10, 1)}
	if r := h.ticks(3); r.Reason != "uncalibrated" {
		t.Fatalf("%+v", r)
	}
	h.want()
}

func TestFailedLedgerWriteStartsNothing(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	if err := h.accept(h.lease(1)); err != nil {
		t.Fatal(err)
	}
	// A ledger path below a regular file cannot be written by any user.
	h.s.path = h.path + "/ledger.json"
	h.now = h.now.Add(5 * time.Second)
	h.host.set(func(f *fakeHost) { f.obs.At, f.obs.Watchdog = h.now, h.now })
	r, err := h.s.Tick(context.Background(), h.now)
	if err == nil || r.Reason != "ledger" || len(h.host.started) != 0 {
		t.Fatalf("%+v %v %v", r, err, h.host.started)
	}
	// An unsaved drain still closes admission; an unsaved resume does not open it.
	if err := h.drain("ai", false); err == nil || len(h.s.state.Holders) != 1 {
		t.Fatal(err, h.s.state.Holders)
	}
	if err := h.drain("ai", true); err == nil || len(h.s.state.Holders) != 1 {
		t.Fatal(err, h.s.state.Holders)
	}
	if err := h.accept(h.lease(1)); err == nil {
		t.Fatal("accepted a lease it could not record")
	}
}

func TestClosedSupervisorCannotRegainControl(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	if err := h.accept(h.lease(1)); err != nil {
		t.Fatal(err)
	}
	old := h.s
	h.restart()
	h.tick()
	if err := h.drain("render", false); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Tick(context.Background(), h.now); err != os.ErrClosed {
		t.Errorf("old tick: %v", err)
	}
	if old.Retry(1) != os.ErrClosed || old.Accept(h.now, nil, nil) != os.ErrClosed || old.Drain(h.now, nil, nil) != os.ErrClosed || old.Released(h.now, "render") {
		t.Error("closed supervisor still handles requests")
	}
	h.want()
}

func TestIndependentAdmissionGuards(t *testing.T) {
	t.Run("invalid pressure", func(t *testing.T) {
		h := newHarness(t)
		h.demand[1] = []Job{linux(10, 1)}
		h.host.obs.Pressure = -1
		h.tick()
		h.want()
	})
	t.Run("CPU without memory attribution", func(t *testing.T) {
		h := newHarness(t)
		h.demand[1] = []Job{linux(10, 1), linux(10, 2)}
		h.ticks(2)
		h.host.obs.CPUs = 0
		h.host.guests["zb-1"].ResidentMiB = -1
		h.tick()
		h.want()
	})
	t.Run("changed profile", func(t *testing.T) {
		h := newHarness(t)
		h.host.obs.AvailableMiB = 20480
		h.host.obs.CPUs = 8
		h.demand[1] = []Job{linux(10, 1)}
		h.tick()
		h.demand[1] = []Job{apple(10, 1)}
		h.tick()
		h.want("zb-1")
	})
}
