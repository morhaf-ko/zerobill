package supervisor

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var errFake = errors.New("synthetic failure")

func TestColdStartAndIdleExpiry(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = nil
	h.ticks(30)
	h.want() // no warm floor

	h.demand[1] = []Job{linux(10, 1)}
	if r := h.tick(); r.Started != "zb-1" {
		t.Fatalf("%+v", r)
	}
	h.ticks(5)
	if len(h.host.started) != 1 {
		t.Fatal("repeated demand started a second guest", h.host.started)
	}

	h.demand[1] = nil // cancelled
	h.ticks(6)
	h.want("zb-1")
	h.ticks(8)
	h.want()
	if len(h.s.state.Guests) != 0 || !slices.Equal(h.host.destroyed, []string{"zb-1"}) {
		t.Fatal(h.s.state.Guests, h.host.destroyed)
	}
}

func TestStartThatNeverListensIsCleanedUp(t *testing.T) {
	h := newHarness(t)
	h.host.neverReady = true
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	h.demand[1] = []Job{}
	h.ticks(int(bootLimit/(5*time.Second)) - 1)
	h.want("zb-1")
	h.ticks(3)
	h.want()
}

func TestFailedStartStaysChargedUntilGone(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Linux = 1 })
	h.host.startErr, h.host.lingering = errFake, true
	h.demand[1] = []Job{linux(10, 1)}
	if r := h.tick(); r.Reason != "start" || r.Started != "" {
		t.Fatalf("%+v", r)
	}
	h.host.startErr = nil
	h.ticks(3)
	if len(h.host.started) != 1 || len(h.s.state.Guests) != 1 {
		t.Fatal("freed an uncertain guest", h.host.started)
	}
	h.host.set(func(f *fakeHost) { f.lingering = false; delete(f.guests, "zb-1") })
	h.ticks(2)
	h.want("zb-2")
}

func TestCompletedGuestIsDiscardedAndItsJobNotServedTwice(t *testing.T) {
	h := newHarness(t)
	h.running(1)
	h.finish("zb-1")
	h.ticks(3) // the queue read still lists the finished job
	h.want()
	if len(h.host.started) != 1 || !slices.Equal(h.host.destroyed, []string{"zb-1"}) {
		t.Fatal(h.host.started, h.host.destroyed)
	}
	h.restart()
	h.ticks(3)
	if len(h.host.started) != 1 {
		t.Fatal("served again after restart", h.host.started)
	}
	// A rerun is a new attempt with a clean guest under a new name.
	rerun := linux(10, 1)
	rerun.Attempt = 2
	h.demand[1] = []Job{rerun}
	h.tick()
	h.want("zb-2")
}

func TestSwappedAssignmentNeedsNoThirdGuest(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1), linux(10, 2)}
	h.ticks(2)
	h.assign("zb-1", h.demand[1][1])
	h.ticks(4)
	if len(h.host.started) != 2 {
		t.Fatal(h.host.started)
	}
}

func TestIdleListenerCoversOnlyItsRepository(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	h.demand[1] = []Job{linux(11, 2)} // the first job was cancelled
	h.tick()
	h.want("zb-1", "zb-2")
	h.demand[1] = []Job{linux(11, 2), linux(10, 3)} // zb-1 is free for this one
	h.ticks(3)
	h.want("zb-1", "zb-2")
}

func TestRestartKeepsChargesAndClaims(t *testing.T) {
	h := newHarness(t)
	h.running(2)
	h.restart()
	// Without fresh authority the unused listener goes; the job keeps running.
	h.demand = map[int64][]Job{}
	h.ticks(3)
	h.want("zb-1")
	h.demand[1] = []Job{linux(10, 1), linux(10, 2)}
	h.ticks(3)
	h.want("zb-1", "zb-3")
}

func TestExclusiveDrainForLocalWork(t *testing.T) {
	h := newHarness(t)
	h.running(2)
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	if h.s.Released(h.now, "ai") {
		t.Fatal("released with guests committed")
	}
	h.demand[1] = append(h.demand[1], linux(10, 3))
	if r := h.ticks(3); r.Reason != "exclusive" {
		t.Fatalf("%+v", r)
	}
	h.want("zb-1") // the accepted job finishes
	if h.s.Released(h.now, "ai") {
		t.Fatal("released during a job")
	}

	h.host.lingering = true
	h.finish("zb-1")
	h.ticks(3)
	if h.s.Released(h.now, "ai") {
		t.Fatal("released before the memory returned")
	}
	h.host.set(func(f *fakeHost) { f.lingering = false; delete(f.guests, "zb-1") })
	h.tick()
	if !h.s.Released(h.now, "ai") || h.s.Released(h.now, "render") {
		t.Fatal("no receipt for the holder")
	}
	if h.s.Released(h.now.Add(sampleFresh), "ai") {
		t.Fatal("receipt from a stale inventory")
	}

	// Every holder must hand back, and the drain survives a restart.
	if err := h.drain("render", false); err != nil {
		t.Fatal(err)
	}
	if err := h.drain("ai", true); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if r := h.ticks(3); r.Reason != "exclusive" {
		t.Fatalf("%+v", r)
	}
	if err := h.drain("render", true); err != nil {
		t.Fatal(err)
	}
	h.ticks(3)
	if len(h.names()) == 0 {
		t.Fatal("admission stayed closed")
	}
}

