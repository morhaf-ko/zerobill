package supervisor

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
)

// startsFor counts the guests ever started for a job.
func (h *harness) startsFor(job Job) (n int) {
	h.host.mu.Lock()
	defer h.host.mu.Unlock()
	for _, g := range h.host.started {
		if g.Want.Repo == job.Repo && g.Want.ID == job.ID && g.Want.Attempt == job.Attempt {
			n++
		}
	}
	return n
}

// elapse passes the boot timeout and lets cleanup and admission follow.
func (h *harness) elapse() {
	h.t.Helper()
	h.now = h.now.Add(bootLimit)
	h.ticks(4)
}

func TestFailedStartsAreBoundedAndOtherJobsProgress(t *testing.T) {
	for name, broken := range map[string]func(*fakeHost){
		"start error":  func(f *fakeHost) { f.failing = map[int64]bool{1: true} },
		"boot timeout": func(f *fakeHost) { f.hanging = map[int64]bool{1: true} },
	} {
		h := newHarness(t, func(c *Config) { c.Linux = 1 })
		bad, good := linux(10, 1), linux(10, 2)
		broken(h.host)
		h.demand[1] = []Job{bad, good}
		for range 8 {
			h.ticks(6) // several fresh leases in every window
			if h.startsFor(good) == 0 {
				h.elapse()
			}
		}
		if h.startsFor(bad) != maxTries || h.startsFor(good) == 0 {
			t.Fatalf("%s: %d starts for the broken job, %d for the other", name, h.startsFor(bad), h.startsFor(good))
		}
	}
}

func TestBlockedAttemptStaysBlockedUntilRecovery(t *testing.T) {
	h := newHarness(t)
	h.host.failing = map[int64]bool{1: true}
	bad := linux(10, 1)
	h.demand[1] = []Job{bad}
	h.ticks(40)
	r := h.tick()
	if h.startsFor(bad) != maxTries || r.Reason != "failed" || len(r.Alerts) != 1 || !strings.Contains(r.Alerts[0], "Retry") {
		t.Fatalf("%d starts, %+v", h.startsFor(bad), r)
	}
	h.want() // cleanup was confirmed, so no charge is left
	h.restart()
	h.ticks(10)
	if h.startsFor(bad) != maxTries {
		t.Fatal("a restart reset the count")
	}

	// The same run and job IDs in another repository are a different job.
	other := linux(11, 1)
	// Each new guest is taken at once, so none idles for the next job.
	h.host.failing, h.host.assignAtStart = nil, true
	h.demand[1] = []Job{bad, other}
	h.ticks(3)
	if h.startsFor(other) != 1 || h.startsFor(bad) != maxTries {
		t.Fatal(h.host.started)
	}

	// A rerun is a new attempt.
	rerun := bad
	rerun.Attempt = 2
	h.demand[1] = []Job{rerun}
	h.ticks(3)
	if h.startsFor(rerun) != 1 {
		t.Fatal(h.host.started)
	}

	// The operator can reopen the original attempt. An unsaved reset cannot.
	h.demand[1] = []Job{bad}
	path := h.s.path
	h.s.path = path + "/ledger.json"
	if err := h.s.Retry(1); err == nil {
		t.Fatal("reported an unsaved reset")
	}
	h.s.path = path
	h.ticks(3)
	if h.startsFor(bad) != maxTries {
		t.Fatal("an unsaved reset reopened the job")
	}
	if err := h.s.Retry(1); err != nil {
		t.Fatal(err)
	}
	h.ticks(3)
	if h.startsFor(bad) != maxTries+1 {
		t.Fatal("recovery did not reopen the job")
	}
}

func TestRestartsCannotRepeatUnfinishedStarts(t *testing.T) {
	h := newHarness(t)
	h.host.neverReady = true
	job := linux(10, 1)
	h.demand[1] = []Job{job}
	for range 12 {
		h.restart()
		h.ticks(4) // the booting guest is withdrawn, cleaned up and replaced
	}
	if h.startsFor(job) != maxTries {
		t.Fatal(h.startsFor(job))
	}
}

