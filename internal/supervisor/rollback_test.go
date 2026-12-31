package supervisor

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// A clock set back an hour must not stop the idle and boot limits. Each starts
// over from the first Tick that sees the earlier time, even when a new lease
// keeps the guest before that Tick.
func TestAClockSetBackRestartsTheIdleAndBootLimits(t *testing.T) {
	for name, c := range map[string]struct {
		neverReady bool
		limit      time.Duration
	}{
		"idle":    {limit: idleGrace},
		"booting": {neverReady: true, limit: bootLimit},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.host.neverReady = c.neverReady
			h.demand[1] = []Job{linux(10, 1)}
			h.ticks(2)
			h.demand[1] = []Job{}
			h.now = h.now.Add(-time.Hour)
			h.tick() // the limit starts over here
			h.now = h.now.Add(c.limit - 2*sampleStep)
			h.tick() // one sample short of it
			h.want("zb-1")
			h.ticks(2)
			h.want()
		})
	}
}

// Nor may it put off the quarantine alert for a withdrawal or shutdown that
// stays pending, in the same process or after a restart.
func TestAClockSetBackRestartsTheQuarantineLimit(t *testing.T) {
	pending := fmt.Errorf("synthetic: %w", ErrPending)
	for name, stall := range map[string]func(*fakeHost){
		"withdrawal": func(f *fakeHost) { f.withdrawErr = pending },
		"shutdown":   func(f *fakeHost) { f.destroyErr = pending },
	} {
		for _, restarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s restarted=%t", name, restarted), func(t *testing.T) {
				h := newHarness(t)
				h.demand[1] = []Job{linux(10, 1)}
				h.ticks(2)
				h.host.set(stall)
				h.demand[1] = []Job{}
				h.ticks(int(idleGrace/sampleStep) + 1)
				if g := h.s.state.Guests; len(g) != 1 || g[0].Pending.IsZero() {
					t.Fatalf("nothing pending: %+v", h.s.state)
				}
				h.now = h.now.Add(-time.Hour)
				if restarted {
					h.restart()
				}
				quarantined := func(r Report) bool {
					return slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, "quarantined") })
				}
				h.tick() // the limit starts over here
				h.now = h.now.Add(pendingLimit - 2*sampleStep)
				if r := h.tick(); quarantined(r) { // one sample short of it
					t.Fatalf("alerted before the limit: %v", r.Alerts)
				}
				if r := h.ticks(2); !quarantined(r) {
					t.Fatalf("no alert at the limit: %+v", h.s.state.Guests[0])
				}
			})
		}
	}
}

// As for Cutoff, a caller's time read long ago is not the clock going back, so
// it must not date a guest's timers back and end them early.
func TestAnOldCallerTimeDoesNotRestartAGuestsTimers(t *testing.T) {
	h := newHarness(t)
	h.now = time.Now()
	h.demand[1] = []Job{linux(10, 1)}
	h.ticks(2)
	since := h.s.state.Guests[0].Since
	if _, err := h.s.Tick(context.Background(), time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if g := h.s.state.Guests; len(g) != 1 || !g[0].Since.Equal(since) {
		t.Fatalf("idle since %v: %+v", since, h.s.state)
	}
}
