package supervisor

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// held is one host call a test keeps open.
type held struct {
	t       *testing.T
	release func()
	ticked  chan Report
}

// promptly fails if f waits for the held host call.
func promptly(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s waited for the host", what)
	}
}

// hold moves time on one sample, starts a Tick and returns once it is inside the
// first such host call.
func (h *harness) hold(call string) *held {
	h.t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var once, released sync.Once
	h.host.set(func(f *fakeHost) {
		f.entering = func(got string) {
			if got != call {
				return
			}
			once.Do(func() { close(entered); <-release })
		}
	})
	p := &held{t: h.t, ticked: make(chan Report, 1), release: func() { released.Do(func() { close(release) }) }}
	// A test that fails early must not leave the Tick stuck.
	h.t.Cleanup(p.release)
	h.advance()
	s, now := h.s, h.now
	go func() {
		r, err := s.Tick(context.Background(), now)
		if err != nil {
			h.t.Error(err)
		}
		p.ticked <- r
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		h.t.Fatalf("no %s call", call)
	}
	return p
}

// finishTick lets the held call return and waits for its Tick.
func (p *held) finishTick() (r Report) {
	p.t.Helper()
	p.release()
	promptly(p.t, "the released tick", func() { r = <-p.ticked })
	return r
}

func TestSlowHostCallsDoNotBlockDrainsOrStatus(t *testing.T) {
	for call, prepare := range map[string]func(*harness){
		"observe": func(*harness) {},
		"verify":  func(*harness) {},
		"start":   func(*harness) {},
		"withdraw": func(h *harness) {
			h.tick()
			h.demand[1] = nil
			h.drain("earlier", false)
		},
		"destroy": func(h *harness) {
			h.tick()
			h.demand[1] = nil
			h.drain("earlier", false)
		},
	} {
		t.Run(call, func(t *testing.T) {
			h := newHarness(t)
			h.demand[1] = []Job{linux(10, 1)}
			prepare(h)
			if h.demand[1] != nil {
				if err := h.accept(h.lease(1)); err != nil {
					t.Fatal(err)
				}
			}
			p := h.hold(call)
			promptly(t, "Status", func() { h.s.Status() })
			promptly(t, "a drain", func() {
				if err := h.drain("ai", false); err != nil {
					t.Error(err)
				}
			})
			promptly(t, "DrainState", func() {
				if st, err := h.s.DrainState("ai"); err != nil || !st.Held {
					t.Error(st, err)
				}
			})
			promptly(t, "Released", func() {
				if h.s.Released(h.now, "ai") {
					t.Error("released during a tick that began before the drain")
				}
			})
			promptly(t, "a lease", func() {
				if err := h.accept(h.lease(1)); err != nil {
					t.Error(err)
				}
			})
			p.finishTick()
		})
	}
}

func TestDrainDuringASlowCallStopsTheStart(t *testing.T) {
	for _, call := range []string{"observe", "verify"} {
		t.Run(call, func(t *testing.T) {
			h := newHarness(t)
			h.demand[1] = []Job{linux(10, 1)}
			if err := h.accept(h.lease(1)); err != nil {
				t.Fatal(err)
			}
			p := h.hold(call)
			promptly(t, "a drain", func() {
				if err := h.drain("ai", false); err != nil {
					t.Error(err)
				}
			})
			if r := p.finishTick(); r.Started != "" || r.Reason != "exclusive" {
				t.Fatalf("%+v", r)
			}
			h.want()
			if len(h.s.state.Guests)+len(h.s.state.Tries) != 0 {
				t.Fatal("left a charge for a guest that never started", h.s.state)
			}
		})
	}
}

// slowness stands in for the time a host call takes. Set it before the Tick.
func (h *harness) slowness() (pass func(time.Duration)) {
	var passed atomic.Int64
	h.s.clock = func() time.Time { return time.Unix(0, passed.Load()) }
	return func(d time.Duration) { passed.Add(int64(d)) }
}

