package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	h.ticks(2)
	if h.s.Released(h.now, "ai") {
		t.Fatal("receipt on the second sample since the drain")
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
	for range 2 {
		h.advance()
		if _, err := h.s.Tick(context.Background(), h.now); err == nil {
			t.Fatal("tick saved")
		}
	}
	if h.s.Released(h.now, "render") {
		t.Fatal("receipt for a drain a restart would forget")
	}
	h.s.path = path
	if !h.s.Released(h.now, "render") {
		t.Fatal("no receipt once the ledger was writable")
	}
}

// A host with a guest keeps its sampling interval through a drain.
func TestOnlyADrainOfAnEmptyHostAsksForEarlySamples(t *testing.T) {
	h := newHarness(t)
	h.running(1)
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	if h.s.AwaitsSamples() {
		t.Fatal("early samples asked for beside a guest")
	}

	h = newHarness(t)
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, true, true, false} {
		if got := h.s.AwaitsSamples(); got != want {
			t.Fatalf("awaits %v, want %v", got, want)
		}
		h.tick()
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

// A sample from before a start or shutdown ended does not list what that call
// left behind, so it releases nothing. The ledger dates each such call, and says
// while it runs that it has not returned.
func TestASampleFromDuringAStartOrShutdownReleasesNothing(t *testing.T) {
	for _, call := range []string{"start", "destroy"} {
		t.Run(call, func(t *testing.T) {
			h := newHarness(t)
			h.host.lingering = true // shutdown accepted, the VM still there
			var during Observation
			h.host.entering = func(got string) {
				if got != call {
					return
				}
				if l, err := loadLedger(h.path); err != nil || !l.Calling {
					t.Errorf("ledger during %s: calling %v, %v", call, l.Calling, err)
				}
				h.host.set(func(f *fakeHost) {
					during = f.obs // lists no guest
					during.At = during.At.Add(time.Nanosecond)
				})
			}
			h.demand[1] = []Job{linux(10, 1)}
			h.tick()
			if call == "destroy" {
				h.assign("zb-1", h.demand[1][0])
				h.tick()
				h.finish("zb-1")
				h.tick()
			}
			l, err := loadLedger(h.path)
			if err != nil || l.Calling || l.Cutoff.Before(h.now) {
				t.Fatalf("ledger after %s: %+v %v", call, l, err)
			}
			withdrew, destroyed := len(h.host.withdrew), len(h.host.destroyed)
			h.host.cached = &during
			h.demand[1] = append(h.demand[1], linux(10, 2))
			for i := range 2 {
				r := h.tick()
				// The repeat is also a new baseline, which holds on its own.
				if want := []string{"outdated", "baseline"}[i]; r.Reason != want || r.Started != "" {
					t.Fatalf("tick %d: %+v", i, r)
				}
				st, err := h.s.Status()
				if err != nil || !st.Unverified {
					t.Fatalf("%+v %v", st, err)
				}
			}
			if len(h.s.state.Guests) != 1 || len(h.host.withdrew) != withdrew || len(h.host.destroyed) != destroyed {
				t.Fatalf("%+v %v %v", h.s.state.Guests, h.host.withdrew, h.host.destroyed)
			}
			h.want("zb-1")
		})
	}
}

// The process may end inside a call. The restarted one cannot know when the call
// ended, so only samples taken after its first Tick began count.
func TestACallThatNeverReturnedIsDatedAtTheNextTick(t *testing.T) {
	h := newHarness(t)
	var mid []byte
	h.host.entering = func(call string) {
		if call == "start" {
			var err error
			if mid, err = os.ReadFile(h.path); err != nil {
				t.Error(err)
			}
		}
	}
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	h.host.entering = nil
	during := h.host.obs // lists no guest
	during.At = h.now.Add(2 * time.Second)
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.path, mid, 0o600); err != nil {
		t.Fatal(err)
	}
	h.open()
	h.host.cached = &during
	// No shutdown succeeds yet, so nothing but the restart itself has dated the
	// ledger when the first Tick reads the sample.
	h.host.withdrawErr = errors.New("synthetic")
	h.tick()
	if st, err := h.s.Status(); err != nil || !st.Unverified {
		t.Fatalf("a sample from during the lost call was verified: %+v %v", st, err)
	}
	h.host.withdrawErr = nil
	// Without a lease the restarted process shuts the unused guest down. The
	// sample does not show that it is gone, so the charge stays.
	for range 2 {
		h.tick()
		if len(h.s.state.Guests) != 1 {
			t.Fatalf("released: %+v", h.s.state)
		}
	}
	h.host.cached, h.demand[1] = nil, nil
	h.tick()
	if len(h.s.state.Guests) != 0 {
		t.Fatalf("still charged: %+v", h.s.state.Guests)
	}
}