func TestDrainAuthentication(t *testing.T) {
	h := newHarness(t)
	req := DrainRequest{Host: "studio", Boot: "boot-1", Holder: "ai", Seq: 7, Expires: h.now.Add(MaxLease)}
	raw, sig, _ := SignDrain(testKey(1), req)
	if err := h.s.Drain(h.now, raw, sig); err == nil {
		t.Fatal("an owner key drained the host")
	}
	raw, sig, _ = SignDrain(h.launcher, req)
	if err := h.s.Drain(h.now, raw, sig); err != nil {
		t.Fatal(err)
	}
	if err := h.s.Drain(h.now, raw, sig); err == nil || !strings.Contains(err.Error(), "replayed") {
		t.Fatal(err)
	}
	h.s.cfg.Launcher = nil
	if err := h.s.Drain(h.now, raw, sig); err == nil {
		t.Fatal("drained without a configured launcher")
	}
}

func TestAssignmentRacingWithdrawalIsKept(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	h.host.busy = true
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	r := h.tick()
	h.ticks(2)
	h.want("zb-1")
	if len(h.host.destroyed) != 0 || len(h.s.state.Guests) != 1 || len(r.Alerts) == 0 || h.s.Released(h.now, "ai") {
		t.Fatalf("%+v %v", r, h.host.destroyed)
	}
}

func TestAmbiguousShutdownQuarantines(t *testing.T) {
	for name, fault := range map[string]func(*fakeHost, bool){
		"withdrawal unknown": func(f *fakeHost, on bool) {
			f.withdrawErr = nil
			if on {
				f.withdrawErr = errFake
			}
		},
		"shutdown failed": func(f *fakeHost, on bool) {
			f.destroyErr = nil
			if on {
				f.destroyErr = errFake
			}
		},
		"still listed": func(f *fakeHost, on bool) {
			f.lingering = on
			if !on {
				delete(f.guests, "zb-1")
			}
		},
		"incomplete inventory": func(f *fakeHost, on bool) { f.obs.Complete = !on },
	} {
		h := newHarness(t, func(c *Config) { c.Linux = 1 })
		h.demand[1] = []Job{linux(10, 1)}
		h.tick()
		h.host.set(func(f *fakeHost) { fault(f, true) })
		h.demand[1] = []Job{}
		h.ticks(14) // idle expiry
		h.demand[1] = []Job{linux(10, 2)}
		h.ticks(3)
		if len(h.host.started) != 1 || len(h.s.state.Guests) != 1 {
			t.Errorf("%s: released the charge: %+v", name, h.host.started)
		}
		if name == "withdrawal unknown" && len(h.host.destroyed) != 0 {
			t.Errorf("%s: destroyed a guest that may have a job", name)
		}
		h.host.set(func(f *fakeHost) { fault(f, false) })
		h.ticks(3)
		if len(h.host.started) != 2 {
			t.Errorf("%s: never recovered", name)
		}
	}
}

func TestUnknownGuestsAreNeverTouched(t *testing.T) {
	h := newHarness(t)
	h.host.guests["zb-77"] = &GuestState{Name: "zb-77", Ready: true}
	h.demand[1] = []Job{linux(10, 1)}
	r := h.ticks(3)
	h.want("zb-77")
	if r.Reason != "orphan" || len(r.Alerts) == 0 || len(h.host.withdrew)+len(h.host.destroyed) != 0 {
		t.Fatalf("%+v %v", r, h.host.destroyed)
	}
}

func TestScopeIsRecheckedBeforeAndAfterRegistration(t *testing.T) {
	h := newHarness(t)
	h.host.ineligible = map[int64]bool{10: true}
	h.demand[1] = []Job{linux(10, 1), linux(11, 2)}
	h.tick()
	if len(h.host.started) != 1 || h.host.started[0].Want.Repo != 11 {
		t.Fatal(h.host.started)
	}
	if r := h.tick(); r.Reason != "ineligible" {
		t.Fatalf("%+v", r)
	}
	h.host.set(func(f *fakeHost) { f.ineligible[11] = true })
	h.tick()
	h.want()

	// GitHub handing a runner another repository's job is reported, not stopped.
	h = newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	h.assign("zb-1", linux(11, 9))
	r := h.tick()
	h.want("zb-1", "zb-2") // its own job is uncovered again
	if len(r.Alerts) != 1 || !strings.Contains(r.Alerts[0], "outside its registration scope") {
		t.Fatalf("%+v", r)
	}
}