// The gates that stop a start are read again after the last host call before it.
func TestAuthorityThatMovesDuringVerifyStopsTheStart(t *testing.T) {
	replace := func(change func(*Lease)) func(*harness, func(time.Duration)) {
		return func(h *harness, _ func(time.Duration)) {
			l := h.lease(1)
			change(&l)
			if err := h.accept(l); err != nil {
				h.t.Error(err)
			}
		}
	}
	for _, c := range []struct {
		name, reason string
		setup        func(*harness)
		during       func(*harness, func(time.Duration))
	}{
		// A controller releases an attempt once Status shows a newer lease and no
		// guest, so starting it from the older lease could run it on two hosts.
		{name: "the job left the lease", reason: "no demand", during: replace(func(l *Lease) { l.Jobs = nil })},
		{name: "the repository is withheld", reason: "no demand", during: replace(func(l *Lease) { l.Withheld = []int64{10} })},
		{name: "the limit fell", reason: "slots", during: replace(func(l *Lease) { l.Limit = 0 })},
		{name: "the lease expired", reason: "lease",
			during: func(_ *harness, pass func(time.Duration)) { pass(10 * time.Second) }},
		{name: "the sample went stale", reason: "stale",
			during: func(_ *harness, pass func(time.Duration)) { pass(sampleFresh) }},
		{name: "the watchdog went quiet", reason: "watchdog",
			setup:  func(h *harness) { h.noBeat = true },
			during: func(_ *harness, pass func(time.Duration)) { pass(11 * time.Second) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			if c.setup != nil {
				c.setup(h)
			}
			pass := h.slowness()
			h.demand[1] = []Job{linux(10, 1)}
			l := h.lease(1)
			if c.reason == "lease" {
				l.Expires = h.now.Add(sampleStep + 7*time.Second)
			}
			if err := h.accept(l); err != nil {
				t.Fatal(err)
			}
			p := h.hold("verify")
			promptly(t, "the change", func() { c.during(h, pass) })
			if r := p.finishTick(); r.Started != "" || r.Reason != c.reason {
				t.Fatalf("%+v", r)
			}
			st, err := h.s.Status()
			if err != nil || st.Seq[1] != h.seq || len(st.Guests)+len(h.s.state.Tries) != 0 {
				t.Fatalf("%+v %v", st, err)
			}
			h.want()
		})
	}
}

func TestDrainDuringAStartKeepsTheCharge(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	if err := h.accept(h.lease(1)); err != nil {
		t.Fatal(err)
	}
	p := h.hold("start")
	// The charge is on disk before the host is asked to act on it.
	disk, err := loadLedger(h.path)
	if err != nil || len(disk.Guests) != 1 || disk.Tries[linux(10, 1).Key(1)] != 1 {
		t.Fatalf("%+v %v", disk, err)
	}
	promptly(t, "a drain", func() {
		if err := h.drain("ai", false); err != nil {
			t.Error(err)
		}
	})
	want := []Commitment{{Owner: 1, Live: true, Listening: linux(10, 1).Key(1)}}
	if st, _ := h.s.Status(); !slices.Equal(st.Guests, want) || st.Closed != "exclusive" || h.s.Released(h.now, "ai") {
		t.Fatalf("%+v", st)
	}
	p.finishTick()
	h.want("zb-1")
	if h.s.Released(h.now, "ai") {
		t.Fatal("released with a guest just started")
	}
	h.ticks(2)
	h.want()
	if h.s.Released(h.now, "ai") {
		t.Fatal("receipt on the second sample since the drain")
	}
	h.tick()
	if !h.s.Released(h.now, "ai") {
		t.Fatal("no receipt")
	}
}

func TestDrainDuringARecheckWithdrawsEveryListenerAtOnce(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1), linux(10, 2)}
	h.ticks(3)
	h.want("zb-1", "zb-2")
	p := h.hold("verify")
	promptly(t, "a drain", func() {
		if err := h.drain("ai", false); err != nil {
			t.Error(err)
		}
	})
	p.finishTick()
	h.want()
}

// A launcher may drain between any two host calls. Nothing starts after it, and
// no receipt covers a guest that is still there.
func TestDrainAtAnyHostCallStopsLaterStarts(t *testing.T) {
	for at := 1; ; at++ {
		h := newHarness(t)
		h.demand[1] = []Job{linux(10, 1), linux(10, 2), linux(10, 3)}
		calls, drained, allowed := 0, false, 0
		h.host.entering = func(call string) {
			if calls++; calls == at {
				allowed = len(h.host.started)
				if call == "start" {
					allowed++ // already charged when the drain came
				}
				promptly(t, "a drain", func() {
					if err := h.drain("ai", false); err != nil {
						t.Error(err)
					}
				})
				drained = true
			}
			if drained && h.s.Released(h.now, "ai") && len(h.names()) != 0 {
				t.Errorf("call %d, %s: released with guests %v", calls, call, h.names())
			}
		}
		h.ticks(6)
		if !drained {
			return // every call has had its turn
		}
		h.host.entering = nil
		h.ticks(3) // a receipt needs the third sample read since the drain
		if len(h.host.started) != allowed || len(h.names()) != 0 || !h.s.Released(h.now, "ai") {
			t.Fatalf("drain at call %d: %d starts, %d allowed, guests %v", at, len(h.host.started), allowed, h.names())
		}
	}
}