// A receipt after a restart needs a sample taken after the drain. That sample
// may be older than the Tick that reads it.
func TestARestartKeepsTheDrainsCutoff(t *testing.T) {
	h := newHarness(t)
	h.advance()
	drained := h.now
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	h.restart()
	sample := h.host.obs
	h.host.cached = &sample
	for _, c := range []struct {
		taken   time.Time
		receipt bool
	}{{drained.Add(-time.Second), false}, {drained, false}, {drained.Add(time.Second), true}} {
		sample.At = c.taken
		h.tick()
		if got := h.s.Released(h.now, "ai"); got != c.receipt {
			t.Errorf("sample %v after the drain: receipt %v", c.taken.Sub(drained), got)
		}
	}
}

// receipts ticks once for each expected answer to the holder "ai".
func (h *harness) receipts(want ...bool) {
	h.t.Helper()
	for i, w := range want {
		h.tick()
		if got := h.s.Released(h.now, "ai"); got != w {
			h.t.Fatalf("tick %d: receipt %v", i, got)
		}
	}
}

// The clock is set back ten seconds and no Tick has run since. The inventory
// from before the drain is then stamped later than the drain, so only the order
// of events shows that it is too old.
func TestNoReceiptFromBeforeADrainAfterAClockSetBack(t *testing.T) {
	h := newHarness(t)
	h.ticks(3)
	before := h.host.obs // the meter's last sample, finished before the drain
	h.now = h.now.Add(-10 * time.Second)
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	// The last Tick's inventory, once the clock has passed its stamp again.
	if h.s.Released(before.At.Add(time.Second), "ai") {
		t.Fatal("receipt from the inventory before the drain")
	}
	// A meter that keeps answering with that sample earns none either.
	h.host.cached = &before
	h.receipts(false, false, false, false)
	h.host.cached = nil
	// The repeated sample was the first one read since the drain.
	h.receipts(false, true)
}

func TestASampleReadWhileADrainArrivesIsNotCounted(t *testing.T) {
	h := newHarness(t)
	p := h.hold("observe")
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	p.finishTick()
	h.receipts(false, false, true)
	// A second holder's drain starts the count again for everyone.
	if err := h.drain("render", false); err != nil {
		t.Fatal(err)
	}
	h.receipts(false, false, true)
	h.restart()
	if h.s.Released(h.now, "ai") {
		t.Fatal("receipt before the restarted supervisor has read the host")
	}
	h.receipts(false, false, true)
}

// Released is told an old time, as after a sleep or a clock set back between the
// caller reading it and asking. The supervisor's own clock still ages the
// inventory out.
func TestAnOldTimeDoesNotKeepAReceiptFresh(t *testing.T) {
	h := newHarness(t)
	pass := h.slowness()
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	h.receipts(false, false, true)
	pass(sampleFresh - time.Second)
	if !h.s.Released(h.now, "ai") {
		t.Fatal("no receipt")
	}
	pass(time.Second)
	if h.s.Released(h.now, "ai") {
		t.Fatal("receipt from an inventory 15 seconds old")
	}
}

// The directory sync fails after the rename has put the resume on disk. The
// resume is refused, so the disk has to say held again.
func TestAResumeThatFailsAfterTheRenameLeavesTheDrainOnDisk(t *testing.T) {
	h := newHarness(t)
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	h.ticks(2)
	dir := filepath.Dir(h.path)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	// Write and search only: files can be renamed, the directory cannot be opened.
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	err := h.drain("ai", true)
	if e := os.Chmod(dir, 0o700); e != nil {
		t.Fatal(e)
	}
	if err == nil {
		t.Skip("permissions are not enforced for this user")
	}
	// Read before any Tick, as a process that stopped here would leave it.
	l, err := loadLedger(h.path)
	if err != nil || !slices.Equal(l.Holders, []string{"ai"}) {
		t.Fatalf("on disk: %v %v", l.Holders, err)
	}
	h.tick()
	if !h.s.Released(h.now, "ai") {
		t.Fatal("no receipt for a drain that still holds")
	}
}