// secondJob makes a guest report another running job after its first, which a
// one-job runner cannot do.
func (h *harness) secondJob(name string, job Job) {
	h.host.set(func(f *fakeHost) { f.guests[name].Job, f.guests[name].Done = &job, false })
}

func TestSecondJobOnOneGuestIsReportedKeptAndNotServedAgain(t *testing.T) {
	h := newHarness(t)
	first, second := linux(10, 1), linux(10, 2)
	h.demand[1] = []Job{first}
	h.tick()
	h.assign("zb-1", first)
	h.tick()
	h.secondJob("zb-1", second)
	h.demand[1] = []Job{first, second} // the queue read still lists both

	kept := func() {
		t.Helper()
		for range 3 {
			r := h.tick()
			if len(r.Alerts) != 1 || !strings.Contains(r.Alerts[0], "second job 1/10/100/1/2") {
				t.Fatalf("%+v", r)
			}
		}
		h.want("zb-1")
		if len(h.host.started) != 1 || len(h.host.withdrew)+len(h.host.destroyed) != 0 ||
			len(h.s.state.Guests) != 1 || h.s.state.Guests[0].RAMMiB != 4352 ||
			!slices.Equal(h.s.state.Served, []string{first.Key(1), second.Key(1)}) {
			t.Fatal(h.host.started, h.host.destroyed, h.s.state)
		}
	}
	kept()
	h.restart()
	kept()

	h.finish("zb-1")
	h.ticks(3)
	h.restart()
	h.ticks(3)
	h.want()
	if len(h.host.started) != 1 || !slices.Equal(h.host.destroyed, []string{"zb-1"}) {
		t.Fatal(h.host.started, h.host.destroyed)
	}
}

func TestSecondJobClearsItsUnusedStart(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1), linux(10, 2)}
	h.ticks(2) // one guest for each
	h.assign("zb-1", h.demand[1][0])
	h.tick()
	h.secondJob("zb-1", h.demand[1][1])
	h.ticks(int(idleGrace/sampleStep) + 2) // the guest started for it expires
	h.want("zb-1")
	if len(h.host.started) != 2 || len(h.s.state.Tries) != 0 {
		t.Fatal(h.host.started, h.s.state.Tries)
	}
}

func TestSecondJobStopsAPendingShutdown(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	h.assign("zb-1", h.demand[1][0])
	h.tick()
	h.host.destroyErr = errFake
	h.finish("zb-1")
	h.ticks(2) // the listener is gone and the shutdown still to do

	h.secondJob("zb-1", linux(10, 2))
	h.host.set(func(f *fakeHost) { f.destroyErr = nil })
	h.ticks(3)
	h.want("zb-1")
	if len(h.host.destroyed) != 0 {
		t.Fatal("destroyed a guest with a running job")
	}
	h.finish("zb-1")
	h.ticks(2)
	h.want()
}

func TestRebootEndsEarlierSessions(t *testing.T) {
	h := newHarness(t)
	h.running(2)
	old := h.lease(1)
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	// Both guests survived the reboot, for example through an autostart.
	h.host.obs.Boot = "boot-2"
	h.demand = map[int64][]Job{}
	h.tick()
	h.tick()
	h.want("zb-1")
	if len(h.s.state.Holders) != 0 {
		t.Fatal("a drain outlived the process that asked for it")
	}
	if err := h.accept(old); err == nil || !strings.Contains(err.Error(), "stale boot") {
		t.Fatal(err)
	}
}

func TestRollbackToPriorSupervision(t *testing.T) {
	h := newHarness(t)
	h.running(2)
	if err := h.drain("rollback", false); err != nil {
		t.Fatal(err)
	}
	h.ticks(2)
	h.finish("zb-1")
	h.ticks(3)
	if !h.s.Released(h.now, "rollback") {
		t.Fatal("never drained")
	}
	// The operator restores the old autostart. This supervisor must then stay
	// closed, even if someone resumes it.
	h.host.obs.Autostart = true
	h.tick()
	if h.s.Released(h.now, "rollback") {
		t.Fatal("receipt while another supervisor can start guests")
	}
	if err := h.drain("rollback", true); err != nil {
		t.Fatal(err)
	}
	h.demand[1] = []Job{linux(10, 5)}
	if r := h.ticks(3); r.Reason != "autostart" {
		t.Fatalf("%+v", r)
	}
	h.want()
}