// Run with -race: every method that does not tick, against a Tick that does.
func TestEverythingElseMayRunBesideATick(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1), linux(10, 2)}
	now, stop := h.now, make(chan struct{})
	var others sync.WaitGroup
	repeat := func(f func(seq uint64)) {
		others.Go(func() {
			for seq := uint64(1); ; seq++ {
				select {
				case <-stop:
					return
				case <-time.After(time.Millisecond):
					f(seq)
				}
			}
		})
	}
	repeat(func(uint64) { h.s.Status() })
	repeat(func(uint64) { h.s.DrainState("ai"); h.s.Released(now, "ai") })
	repeat(func(uint64) { h.s.Retry(2) })
	repeat(func(seq uint64) {
		raw, sig, err := SignLease(h.keys[2], Lease{Owner: 2, Host: "studio", Boot: "boot-1", Writer: "other", Seq: seq,
			Expires: now.Add(MaxLease), Limit: 1, JobMemoryMiB: 2048, Jobs: []Job{linux(20, 1)}})
		if err == nil {
			err = h.s.Accept(now, raw, sig)
		}
		if err != nil {
			t.Error(err)
		}
	})
	repeat(func(seq uint64) {
		raw, sig, err := SignDrain(h.launcher, DrainRequest{Host: "studio", Boot: "boot-1", Holder: "ai", Seq: seq,
			Expires: now.Add(MaxLease), Resume: seq%2 == 0})
		if err == nil {
			err = h.s.Drain(now, raw, sig)
		}
		if err != nil {
			t.Error(err)
		}
	})
	h.ticks(5)
	close(stop)
	others.Wait()
}

func TestTicksDoNotOverlapAndCloseWaitsForThem(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	if err := h.accept(h.lease(1)); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan string, 16), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	h.host.entering = func(call string) {
		entered <- call
		<-release
	}
	t.Cleanup(let)
	h.advance()
	s, now := h.s, h.now
	ticked, closed := make(chan struct{}, 2), make(chan struct{})
	tick := func() {
		defer func() { ticked <- struct{}{} }()
		if _, err := s.Tick(context.Background(), now); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
	}
	go tick()
	<-entered
	go tick()
	go func() {
		defer close(closed)
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	select {
	case call := <-entered:
		t.Fatalf("a second %s call during one Tick", call)
	case <-closed:
		t.Fatal("closed during a Tick")
	case <-time.After(100 * time.Millisecond):
	}
	promptly(t, "Status beside a waiting Close", func() { s.Status() })
	if other, err := Open(h.cfg, h.path, h.host); err == nil {
		other.Close()
		t.Fatal("a second supervisor opened the ledger during a Tick")
	}
	let()
	promptly(t, "both ticks and Close", func() { <-ticked; <-ticked; <-closed })
}

func TestStatusShowsWhatNoLedgerExplains(t *testing.T) {
	h := newHarness(t)
	pass := h.slowness()
	check := func(when string, strays int, unverified bool) {
		t.Helper()
		st, err := h.s.Status()
		if err != nil || st.Strays != strays || st.Unverified != unverified || len(st.Guests) != 0 {
			t.Fatalf("%s: %+v %v", when, st, err)
		}
	}
	h.tick()
	check("empty", 0, false)
	h.host.guests["zb-99"] = &GuestState{Name: "zb-99", Ready: true}
	h.tick()
	check("an unlisted guest", 1, false)
	delete(h.host.guests, "zb-99")
	h.host.obs.Complete = false
	h.tick()
	check("a partial inventory", 0, true)
	h.host.obs.Complete = true
	h.tick()
	h.host.observeErr = errFake
	h.tick()
	check("no inventory", 0, true)
	h.host.observeErr = nil
	h.restart()
	pass = h.slowness()
	check("since a restart", 0, true)
	h.tick()

	// An answer while the host is slow must not pass an old inventory off as new.
	p := h.hold("observe")
	check("a slow read", 0, false)
	pass(sampleFresh)
	check("a read slower than a sample stays fresh", 0, true)
	p.finishTick()
}

// A sample ages while the host is read. One that is too old on arrival is no
// evidence, and one that is nearly so does not last because it just arrived.
func TestASlowReadDoesNotFreshenTheSample(t *testing.T) {
	for _, c := range []struct {
		name  string
		old   time.Duration // its age when the Tick asks
		read  time.Duration
		valid bool
	}{
		{"too old on arrival", 11 * time.Second, 5 * time.Second, false},
		{"nearly too old on arrival", 9 * time.Second, 5 * time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			pass := h.slowness()
			if err := h.drain("ai", false); err != nil {
				t.Fatal(err)
			}
			h.ticks(2)                     // so the slow one below is the third
			h.now = h.now.Add(time.Minute) // well after the drain
			h.host.set(func(f *fakeHost) { f.obs.At, f.obs.Watchdog = h.now.Add(-c.old), h.now })
			h.host.entering = func(string) { pass(c.read) }
			r, err := h.s.Tick(context.Background(), h.now)
			if err != nil {
				t.Fatal(err)
			}
			arrived := h.now.Add(c.read)
			st, _ := h.s.Status()
			if st.Unverified == c.valid || h.s.Released(arrived, "ai") != c.valid {
				t.Fatalf("%+v %+v released %v", r, st, h.s.Released(arrived, "ai"))
			}
			// Either way, it is gone one second after the sample turns 15 s old.
			pass(2 * time.Second)
			if st, _ = h.s.Status(); !st.Unverified || h.s.Released(arrived.Add(2*time.Second), "ai") {
				t.Fatalf("an old sample still proves the host empty: %+v", st)
			}
		})
	}
}