func TestEveryFailureToBecomeUsefulCounts(t *testing.T) {
	for name, fail := range map[string]func(*harness, string){
		"runner exits while booting": func(h *harness, guest string) { h.finish(guest) },
		"guest vanishes":             func(h *harness, guest string) { h.host.set(func(f *fakeHost) { delete(f.guests, guest) }) },
		"listens then exits": func(h *harness, guest string) {
			h.host.set(func(f *fakeHost) { f.guests[guest].Ready = true })
			h.tick()
			h.finish(guest)
		},
		"never assigned": func(h *harness, guest string) {
			h.host.set(func(f *fakeHost) { f.guests[guest].Ready = true })
			h.ticks(int(idleGrace/sampleStep) + 1)
		},
	} {
		h := newHarness(t)
		h.host.neverReady = true
		job := linux(10, 1)
		h.demand[1] = []Job{job}
		for range 6 {
			h.ticks(3)
			if names := h.names(); len(names) > 0 {
				fail(h, names[0])
			}
		}
		h.ticks(5)
		if h.startsFor(job) != maxTries {
			t.Errorf("%s: %d starts", name, h.startsFor(job))
		}
	}
}

func TestWithdrawnOrUnneededListenersDoNotCount(t *testing.T) {
	h := newHarness(t)
	job := linux(10, 1)
	h.demand[1] = []Job{job}
	for range maxTries + 2 {
		h.ticks(2)
		if err := h.drain("ai", false); err != nil {
			t.Fatal(err)
		}
		h.ticks(2)
		if err := h.drain("ai", true); err != nil {
			t.Fatal(err)
		}
	}
	h.ticks(2)
	if h.startsFor(job) != maxTries+3 || len(h.s.state.Tries) != 1 {
		t.Fatal(h.startsFor(job), h.s.state.Tries)
	}

	// Cancelled jobs leave no record behind.
	for i := range maxTracked + 4 {
		h.demand[1] = []Job{linux(10, int64(100+i))}
		h.ticks(2)
		h.demand[1] = []Job{}
		h.ticks(int(idleGrace/sampleStep) + 2)
		h.want()
	}
	if len(h.s.state.Tries) > 1 {
		t.Fatal(h.s.state.Tries)
	}
}

func TestBrokenHostHaltsOneOwnerWithBoundedHistory(t *testing.T) {
	h := newHarness(t)
	h.host.failing = map[int64]bool{}
	for i := range maxJobs {
		h.host.failing[int64(i+1)] = true
		h.demand[1] = append(h.demand[1], linux(10, int64(i+1)))
	}
	h.ticks(3 * maxTries * maxTracked)
	starts := len(h.host.started)
	if starts > maxTries*maxTracked || len(h.s.state.Tries) != maxTracked {
		t.Fatalf("%d starts, %d records", starts, len(h.s.state.Tries))
	}
	h.restart()
	r := h.ticks(10)
	if len(h.host.started) != starts || r.Reason != "failed" || !slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.HasPrefix(a, "owner 1 ") }) {
		t.Fatalf("%d starts, %+v", len(h.host.started), r)
	}

	healthy := linux(20, 500)
	h.demand[2] = []Job{healthy}
	h.ticks(3)
	if h.startsFor(healthy) != 1 {
		t.Fatal("one owner's failures stopped the other")
	}

	h.host.failing = nil
	if err := h.s.Retry(1); err != nil {
		t.Fatal(err)
	}
	h.ticks(3)
	if len(h.host.started) <= starts+1 {
		t.Fatal("recovery did not reopen the owner")
	}
}

func TestRebootNeedsFreshEvidenceAndLeases(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	old := h.lease(1)
	h.host.obs.Boot = "boot-2"
	h.restart()
	starts := func(want int, when string) {
		t.Helper()
		if got := len(h.host.started); got != want {
			t.Fatalf("%s: %d starts", when, got)
		}
	}
	fresh := func() Lease {
		l := h.lease(1)
		l.Jobs = []Job{linux(10, 1)}
		return l
	}
	if err := h.accept(fresh()); err == nil {
		t.Fatal("accepted a lease before any evidence")
	}
	// Failed and stale samples establish no boot session.
	h.demand = map[int64][]Job{}
	h.host.observeErr = os.ErrDeadlineExceeded
	h.tick()
	h.host.observeErr = nil
	if _, err := h.s.Tick(context.Background(), h.now.Add(sampleFresh)); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(sampleFresh)
	if err := h.accept(fresh()); err == nil {
		t.Fatal("accepted a lease on stale evidence")
	}
	h.tick() // first fresh sample of this boot
	starts(0, "first sample")
	if err := h.accept(old); err == nil {
		t.Fatal("accepted a lease from the earlier boot")
	}
	h.ticks(3)
	starts(0, "no fresh lease")
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	starts(1, "fresh evidence and lease")
}