func TestGuestCarriesNoCredential(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	h.demand[2] = []Job{linux(20, 2)}
	h.ticks(2)
	a, b := h.host.started[0], h.host.started[1]
	if a.Name == b.Name || a.Owner == b.Owner || a.Want.Repo != 10 || b.Want.Repo != 20 {
		t.Fatalf("%+v %+v", a, b)
	}
	if _, err := h.s.Tick(context.Background(), h.now); err != nil {
		t.Fatal(err)
	}
}

func TestDisablingAppleLeavesLinuxRunning(t *testing.T) {
	h := newHarness(t)
	h.host.obs.AvailableMiB, h.host.obs.CPUs = 1<<20, 64
	h.demand[1] = []Job{apple(10, 1)}
	h.tick()
	h.assign("zb-1", h.demand[1][0])
	h.cfg.MacOS = 0
	h.restart()
	h.demand[1] = []Job{apple(10, 2), linux(10, 3)}
	h.ticks(8)
	h.want("zb-1", "zb-2")
	if len(h.host.started) != 2 || len(h.host.destroyed) != 0 {
		t.Fatal(h.host.started, h.host.destroyed)
	}
}

// A step the host reports as under way is quiet until the limit, then alerted.
// The guest stays charged throughout, restarts included.
func TestPendingRetirementIsQuietUntilTheLimit(t *testing.T) {
	pending := fmt.Errorf("synthetic: %w", ErrPending)
	for name, set := range map[string]func(*fakeHost, error){
		"withdrawal": func(f *fakeHost, err error) { f.withdrawErr = err },
		"shutdown":   func(f *fakeHost, err error) { f.destroyErr = err },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.demand[1] = []Job{linux(10, 1)}
			h.ticks(2)
			h.host.set(func(f *fakeHost) { set(f, pending) })
			if err := h.drain("ai", false); err != nil {
				t.Fatal(err)
			}
			first := h.now.Add(sampleStep)
			for h.now.Add(sampleStep).Sub(first) < pendingLimit {
				if r := h.tick(); len(r.Alerts) != 0 {
					t.Fatalf("alerted after %v: %v", h.now.Sub(first), r.Alerts)
				}
				if h.now.Sub(first) == pendingLimit/2 {
					h.restart()
				}
			}
			if r := h.tick(); len(r.Alerts) != 1 || !strings.Contains(r.Alerts[0], "quarantined") {
				t.Fatalf("at the limit: %v", r.Alerts)
			}
			h.want("zb-1")
			h.host.set(func(f *fakeHost) { set(f, errFake) })
			if r := h.tick(); len(r.Alerts) != 1 {
				t.Fatalf("a failure must alert: %v", r.Alerts)
			}
			h.host.set(func(f *fakeHost) { set(f, nil) })
			h.ticks(2)
			h.want()
		})
	}
}

func TestReceiptNeedsAnInventoryAfterTheDrainAndADrainOnDisk(t *testing.T) {
	h := newHarness(t)
	h.tick()
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	if h.s.Released(h.now, "ai") {
		t.Fatal("receipt from an inventory sampled before the drain")
	}
	h.tick()
	if !h.s.Released(h.now, "ai") {
		t.Fatal("no receipt")
	}

	path := h.s.path
	h.s.path = path + "/ledger.json" // below a file, so no write succeeds
	if err := h.drain("render", false); err == nil {
		t.Fatal("drain reported as recorded")
	}
	h.now = h.now.Add(sampleStep)
	h.host.set(func(f *fakeHost) { f.obs.At, f.obs.Watchdog = h.now, h.now })
	if _, err := h.s.Tick(context.Background(), h.now); err == nil {
		t.Fatal("tick saved")
	}
	if h.s.Released(h.now, "render") {
		t.Fatal("receipt for a drain a restart would forget")
	}
	h.s.path = path
	if !h.s.Released(h.now, "render") {
		t.Fatal("no receipt once the ledger was writable")
	}
}

func TestHoldersAreBounded(t *testing.T) {
	h := newHarness(t)
	for i := range maxHolders {
		if err := h.drain(fmt.Sprint("holder-", i), false); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.drain("one-more", false); err == nil {
		t.Fatal("accepted too many holders")
	}
	if err := h.drain("holder-0", false); err != nil {
		t.Fatal("a holder could not repeat its drain:", err)
	}
	if err := h.drain("holder-0", true); err != nil {
		t.Fatal(err)
	}
	if err := h.drain(strings.Repeat("a", maxHolder+1), false); err == nil {
		t.Fatal("accepted a long holder name")
	}
}
