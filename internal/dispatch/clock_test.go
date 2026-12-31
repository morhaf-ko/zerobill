package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"
)

// tickAt runs one host on a clock of its own.
func (w *world) tickAt(host string, at time.Time) {
	w.t.Helper()
	f := w.fakes[host]
	f.obs.At, f.obs.Watchdog = at, at
	if _, err := w.supervisors[host].Tick(context.Background(), at); err != nil {
		w.t.Fatal(err)
	}
}

// The controller's clock cannot show that a lease is dead: the host that holds it
// judges it by its own.
func TestAControllerClockJumpNeverMovesAnAttempt(t *testing.T) {
	for name, restart := range map[string]bool{"while running": false, "across a restart": true} {
		w := newWorld(t)
		key := w.add(1, 1)[0]
		w.handshake()
		w.controllerTick() // Studio holds the lease
		studio := w.now
		w.dropped[Studio] = true // its status is still readable
		w.now, w.skew[Studio] = w.now.Add(time.Hour), -time.Hour
		if restart {
			w.restart()
		}
		for range 2 {
			r := w.controllerTick()
			studio, w.now = studio.Add(5*time.Second), w.now.Add(5*time.Second)
			w.tickAt(Studio, studio)
			w.tickAt(Casa, w.now)
			if n := w.starts(key); n != 1 || r.Offers[key] != Studio {
				t.Fatalf("%s: %d starts, %+v", name, n, r)
			}
		}
	}
}

// A reboot empties the host's record of leases, so it confirms nothing until it
// accepts a new one.
func TestARebootedHostKeepsItsAttemptUntilItAcceptsALease(t *testing.T) {
	w := newWorld(t)
	key := w.add(1, 1)[0]
	w.handshake()
	w.controllerTick() // Studio holds the lease
	w.dropped[Studio] = true
	w.fakes[Studio].obs.Boot = "studio-second-boot"
	w.hostTick()
	w.drain(Studio, "ai", false)
	if r := w.steps(10); r.Offers[key] != Studio || w.starts(key) != 0 {
		t.Fatalf("moved before Studio confirmed: %+v", r)
	}
	w.dropped[Studio] = false
	w.steps(3)
	w.guests(0, 1)
}

// An owner without demand gets no renewed lease, but its offers must not hold the
// other owner's slots for good.
func TestAnOwnerWithoutDemandIsReleasedOnceItsHostsConfirm(t *testing.T) {
	for name, back := range map[string]time.Duration{"steady clock": 0, "clock set back": time.Hour} {
		w := newWorld(t)
		w.add(2, 5)
		w.steps(4)
		w.guests(3, 2)
		t.Log(name)
		w.now = w.now.Add(-back)
		w.failed[2] = true // not the infrastructure owner, which would hold Casa
		w.add(1, 5)
		r := w.steps(12)
		w.guests(3, 2)
		for key := range r.Offers {
			if !strings.HasPrefix(key, "1/") {
				t.Errorf("%s: %s still holds a slot", name, key)
			}
		}
		if len(r.Offers) != 5 {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestRollbackClearsWithoutDemand(t *testing.T) {
	w := newWorld(t)
	w.add(1, 2)
	w.add(2, 2)
	w.step()
	if err := w.d.Freeze(true); err != nil {
		t.Fatal(err)
	}
	w.failed[1], w.failed[2] = true, true
	w.steps(12)
	w.guests(0, 0)
	if held, uncertain := w.d.Outstanding(); held != 0 || uncertain != 0 {
		t.Fatal(held, uncertain)
	}
}

// Only the owner's key can sign the lease that releases its offers. Dropped with
// the owner, a rollback would read clear while the host can still start one.
func TestAnOwnerWithOffersCannotBeRemoved(t *testing.T) {
	w := newWorld(t)
	key := w.add(2, 1)[0]
	w.handshake()
	w.controllerTick() // Studio holds the lease
	studio := w.now
	w.dropped[Studio] = true
	w.now, w.skew[Studio] = w.now.Add(time.Hour), -time.Hour
	if err := w.d.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := w.cfg
	cfg.Owners = map[int64]Owner{1: cfg.Owners[1]}
	if _, err := Open(cfg, w.path, w); err == nil || !strings.Contains(err.Error(), "owner 2 is not configured") {
		t.Fatal("opened without the owner of an offer:", err)
	}

	// The refusal leaves the state usable. With the owner back, a freeze still
	// waits for Studio, which can start the job on its own clock.
	w.open()
	if err := w.d.Freeze(true); err != nil {
		t.Fatal(err)
	}
	w.controllerTick()
	if held, _ := w.d.Outstanding(); held != 1 {
		t.Fatal("clear while Studio holds the lease:", held)
	}
	w.tickAt(Studio, studio.Add(5*time.Second))
	if w.starts(key) != 1 {
		t.Fatal(w.starts(key))
	}
}

// Draining first releases the offers, so the owner can then be removed.
func TestADrainedOwnerCanBeRemoved(t *testing.T) {
	w := newWorld(t)
	w.add(2, 2)
	w.step()
	if err := w.d.Freeze(true); err != nil {
		t.Fatal(err)
	}
	w.queue[2] = nil
	w.steps(3)
	if held, uncertain := w.d.Outstanding(); held != 0 || uncertain != 0 {
		t.Fatal(held, uncertain)
	}
	delete(w.cfg.Owners, 2)
	w.restart()
}

func TestAClockSetBackDoesNotStretchPatience(t *testing.T) {
	w := newWorld(t)
	w.fakes[Studio].obs.GrowthMiB = 1 << 16 // open, but never starts a guest
	w.add(1, 1)
	w.steps(2)
	w.now = w.now.Add(-time.Hour)
	w.steps(int(patience/(5*time.Second)) + 6)
	w.guests(0, 1)
}
