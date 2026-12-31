package dispatch

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

func alerted(r Report, text string) bool {
	return slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, text) })
}

// An offer to a host that accepts no lease could never be released, so such a
// host gets none, from the first batch on and again after a restart.
func TestAHostThatAcceptsNoLeaseGetsNoOffer(t *testing.T) {
	for name, c := range map[string]struct {
		breakCasa func(*world)
		refused   string // prefix of the attempts Casa cannot take
	}{
		"clock 6 s behind":          {func(w *world) { w.skew[Casa] = -6 * time.Second }, ""},
		"every lease lost":          {func(w *world) { w.dropped[Casa] = true }, ""},
		"owner 2 not on its config": {func(w *world) { w.reconfigure(Casa, func(c *supervisor.Config) { delete(c.Owners, 2) }) }, "2/"},
	} {
		for _, restarted := range []bool{false, true} {
			w := newWorld(t)
			if restarted {
				w.steps(2) // Casa accepted leases before
			}
			c.breakCasa(w)
			w.hostTick()
			if restarted {
				w.restart()
			}
			keys := append(w.add(1, 3), w.add(2, 3)...)
			for range 30 {
				for key, host := range w.step().Offers {
					if host == Casa && strings.HasPrefix(key, c.refused) {
						t.Fatalf("%s, restarted %t: offered %s to casa", name, restarted, key)
					}
				}
				// GitHub gives each listener its job, which then finishes.
				for _, f := range w.fakes {
					for guest, g := range f.guests {
						for owner, jobs := range w.queue {
							i := slices.IndexFunc(jobs, func(j supervisor.Job) bool { return j.Key(owner) == f.wants[guest] })
							if i >= 0 && g.Job == nil {
								j := jobs[i]
								g.Job, g.Done, w.queue[owner] = &j, true, slices.Delete(jobs, i, i+1)
							}
						}
					}
				}
			}
			for _, key := range keys {
				if n := w.starts(key); n != 1 {
					t.Errorf("%s, restarted %t: %s started %d times", name, restarted, key, n)
				}
			}
		}
	}
}

func TestAHostThatStopsAcceptingGetsNothingNewUntilItRecovers(t *testing.T) {
	w := newWorld(t)
	w.handshake()
	w.hostTick()
	w.dropped[Casa] = true
	w.step() // the lost lease shows at the next read
	w.add(1, 5)
	r := w.steps(4)
	w.guests(3, 0)
	if len(r.Offers) != 3 || !alerted(r, "casa did not accept owner 1's last lease") {
		t.Fatalf("%+v", r)
	}
	w.dropped[Casa] = false
	w.steps(3)
	w.guests(3, 2)
}

func TestARepositoryAHostDoesNotListBlocksOnlyItsOwnJobs(t *testing.T) {
	w := newWorld(t)
	o := w.cfg.Owners[1]
	o.Repos = []int64{10, 11} // the hosts were not told about 11
	w.cfg.Owners[1] = o
	w.restart()
	w.queue[1] = []supervisor.Job{
		{Repo: 11, Run: 1, ID: 1, Attempt: 1, Profile: "linux"},
		{Repo: 10, Run: 1, ID: 2, Attempt: 1, Profile: "linux"},
	}
	good := w.queue[1][1].Key(1)
	r := w.steps(4)
	w.guests(1, 0)
	if len(r.Offers) != 1 || r.Offers[good] != Studio || !alerted(r, "studio does not list repository 11") || !alerted(r, "casa does not list repository 11") {
		t.Fatalf("%+v", r)
	}
}

func TestAnOfferAHostNoLongerListsMovesOnceItConfirms(t *testing.T) {
	w := newWorld(t)
	key := w.add(1, 1)[0]
	w.handshake()
	w.controllerTick() // Studio holds the lease but has not started anything
	w.reconfigure(Studio, func(c *supervisor.Config) {
		c.Owners[1] = supervisor.Owner{Key: public(testKey(1)), Repos: []int64{11}}
	})
	w.steps(5) // well inside patience
	w.guests(0, 1)
	if n := w.starts(key); n != 1 {
		t.Fatal(n)
	}
}

// A host whose clock differs may accept leases that lapse between renewals.
func TestAHostWhoseClockDiffersGetsNothingNew(t *testing.T) {
	for name, c := range map[string]struct {
		host  time.Duration // Studio's clock minus the controller's
		taken bool
	}{
		"controller 25 s behind": {25 * time.Second, false},
		"controller 6 s behind":  {6 * time.Second, false},
		"controller 4 s behind":  {4 * time.Second, true},
		"controller 4 s ahead":   {-4 * time.Second, true},
		"controller 6 s ahead":   {-6 * time.Second, false},
	} {
		t.Log(name)
		w := newWorld(t)
		w.skew[Studio] = c.host
		w.hostTick()
		w.add(1, 1)
		r := w.steps(4)
		if c.taken {
			w.guests(1, 0)
			continue
		}
		w.guests(0, 1)
		if !alerted(r, "studio's clock") {
			t.Fatalf("%s: %+v", name, r)
		}

		// With the clocks synchronized again, Studio takes work once it has
		// accepted a lease.
		w.skew[Studio] = 0
		w.step()
		w.add(1, 1)
		w.steps(4)
		w.guests(1, 1)
	}
}