// A write that fails before a host call must not be forgotten when a later one
// works: withdrawal goes on, but nothing new starts and the Tick reports it.
func TestAWriteThatFailsAroundAHostCallStopsAdmission(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1), linux(10, 2)}
	h.tick()
	h.advance()
	if err := h.accept(h.lease(1)); err != nil {
		t.Fatal(err)
	}
	path := h.s.path
	h.host.entering = func(call string) {
		switch call {
		case "observe":
			h.s.path = path + "/ledger.json" // below a file, so no write succeeds
		case "verify":
			h.s.path = path
		}
	}
	// The listener is now ready, so there is a change to write before it is
	// rechecked.
	r, err := h.s.Tick(context.Background(), h.now)
	if err == nil || r.Reason != "ledger" || r.Started != "" || len(h.host.started) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	h.host.entering = nil
	if r := h.tick(); r.Started != "zb-2" {
		t.Fatalf("admission stayed closed: %+v", r)
	}
}

func TestAHeartbeatThatAgesOutDuringTheReadClosesTheHost(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	h.want("zb-1")
	pass := h.slowness()
	h.noBeat = true
	h.advance() // the beat is 5 s old and the sample new
	h.host.entering = func(call string) {
		if call == "observe" {
			pass(11 * time.Second)
		}
	}
	r, err := h.s.Tick(context.Background(), h.now)
	if st, _ := h.s.Status(); err != nil || r.Reason != "watchdog" || st.Closed != "watchdog" {
		t.Fatalf("%+v %+v %v", r, st, err)
	}
	h.want()
}

// A driver may stamp its sample while Observe runs, after the time Tick was
// given. A sample dated after Observe returned is not evidence.
func TestASampleTakenDuringObserveIsUsable(t *testing.T) {
	for _, c := range []struct {
		ahead  time.Duration
		reason string
	}{{time.Millisecond, ""}, {time.Minute, "stale"}} {
		h := newHarness(t)
		h.demand[1] = []Job{linux(10, 1)}
		h.host.entering = func(call string) {
			if call == "observe" {
				h.host.set(func(f *fakeHost) { f.obs.At = h.now.Add(c.ahead) })
				time.Sleep(5 * time.Millisecond)
			}
		}
		if r := h.tick(); r.Reason != c.reason {
			t.Errorf("stamped %v after the Tick's time: %+v", c.ahead, r)
		}
	}
}

// Both ways a host may stamp a sample, on the real clock: before Tick, as a
// periodic meter does, and inside Observe. Each start and release must follow
// from the next sample, and a receipt from the third, with no wait.
func TestTheRealClockProvesStartsReleasesAndReceipts(t *testing.T) {
	for name, inside := range map[string]bool{"before Tick": false, "inside Observe": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			stamp := func() {
				h.host.set(func(f *fakeHost) {
					f.obs.At = time.Now()
					f.obs.Watchdog = f.obs.At
				})
			}
			if inside {
				h.host.entering = func(call string) {
					if call == "observe" {
						stamp()
						time.Sleep(5 * time.Millisecond) // the rest of the measurement
					}
				}
			}
			tick := func() Report {
				t.Helper()
				if !inside {
					stamp()
				}
				h.now = time.Now()
				for owner := range h.demand {
					if err := h.accept(h.lease(owner)); err != nil {
						t.Fatal(err)
					}
				}
				r, err := h.s.Tick(context.Background(), time.Now())
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			h.demand[1] = []Job{linux(10, 1)}
			if r := tick(); r.Reason != "baseline" { // the clock jumped
				t.Fatalf("%+v", r)
			}
			if r := tick(); r.Started != "zb-1" {
				t.Fatalf("%+v", r)
			}
			h.assign("zb-1", h.demand[1][0])
			tick()
			h.finish("zb-1")
			tick() // shut down
			h.demand[1] = nil
			tick()
			if len(h.s.state.Guests) != 0 {
				t.Fatalf("still charged: %+v", h.s.state.Guests)
			}
			h.now = time.Now()
			if err := h.drain("ai", false); err != nil {
				t.Fatal(err)
			}
			for _, receipt := range []bool{false, false, true} {
				tick()
				if got := h.s.Released(time.Now(), "ai"); got != receipt {
					t.Fatalf("receipt %v", got)
				}
			}
		})
	}
}
