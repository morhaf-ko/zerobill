package supervisor

import (
	"context"
	"os"
	"testing"
)

func (h *harness) resume() {
	h.t.Helper()
	if err := h.drain("ai", true); err != nil {
		h.t.Fatal(err)
	}
}

// drainAndTick takes the host for local work and runs the withdrawal.
func (h *harness) drainAndTick() {
	h.t.Helper()
	if err := h.drain("ai", false); err != nil {
		h.t.Fatal(err)
	}
	h.ticks(2)
}

func TestDrainingABootingGuestDoesNotSpendItsStart(t *testing.T) {
	for name, between := range map[string]func(*harness){
		"one process":                 func(*harness) {},
		"restart before the withdraw": (*harness).restart,
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.host.neverReady = true // every guest is still booting when drained
			job := linux(10, 1)
			h.demand[1] = []Job{job}
			const drains = maxTries + 2
			for i := range drains {
				h.ticks(2)
				if h.startsFor(job) != i+1 {
					t.Fatalf("%d starts before drain %d", h.startsFor(job), i+1)
				}
				if err := h.drain("ai", false); err != nil {
					t.Fatal(err)
				}
				between(h)
				h.ticks(2)
				h.want()
				if len(h.s.state.Tries) != 0 {
					t.Fatal("drain spent a start", h.s.state.Tries)
				}
				h.restart() // the refund is on disk
				h.tick()
				h.resume()
			}

			// Real boot failures afterwards still get three starts, no more.
			for range maxTries + 1 {
				h.ticks(3)
				h.elapse()
			}
			if h.startsFor(job) != drains+maxTries {
				t.Fatalf("%d starts, want %d", h.startsFor(job), drains+maxTries)
			}
			for _, g := range h.host.started {
				if g.Want != job {
					t.Fatal("started another attempt", g.Want)
				}
			}
		})
	}
}

// Each failure is already visible, or its guest unproven, when the drain
// withdraws it.
func TestDrainNeverGivesBackAFailedOrUnprovenStart(t *testing.T) {
	for name, fail := range map[string]struct {
		host       func(*fakeHost)        // before the start
		beforeTick func(*harness, string) // before the drain's first Tick
		afterward  func(*harness)         // undo, before admission resumes
	}{
		"start error":   {host: func(f *fakeHost) { f.startErr = errFake }},
		"runner exited": {beforeTick: func(h *harness, guest string) { h.finish(guest) }},
		"guest vanished": {beforeTick: func(h *harness, guest string) {
			h.host.set(func(f *fakeHost) { delete(f.guests, guest) })
		}},
		"boot limit passed": {beforeTick: func(h *harness, _ string) { h.now = h.now.Add(bootLimit) }},
		"no usable sample": {
			beforeTick: func(h *harness, _ string) { h.host.observeErr = os.ErrDeadlineExceeded },
			afterward:  func(h *harness) { h.host.observeErr = nil },
		},
		"guest missing from a partial inventory": {
			beforeTick: func(h *harness, guest string) {
				h.host.set(func(f *fakeHost) { f.obs.Complete = false; delete(f.guests, guest) })
			},
			afterward: func(h *harness) { h.host.obs.Complete = true },
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.host.neverReady = true
			if fail.host != nil {
				fail.host(h.host)
			}
			job := linux(10, 1)
			h.demand[1] = []Job{job}
			for range maxTries + 2 {
				h.ticks(3)
				if names := h.names(); len(names) > 0 && fail.beforeTick != nil {
					if err := h.drain("ai", false); err != nil {
						t.Fatal(err)
					}
					fail.beforeTick(h, names[0])
					h.tick()
				}
				h.drainAndTick()
				if fail.afterward != nil {
					fail.afterward(h)
					h.ticks(2)
				}
				h.restart()
				h.tick()
				h.resume()
			}
			h.ticks(3)
			if h.startsFor(job) != maxTries {
				t.Fatalf("%d starts", h.startsFor(job))
			}
		})
	}
}

// startRecorder keeps the ledger as it stood while Start had not yet returned.
type startRecorder struct {
	*fakeHost
	path   string
	during []byte
}

func (r *startRecorder) Start(ctx context.Context, g Guest) (err error) {
	if r.during, err = os.ReadFile(r.path); err != nil {
		return err
	}
	return r.fakeHost.Start(ctx, g)
}

func TestDrainDoesNotGiveBackAStartThatNeverReturned(t *testing.T) {
	h := newHarness(t)
	h.host.neverReady = true
	recorder := &startRecorder{fakeHost: h.host, path: h.path}
	h.s.host = recorder
	job := linux(10, 1)
	h.demand[1] = []Job{job}
	h.tick()

	// The process stops inside Start, and a drain is on record when it returns.
	// Tick's lock rules that out today; the ledger alone must not rely on it.
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.path, recorder.during, 0o600); err != nil {
		t.Fatal(err)
	}
	h.open()
	h.s.state.Holders = []string{"ai"}
	h.ticks(2)
	h.want()
	if got := h.s.state.Tries[job.Key(1)]; got != 1 {
		t.Fatalf("%d starts on record, want 1", got)
	}
}

// The drain arrives while a Tick rechecks the booting guest's repository, after
// the Tick has reconciled. Losing that guest spends no start.
func TestADrainDuringARecheckDoesNotSpendABootingGuestsStart(t *testing.T) {
	h := newHarness(t)
	h.host.neverReady = true
	h.demand[1] = []Job{linux(10, 1)}
	for i := range maxTries + 1 {
		h.host.entering = nil
		if r := h.tick(); r.Started == "" {
			t.Fatalf("start %d: %q %v", i, r.Reason, r.Alerts)
		}
		h.host.entering = func(call string) {
			if call == "verify" {
				h.host.entering = nil
				if err := h.drain("ai", false); err != nil {
					t.Error(err)
				}
			}
		}
		h.ticks(3)
		if len(h.s.state.Guests)+len(h.s.state.Tries) != 0 {
			t.Fatalf("drain %d: %+v %v", i, h.s.state.Guests, h.s.state.Tries)
		}
		h.resume()
	}
}