// A clock set back an hour must not leave the ledger's cutoff ahead of every
// sample for that hour. Samples still have to be newer than the new cutoff.
func TestAClockSetBackDoesNotHoldChargesOrReceipts(t *testing.T) {
	for _, mode := range []string{"running", "restart", "reboot"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			h.running(2) // zb-1 has a job, zb-2 listens
			h.demand[1] = h.demand[1][:1]
			h.finish("zb-2")
			h.tick() // zb-2 is shut down and still charged
			h.now = h.now.Add(-time.Hour)
			switch mode {
			case "restart":
				h.restart()
			case "reboot":
				h.restart()
				h.host.obs.Boot, h.host.guests = "boot-2", map[string]*GuestState{}
			}
			// Neither a sample taken just before the next Tick nor one stamped by
			// the earlier clock proves anything.
			sample := h.host.obs
			h.host.cached = &sample
			for i, at := range []time.Time{h.now.Add(4 * time.Second), h.now.Add(4 * time.Second), h.now.Add(time.Hour)} {
				sample.At, sample.Watchdog = at, h.now.Add(sampleStep)
				h.tick()
				if len(h.s.state.Guests) != 2 {
					t.Fatalf("stale sample %d released: %+v", i, h.s.state.Guests)
				}
			}
			h.host.cached = nil
			h.ticks(2)
			if mode == "reboot" { // every VM went with the boot
				if len(h.s.state.Guests) != 0 {
					t.Fatalf("%+v", h.s.state.Guests)
				}
			} else {
				if g := h.s.state.Guests; len(g) != 1 || g[0].Name != "zb-1" || g[0].Phase != assigned ||
					slices.Contains(h.host.withdrew, "zb-1") {
					t.Fatalf("%+v %v", g[0], h.host.withdrew)
				}
				h.finish("zb-1")
			}
			h.demand[1] = nil
			if err := h.drain("ai", false); err != nil {
				t.Fatal(err)
			}
			h.ticks(3)
			if !h.s.Released(h.now, "ai") {
				t.Fatalf("no receipt: %+v", h.s.state)
			}
		})
	}
}

// A caller's time read long ago is not the clock going back, so it must not
// move the drain's cutoff back with it. A small step back moves nothing either.
func TestAnOldCallerTimeDoesNotMoveTheCutoffBack(t *testing.T) {
	for name, past := range map[string]func(*harness) time.Time{
		"read a minute ago": func(*harness) time.Time { return time.Now().Add(-time.Minute) },
		"set back a little": func(h *harness) time.Time { return h.now.Round(0).Add(-ClockSkew) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.now = time.Now()
			if err := h.drain("ai", false); err != nil {
				t.Fatal(err)
			}
			if _, err := h.s.Tick(context.Background(), past(h)); err != nil {
				t.Fatal(err)
			}
			if l, err := loadLedger(h.path); err != nil || !l.Cutoff.Equal(h.now) {
				t.Fatalf("cutoff %v, want %v: %v", l.Cutoff, h.now, err)
			}
		})
	}
}

// An expired lease stays expired, and one the clock has run backwards past is
// not believed. Only a new signed lease restores authority, and a job already
// running is left alone throughout.
func TestSettingTheClockBackRevivesNoLease(t *testing.T) {
	for name, back := range map[string]time.Duration{"an hour": time.Hour, "to well before it expired": 65 * time.Second} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.running(1)
			queued := []Job{h.demand[1][0], linux(10, 2)}
			h.demand = map[int64][]Job{}
			h.advance()
			old := h.lease(1)
			old.Jobs = queued
			if err := h.accept(old); err != nil {
				t.Fatal(err)
			}
			h.now = h.now.Add(time.Minute)
			h.ticks(2)
			h.now = h.now.Add(-back)
			for range 4 {
				if r := h.tick(); r.Started != "" {
					t.Fatalf("started %s on an expired lease", r.Started)
				}
			}
			if h.s.state.Guests[0].Phase != assigned || len(h.host.withdrew) != 0 {
				t.Fatalf("%+v %v", h.s.state.Guests[0], h.host.withdrew)
			}
			if err := h.accept(old); err == nil {
				t.Fatal("the old lease was accepted again")
			}
			h.demand[1] = queued
			if r := h.tick(); r.Started != "zb-2" {
				t.Fatalf("a new lease: %+v", r)
			}
		})
	}
}

// No Tick need have seen the expiry: the lease also ends on the supervisor's own
// clock, whatever the caller's says.
func TestALeaseEndsAfterItsLifetimeWhateverTheCallersTimeSays(t *testing.T) {
	h := newHarness(t)
	clock := time.Unix(5_000_000, 0)
	h.s.clock = func() time.Time { return clock }
	if err := h.accept(h.lease(1)); err != nil {
		t.Fatal(err)
	}
	l := h.lease(1)
	l.Jobs = []Job{linux(10, 1)}
	if err := h.accept(l); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(MaxLease)
	// The caller's time says nearly the whole lease remains.
	h.advance()
	r, err := h.s.Tick(context.Background(), h.now)
	if err != nil || r.Started != "" || r.Reason != "lease" {
		t.Fatalf("%+v %v", r, err)
	}
}

// A lease that has not expired, seen from a clock set back an hour, ends at once
// rather than running out its lifetime.
func TestALeaseDatedFurtherOffThanAnyAcceptedOneEndsAtOnce(t *testing.T) {
	h := newHarness(t)
	l := h.lease(1)
	l.Jobs = []Job{linux(10, 1)}
	if err := h.accept(l); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(-time.Hour)
	h.ticks(1) // the first sample of the earlier time is a new baseline
	if r := h.tick(); r.Started != "" || r.Reason != "lease" {
		t.Fatalf("%+v", r)
	}
}
