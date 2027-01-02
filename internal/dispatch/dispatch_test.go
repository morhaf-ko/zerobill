package dispatch

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/policy"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

func TestOpenRejectsUnsafeSharing(t *testing.T) {
	w := newWorld(t)
	if _, err := Open(w.cfg, w.path, w); err == nil {
		t.Fatal("second writer opened the same state")
	}
	if err := Init(w.path); err == nil {
		t.Fatal("overwrote state")
	}
	if err := w.d.Close(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"a 4 GiB job on the shared label": func(c *Config) { c.Needs["linux"] = 4096 },
		"just over half of Casa":          func(c *Config) { c.Needs["linux"] = casaMiB/casaSlots + 1 },
		"no enrolled profile":             func(c *Config) { c.Needs = nil },
		"one repository, two owners":      func(c *Config) { c.Owners[2] = Owner{Key: testKey(2), Repos: []int64{10}} },
		"one key, two owners":             func(c *Config) { c.Owners[2] = Owner{Key: testKey(1), Repos: []int64{20}} },
		"no writer":                       func(c *Config) { c.Writer = "" },
		"nobody counting infrastructure": func(c *Config) {
			c.Owners[1] = Owner{Key: testKey(1), Repos: []int64{10}}
		},
	} {
		cfg := w.cfg
		cfg.Needs, cfg.Owners = maps.Clone(cfg.Needs), maps.Clone(cfg.Owners)
		change(&cfg)
		if _, err := Open(cfg, w.path, w); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if _, err := Open(w.cfg, w.path+".missing", w); err == nil {
		t.Fatal("missing state looked like a new controller")
	}
	if err := os.WriteFile(w.path, []byte(`{"Version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(w.cfg, w.path, w); err == nil {
		t.Fatal("opened an unknown version")
	}
	for name, value := range map[string]string{
		"a null offer":              "null",
		"an offer on no known host": `{"Owner":1,"Host":"laptop"}`,
	} {
		if err := os.WriteFile(w.path, []byte(`{"Version":1,"Offers":{"1/10/1/1/101":`+value+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(w.cfg, w.path, w); err == nil || !strings.Contains(err.Error(), "1/10/1/1/101") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestAHostThatCannotGuaranteeTheProfileBlocksTheSharedLabel(t *testing.T) {
	for name, weaken := range map[string]func(*supervisor.Config){
		"Casa guest too small": func(c *supervisor.Config) {
			if c.Host == Casa {
				c.Profiles["linux"] = supervisor.Profile{RAMMiB: 1024, CPUs: 1, OverheadMiB: 256}
			}
		},
		"Casa without a shared ceiling": func(c *supervisor.Config) {
			if c.Host == Casa {
				c.SharedMiB = 0
			}
		},
		"Casa ceiling above 5 GiB": func(c *supervisor.Config) {
			if c.Host == Casa {
				c.SharedMiB = 8192
			}
		},
		"Casa uncalibrated": func(c *supervisor.Config) {
			if c.Host == Casa {
				c.Profiles["linux"] = supervisor.Profile{RAMMiB: 2304, CPUs: 1}
			}
		},
	} {
		w := newWorld(t, weaken)
		w.add(1, 3)
		r := w.steps(4)
		if len(r.Offers) != 0 || !slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, "cannot guarantee") }) {
			t.Errorf("%s: %+v", name, r)
		}
		w.guests(0, 0)
	}
}

func TestFiveJobsRunAcrossBothHostsAndASixthWaits(t *testing.T) {
	w := newWorld(t)
	w.add(1, 3)
	w.add(2, 3)
	r := w.steps(4)
	w.guests(3, 2)
	if len(r.Offers) != 5 {
		t.Fatal(r.Offers)
	}
	w.pickup()
	w.steps(30)
	w.guests(3, 2)
	if len(w.queue[1])+len(w.queue[2]) != 1 {
		t.Fatal("sixth job did not wait", w.queue)
	}

	// Both owners got work, and the freed slot goes to the one that waited.
	finished := w.fakes[Casa].guests
	for _, g := range finished {
		g.Done = true
		break
	}
	w.steps(4)
	w.guests(3, 2)
	w.pickup()
	if len(w.queue[1])+len(w.queue[2]) != 0 {
		t.Fatal(w.queue)
	}
}

func TestInfrastructureDemandReservesCasaSlots(t *testing.T) {
	w := newWorld(t)
	w.infra = 1
	w.add(2, 6)
	w.steps(5)
	w.guests(3, 1)

	// A second infrastructure job withdraws the unused general listener.
	w.infra = 2
	w.steps(4)
	w.guests(3, 0)
	w.infra = 0
	w.steps(4)
	w.guests(3, 2)

	// A running job is never stopped for the reservation.
	w.take(Casa)
	w.infra = 2
	w.steps(4)
	if st, _ := w.supervisors[Casa].Status(); len(st.Guests) != 1 || st.Guests[0].Running == "" {
		t.Fatalf("%+v", st)
	}
}

func TestUnknownInfrastructureDemandHoldsCasaOnly(t *testing.T) {
	w := newWorld(t)
	w.failed[1] = true
	w.add(2, 5)
	w.steps(5)
	w.guests(3, 0)
	w.failed[1] = false
	w.steps(3)
	w.guests(3, 2)
}

// oneCasaSlot is Casa managing a single guest beside the infrastructure runner.
func oneCasaSlot(c *supervisor.Config) {
	if c.Host == Casa {
		c.Linux, c.SharedMiB = 1, 2560
	}
}

func TestTheFirstInfrastructureJobLeavesTheOnlyManagedCasaSlot(t *testing.T) {
	w := newWorld(t, oneCasaSlot)
	w.drain(Studio, "ai", false)
	w.infra = 1
	w.add(1, 3)
	w.steps(4)
	w.guests(0, 1)

	// A second one still takes priority over the unused listener.
	w.infra = 2
	w.steps(4)
	w.guests(0, 0)
	w.infra = 1
	w.steps(4)
	w.guests(0, 1)

	// The running job stays, whatever is waiting or unknown.
	w.take(Casa)
	w.infra = 3
	w.steps(4)
	w.failed[1] = true
	w.steps(4)
	if st, _ := w.supervisors[Casa].Status(); len(st.Guests) != 1 || st.Guests[0].Running == "" {
		t.Fatalf("%+v", st)
	}
}

func TestAPartlyUnknownCountIsNotGivenToTheOutsideRunner(t *testing.T) {
	w := newWorld(t, oneCasaSlot)
	o := w.cfg.Owners[2]
	o.Infrastructure = true
	w.cfg.Owners[2] = o
	w.restart()
	w.drain(Studio, "ai", false)
	w.add(1, 1)
	w.steps(3)
	w.guests(0, 1)

	// Owner 1 counts one job and owner 2 cannot be read, so there may be more.
	w.infra, w.failed[2] = 1, true
	w.steps(3)
	w.guests(0, 0)
}

// smallCasaGuest puts a guest well under half the ceiling in Casa's slots.
func smallCasaGuest(slots, shared int) func(*supervisor.Config) {
	return func(c *supervisor.Config) {
		if c.Host == Casa {
			c.Linux, c.SharedMiB = slots, shared
			c.Profiles["linux"] = supervisor.Profile{RAMMiB: 1024, CPUs: 1, OverheadMiB: 256}
		}
	}
}

// unreported is a Casa whose status does not say how many slots it is configured
// with, as from an agent older than that field.
type unreported struct{ *world }

func (u unreported) Status(ctx context.Context, host string) (supervisor.Status, error) {
	st, err := u.world.Status(ctx, host)
	if host == Casa {
		st.ConfiguredSlots = 0
	}
	return st, err
}

func TestOnlyAConfiguredSingleSlotIsSharedWithTheOutsideRunner(t *testing.T) {
	for name, c := range map[string]struct {
		slots, shared          int
		recovering, unreported bool
		// Casa guests for two queued jobs beside one and no infrastructure job.
		beside, alone int
	}{
		"a small guest":       {slots: 1, shared: 2560, beside: 1, alone: 1},
		"ceiling above half":  {slots: 1, shared: 2561, alone: 1},
		"the whole ceiling":   {slots: 1, shared: 5120, alone: 1},
		"slot count unknown":  {slots: 1, shared: 2560, unreported: true, alone: 1},
		"two slots":           {slots: 2, shared: 2560, beside: 1, alone: 2},
		"two, one of them up": {slots: 2, shared: 2560, recovering: true, alone: 1},
	} {
		w := newWorld(t, smallCasaGuest(c.slots, c.shared))
		w.cfg.Needs["linux"] = 1024
		w.restart()
		if c.unreported {
			w.d.link = unreported{w}
		}
		w.drain(Studio, "ai", false)
		if c.recovering {
			w.fakes[Casa].obs.Pressure = 2
			w.hostTick()
			w.fakes[Casa].obs.Pressure = 0
			for range 38 { // past one recovery window, short of two
				w.hostTick()
			}
			if st, _ := w.supervisors[Casa].Status(); st.Slots != 1 || st.ConfiguredSlots != 2 || st.Closed != "" {
				t.Fatalf("%s: %+v", name, st)
			}
		}
		check := func(infra, want int) {
			t.Helper()
			w.infra = infra
			w.steps(4)
			if n := len(w.fakes[Casa].guests); n != want {
				t.Fatalf("%s: %d casa guests beside %d infrastructure jobs, want %d", name, n, infra, want)
			}
		}
		w.add(1, 2)
		check(1, c.beside)
		check(0, c.alone)
		check(2, 0)
	}
}

func TestAnUnconfirmedLeaseStaysWithItsHost(t *testing.T) {
	for name, broken := range map[string]func(*world){
		"lease lost": func(w *world) { w.dropped[Studio] = true },
		"reply lost": func(w *world) { w.unacked[Studio] = true },
	} {
		w := newWorld(t)
		key := w.add(1, 1)[0]
		w.handshake()
		broken(w)
		w.controllerTick()
		if got := w.d.state.Offers[key].Host; got != Studio {
			t.Fatal(name, got)
		}
		// Casa has room throughout and is never offered the attempt while the
		// outcome is unknown.
		w.down[Studio] = true
		w.steps(20)
		if r := w.step(); r.Offers[key] != Studio {
			t.Fatalf("%s: %+v", name, r)
		}
		if len(w.fakes[Casa].guests) != 0 {
			t.Fatalf("%s: started twice", name)
		}
		held, uncertain := w.d.Outstanding()
		if held == 0 || uncertain != 1 {
			t.Fatal(name, held, uncertain)
		}
	}
}

func TestAnUnreachableHostKeepsItsAttemptUntilItProvesOtherwise(t *testing.T) {
	w := newWorld(t)
	key := w.add(1, 1)[0]
	w.handshake()
	w.step()
	w.guests(1, 0)
	w.down[Studio] = true
	w.steps(30) // past every lease; Studio withdraws its listener on its own
	w.guests(0, 0)
	if r := w.step(); r.Offers[key] != Studio {
		t.Fatalf("moved without proof: %+v", r)
	}

	// Once readable and empty, Studio is proven free and Casa gets its turn.
	w.down[Studio] = false
	w.steps(2)
	w.guests(0, 1)
}

func TestRestartAndFailedWritesNeverDuplicateAnOffer(t *testing.T) {
	w := newWorld(t)
	w.add(1, 2)
	w.controllerTick() // saved and delivered, no guest yet
	before := maps.Clone(w.controllerTick().Offers)
	w.restart()
	if r := w.controllerTick(); !maps.Equal(r.Offers, before) || len(before) != 2 {
		t.Fatal(before, r.Offers)
	}
	w.steps(3)
	w.guests(2, 0)

	// Nothing leaves the controller unless it is on disk first.
	w.add(1, 1)
	w.d.path = w.path + "/state.json"
	seq, _ := w.supervisors[Studio].Status()
	if _, err := w.d.Tick(context.Background(), w.now, w.demand()); err == nil {
		t.Fatal("sent an unsaved offer")
	}
	if after, _ := w.supervisors[Studio].Status(); after.Seq[1] != seq.Seq[1] {
		t.Fatal("lease delivered without a saved offer")
	}
	w.d.path = w.path
	w.steps(3)
	w.guests(3, 0)
}

func TestARestoredOldStateSendsNothing(t *testing.T) {
	w := newWorld(t)
	old, err := os.ReadFile(w.path)
	if err != nil {
		t.Fatal(err)
	}
	w.add(1, 1)
	w.steps(2)
	if err := w.d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	w.open()
	if _, err := w.d.Tick(context.Background(), w.now, w.demand()); err == nil || !strings.Contains(err.Error(), "older") {
		t.Fatal(err)
	}
	if _, uncertain := w.d.Outstanding(); uncertain == 0 {
		t.Fatal("untrusted state reported as certain")
	}
}

func TestExpiredLeasesWithdrawListenersAndRestartOffersOnce(t *testing.T) {
	w := newWorld(t)
	w.add(1, 2)
	w.add(2, 2)
	w.steps(4)
	w.guests(3, 1)
	w.take(Studio)
	if err := w.d.Close(); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		w.hostTick()
	}
	w.guests(1, 0) // only the running job remains

	w.open()
	w.steps(6)
	// One guest per attempt again, on whichever host.
	if n := len(w.fakes[Studio].guests) + len(w.fakes[Casa].guests); n != 4 {
		t.Fatalf("%d guests for one running and three queued jobs", n)
	}
}

func TestAIDrainMovesUnstartedWork(t *testing.T) {
	w := newWorld(t)
	w.add(1, 3)
	w.steps(4)
	w.guests(3, 0)
	w.take(Studio)
	w.drain(Studio, "ai", false)
	w.steps(5)
	w.guests(1, 2) // the accepted job finishes on Studio
	if w.supervisors[Studio].Released(w.now, "ai") {
		t.Fatal("released with a job running")
	}
	for _, g := range w.fakes[Studio].guests {
		g.Done = true
	}
	w.steps(3)
	w.guests(0, 2)
	if !w.supervisors[Studio].Released(w.now, "ai") {
		t.Fatal("not released")
	}

	w.drain(Studio, "ai", true)
	w.add(1, 1)
	w.steps(3)
	w.guests(1, 2)
}

func TestAHostWithoutRoomPassesTheAttemptOn(t *testing.T) {
	w := newWorld(t)
	// Studio reports itself open but local work leaves no memory.
	w.fakes[Studio].obs.GrowthMiB = 1 << 16
	keys := w.add(1, 3)
	w.steps(3)
	w.guests(0, 0)
	w.steps(int(patience/(5*time.Second)) + 4)
	w.guests(0, 2)
	r := w.step()
	for _, key := range keys[:2] {
		if r.Offers[key] == "" {
			t.Fatal("oldest work lost its turn", r.Offers)
		}
	}
}

func TestDemandOutsideScopeIsNeverOffered(t *testing.T) {
	w := newWorld(t)
	w.queue[1] = []supervisor.Job{
		{Repo: 20, Run: 1, ID: 1, Attempt: 1, Profile: "linux"}, // the other owner's
		{Repo: 10, Run: 1, ID: 2, Attempt: 1, Profile: "apple"},
		{Repo: 10, Run: 1, ID: 3, Profile: "linux"},
	}
	if r := w.steps(2); len(r.Offers) != 0 || len(r.Alerts) != 3 {
		t.Fatalf("%+v", r)
	}
	w.guests(0, 0)
}

func TestCancelledAttemptsAreReleased(t *testing.T) {
	w := newWorld(t)
	w.add(1, 5)
	w.steps(4)
	w.queue[1] = nil
	r := w.steps(int(patience/(5*time.Second)) + 6)
	w.guests(0, 0)
	if held, uncertain := w.d.Outstanding(); len(r.Offers) != 0 || held != 0 || uncertain != 0 {
		t.Fatal(r.Offers, held, uncertain)
	}
}

func TestWithholdingWithdrawsListenersAndResumes(t *testing.T) {
	w := newWorld(t)
	keys := w.add(1, 2)
	w.add(2, 1)
	w.steps(4)
	w.guests(3, 0)
	w.take(Studio)

	// The queue still lists the job, and only the withheld owner's unused
	// listener goes, in one step.
	w.withheld[1] = []int64{10}
	w.step()
	w.guests(2, 0)
	if r := w.steps(5); r.Offers[keys[1]] != "" {
		t.Fatal(r.Offers)
	}
	w.guests(2, 0)

	w.withheld[1] = nil
	w.steps(4)
	w.guests(3, 0)
}

func TestRollbackFreezesDrainsAndReportsClear(t *testing.T) {
	w := newWorld(t)
	w.add(1, 3)
	w.add(2, 3)
	w.steps(4)
	w.take(Studio)
	w.take(Casa)
	if err := w.d.Freeze(true); err != nil {
		t.Fatal(err)
	}
	clear := func() bool {
		held, uncertain := w.d.Outstanding()
		return policy.CanSwitchPool(true, true, true, true, held, uncertain)
	}
	w.restart() // the freeze survives
	w.steps(5)
	w.guests(1, 1)
	if clear() {
		t.Fatal("clear with jobs running")
	}
	for _, f := range w.fakes {
		for _, g := range f.guests {
			g.Done = true
		}
	}
	w.steps(4)
	w.guests(0, 0)
	if !clear() {
		t.Fatal(w.d.Outstanding())
	}

	// An unreadable host is never clear.
	w.down[Casa] = true
	w.step()
	if clear() {
		t.Fatal("clear without reading casa")
	}
	w.down[Casa] = false

	w.d.path = w.path + "/state.json"
	if err := w.d.Freeze(false); err == nil || !w.d.state.Frozen {
		t.Fatal("an unsaved thaw applied", err)
	}
	w.d.path = w.path
	if err := w.d.Freeze(false); err != nil {
		t.Fatal(err)
	}
	w.steps(5)
	if len(w.fakes[Studio].guests) == 0 {
		t.Fatal("did not resume")
	}
}

func TestAnOfferThatMayStillStartKeepsItsSlotReserved(t *testing.T) {
	w := newWorld(t)
	w.infra = 1
	w.fakes[Studio].obs.Pressure = 2
	w.hostTick()
	stuck := w.add(2, 1)[0]
	w.handshake()
	w.controllerTick() // Casa holds the lease but has not started anything
	if got := w.d.state.Offers[stuck].Host; got != Casa {
		t.Fatal(got)
	}
	// Owner 2 cannot be read, so its lease stays in force on Casa.
	w.failed[2] = true
	w.add(1, 1)
	if r := w.controllerTick(); len(r.Offers) != 1 {
		t.Fatalf("offered the reserved slot: %+v", r)
	}
}

func TestAnAttemptGivenToOneHostIsNotNamedOnTheOther(t *testing.T) {
	w := newWorld(t)
	keys := w.add(1, 4) // three for Studio, the fourth for Casa
	w.handshake()
	w.steps(3)
	w.guests(3, 1)
	// GitHub gives a Studio listener the job Casa was started for.
	given := w.queue[1][3]
	for _, g := range w.fakes[Studio].guests {
		g.Job = &given
		break
	}
	stale := slices.Clone(w.queue[1])
	w.steps(2)
	w.queue[1] = stale // the queue read still lists it
	w.steps(14)
	if n := w.starts(keys[3]); n != 1 {
		t.Fatalf("%d guests started for a job already given out", n)
	}
}

func TestAQuarantinedGuestCostsOnlyItsOwnSlot(t *testing.T) {
	w := newWorld(t)
	w.add(1, 1)
	w.steps(2)
	w.fakes[Studio].stuck = "zb-1"
	for _, g := range w.fakes[Studio].guests {
		g.Done = true
	}
	w.queue[1] = nil
	w.steps(2)
	w.add(1, 2)
	w.steps(3)
	w.guests(3, 0)
}

func TestALeaseThatCanStillBeUsedKeepsTheAttempt(t *testing.T) {
	w := newWorld(t)
	key := w.add(1, 1)[0]
	w.handshake()
	w.controllerTick() // Studio holds the lease but has not acted on it

	// Studio closes, and the lease that would replace the first one is lost.
	w.dropped[Studio] = true
	w.drain(Studio, "ai", false)
	if r := w.controllerTick(); r.Offers[key] != Studio {
		t.Fatalf("moved while Studio can still use the first lease: %+v", r)
	}
	w.drain(Studio, "ai", true)
	w.hostTick()
	w.guests(1, 0)
}

func TestAJobNoRunnerTakesStaysBoundedAcrossHosts(t *testing.T) {
	w := newWorld(t)
	key := w.add(1, 1)[0]
	w.steps(150) // GitHub never assigns it
	// Each host gives up after three starts, however often it is offered.
	if n := w.starts(key); n != 6 {
		t.Fatalf("%d starts", n)
	}
}

func TestAFailingJobDoesNotKeepTheOnlySlot(t *testing.T) {
	w := newWorld(t)
	w.infra = 1
	w.drain(Studio, "ai", false)
	keys := w.add(1, 2)
	w.fakes[Casa].broken = map[string]bool{keys[0]: true}
	w.steps(30)
	if w.starts(keys[1]) == 0 {
		t.Fatal("the younger job never got the slot")
	}
}

func TestAStuckFinishedGuestDoesNotKeepAListenerPastTheReservation(t *testing.T) {
	w := newWorld(t)
	w.add(1, 5)
	w.steps(4)
	w.guests(3, 2)
	// One Casa job finishes, but its guest cannot be destroyed.
	w.take(Casa)
	for name, g := range w.fakes[Casa].guests {
		if g.Job != nil {
			g.Done, w.fakes[Casa].stuck = true, name
		}
	}
	w.infra = 1
	w.steps(3)
	w.guests(3, 1)
	if _, ok := w.fakes[Casa].guests[w.fakes[Casa].stuck]; !ok {
		t.Fatal("kept the listener instead of the stuck guest")
	}
}

func TestAnUnconfirmedWithdrawalDoesNotKeepASecondListenerPastTheReservation(t *testing.T) {
	w := newWorld(t)
	w.add(1, 5)
	w.steps(4)
	w.guests(3, 2)
	// The reservation withdraws the newest Casa listener, which cannot be
	// confirmed, so the other one has to go instead.
	newest := slices.Max(slices.Collect(maps.Keys(w.fakes[Casa].guests)))
	w.fakes[Casa].unsure = newest
	w.infra = 1
	w.steps(3)
	w.guests(3, 1)
	if _, ok := w.fakes[Casa].guests[newest]; !ok {
		t.Fatal("removed a guest whose withdrawal was not confirmed")
	}
}

func TestEveryProfileOnTheLabelMustFitTheLargestJob(t *testing.T) {
	w := newWorld(t, func(c *supervisor.Config) {
		c.Profiles["lint"] = supervisor.Profile{RAMMiB: 1024, CPUs: 1, OverheadMiB: 256}
	})
	w.add(1, 1)
	w.steps(2)
	w.guests(1, 0)
	// A lint listener could be handed the 2 GiB job, so enrolling lint stops
	// new work and takes the unused listener back.
	w.cfg.Needs["lint"] = 512
	w.restart()
	w.add(1, 2)
	r := w.steps(3)
	w.guests(0, 0)
	if !slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, "profile lint") }) {
		t.Fatalf("%+v", r.Alerts)
	}
}

// unprovenAlert reports that the dispatcher holds new offers for that host.
func unprovenAlert(r Report, host string) bool {
	return slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, "no current proof that "+host) })
}

func TestAHostNeverReadHoldsTheFirstOffers(t *testing.T) {
	for _, missing := range hosts {
		w := newWorld(t)
		w.down[missing] = true
		w.add(1, 3)
		if r := w.steps(4); len(r.Offers) != 0 || !unprovenAlert(r, missing) {
			t.Fatalf("%s never read: %+v", missing, r)
		}
		w.guests(0, 0)
		// The returned host must accept a lease first. Until it does, a host
		// that already has takes what it can.
		w.down[missing] = false
		if r := w.controllerTick(); slices.Contains(slices.Collect(maps.Values(r.Offers)), missing) {
			t.Fatalf("offered to %s before it accepted a lease: %+v", missing, r)
		}
		w.hostTick()
		w.steps(3)
		if missing == Studio {
			w.guests(1, 2)
		} else {
			w.guests(3, 0)
		}
	}
}

func TestAProvenHostMayGoOfflineAndTheOtherKeepsTakingWork(t *testing.T) {
	for _, gone := range hosts {
		w := newWorld(t)
		w.step()
		w.down[gone] = true
		w.steps(10) // past every lease
		w.add(1, 2)
		if r := w.steps(4); len(r.Offers) != 2 || unprovenAlert(r, gone) {
			t.Fatalf("%s offline after proof: %+v", gone, r)
		}
		if gone == Casa {
			w.guests(2, 0)
		} else {
			w.guests(0, 2)
		}
	}
}

func TestAHostThatLostItsGuaranteeStaysUnprovenWhileOffline(t *testing.T) {
	for name, change := range map[string]func(*supervisor.Config){
		"smaller profile": func(c *supervisor.Config) {
			c.Profiles["linux"] = supervisor.Profile{RAMMiB: 1024, CPUs: 1, OverheadMiB: 256}
		},
		// Unchanged, but the restarted agent has not sampled yet.
		"no boot session": func(*supervisor.Config) {},
	} {
		w := newWorld(t)
		w.step()
		w.reconfigure(Casa, change)
		w.controllerTick()
		w.down[Casa] = true
		w.add(1, 2)
		if r := w.steps(4); len(r.Offers) != 0 || !unprovenAlert(r, Casa) {
			t.Fatalf("%s: %+v", name, r)
		}
		w.guests(0, 0)

		// Only a fresh read brings the proof back.
		w.reconfigure(Casa, func(*supervisor.Config) {})
		w.hostTick()
		w.steps(2)
		w.guests(0, 0)
		w.down[Casa] = false
		w.steps(4)
		w.guests(2, 0)
	}
}

func TestARestartedControllerNeedsBothHostsAgain(t *testing.T) {
	w := newWorld(t)
	w.add(1, 2)
	w.steps(4)
	w.take(Studio)

	// The config changes while Casa is away, so the earlier proof cannot count.
	w.down[Casa] = true
	w.cfg.Needs = map[string]int{"linux": 2304}
	w.restart()
	late := w.add(1, 1)[0]
	r := w.steps(4)
	if r.Offers[late] != "" || !unprovenAlert(r, Casa) {
		t.Fatalf("offered without proof: %+v", r)
	}
	w.guests(2, 0) // the running job and the earlier listener stay

	w.down[Casa] = false
	w.steps(4)
	w.guests(3, 0)
}

// A Casa-only controller asks Studio nothing, keeps every rule Casa has to meet
// and cannot trade state files with one for both hosts.
func TestCasaOnlyKeepsCasasRulesAndItsOwnState(t *testing.T) {
	w := newWorld(t)
	w.asking = func(host string) {
		if host == Studio {
			t.Error("Studio was asked")
		}
	}
	if err := w.d.Close(); err != nil {
		t.Fatal(err)
	}
	both, shared := w.cfg, w.path
	w.cfg = Config{Writer: "controller", Needs: both.Needs, CasaOnly: true,
		Owners: map[int64]Owner{1: {Key: testKey(1), Repos: []int64{10}}}}
	w.path = filepath.Join(filepath.Dir(shared), "casa-only.json")
	if err := InitCasaOnly(w.path); err != nil {
		t.Fatal(err)
	}
	for path, cfg := range map[string]Config{shared: w.cfg, w.path: both} {
		if _, err := Open(cfg, path, w); err == nil || !strings.Contains(err.Error(), "casa_only") {
			t.Fatalf("casa_only %t took over the other state: %v", cfg.CasaOnly, err)
		}
	}
	w.open()
	w.add(1, 1)
	w.steps(4)
	w.guests(0, 1)
	w.take(Casa)

	// A restart keeps the job and offers nothing until Casa proves itself again.
	w.down[Casa] = true
	w.restart()
	late := w.add(1, 1)[0]
	if r := w.steps(2); r.Offers[late] != "" || !unprovenAlert(r, Casa) {
		t.Fatalf("offered without proof: %+v", r)
	}
	if _, uncertain := w.d.Outstanding(); uncertain != 1 {
		t.Fatalf("%d uncertain hosts while Casa is away", uncertain)
	}
	w.down[Casa] = false
	w.steps(4)
	w.guests(0, 2)

	// Rollback drains Casa and is then clear without Studio.
	if err := w.d.Freeze(true); err != nil {
		t.Fatal(err)
	}
	w.steps(5)
	w.guests(0, 1)
	for _, g := range w.fakes[Casa].guests {
		g.Done = true
	}
	w.steps(4)
	if held, uncertain := w.d.Outstanding(); held != 0 || uncertain != 0 {
		t.Fatalf("held %d, uncertain %d", held, uncertain)
	}
}

func TestAHostShrunkAfterItsReadRefusesTheLease(t *testing.T) {
	for name, c := range map[string]struct {
		needs   map[string]int
		profile string // the queued job's
		shrunk  supervisor.Profile
	}{
		"the job's own profile": {
			needs: map[string]int{"linux": 2048}, profile: "linux",
			shrunk: supervisor.Profile{RAMMiB: 1024, CPUs: 1, OverheadMiB: 256},
		},
		// Enough for a lint job, but any listener on the label can be handed
		// the larger one.
		"a smaller job's profile": {
			needs: map[string]int{"linux": 2304, "lint": 512}, profile: "lint",
			shrunk: supervisor.Profile{RAMMiB: 2048, CPUs: 1, OverheadMiB: 256},
		},
	} {
		lint := func(h *supervisor.Config) {
			if _, ok := c.needs["lint"]; ok {
				h.Profiles["lint"] = h.Profiles["linux"]
			}
		}
		w := newWorld(t, lint)
		w.cfg.Needs = c.needs
		w.restart()
		w.drain(Studio, "ai", false) // the job goes to Casa
		w.hostTick()
		key := w.add(1, 1)[0]
		w.queue[1][0].Profile = c.profile
		w.handshake() // so the next lease to Casa is the one naming the job
		w.sending = func(host string) {
			if host != Casa {
				return
			}
			w.sending = nil
			w.reconfigure(Casa, func(h *supervisor.Config) {
				lint(h)
				h.Profiles[c.profile] = c.shrunk
			})
			// Its first sample opens the same boot session again.
			if _, err := w.supervisors[Casa].Tick(context.Background(), w.now); err != nil {
				t.Fatal(err)
			}
		}
		r := w.step()
		w.guests(0, 0)
		if !slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, "guarantees less than") }) {
			t.Fatalf("%s: %+v", name, r.Alerts)
		}

		// The next read shows the shrink, and the offer is released unstarted.
		r = w.steps(3)
		w.guests(0, 0)
		if r.Offers[key] != "" || w.starts(key) != 0 ||
			!slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, "casa cannot guarantee") }) {
			t.Fatalf("%s: %+v", name, r)
		}

		// With the memory back, the job runs.
		w.reconfigure(Casa, lint)
		w.hostTick()
		w.steps(3)
		w.guests(0, 1)
		if w.starts(key) != 1 {
			t.Fatal(name, w.starts(key))
		}
	}
}

// Previous supervision returns only on zero held and zero unreadable, so a guest
// that no ledger explains has to show in one of them.
func TestRollbackCountsGuestsNoLedgerExplains(t *testing.T) {
	w := newWorld(t)
	if err := w.d.Freeze(true); err != nil {
		t.Fatal(err)
	}
	studio := w.fakes[Studio]
	studio.guests["zb-99"] = &supervisor.GuestState{Name: "zb-99", Ready: true}
	w.steps(2)
	if held, uncertain := w.d.Outstanding(); held != 1 || uncertain != 0 {
		t.Fatalf("held %d, unreadable %d with zb-99 on studio", held, uncertain)
	}
	delete(studio.guests, "zb-99")
	w.steps(2)
	if held, uncertain := w.d.Outstanding(); held != 0 || uncertain != 0 {
		t.Fatalf("held %d, unreadable %d with both hosts empty", held, uncertain)
	}

	// An inventory that may be missing guests proves nothing either.
	studio.obs.Complete = false
	w.steps(2)
	if held, uncertain := w.d.Outstanding(); held != 0 || uncertain != 1 {
		t.Fatalf("held %d, unreadable %d with a partial inventory", held, uncertain)
	}
}

// A host holds back every start beside an unlisted guest, so work offered there
// would only wait out its patience.
func TestAHostWithAnUnlistedGuestGetsNothingNew(t *testing.T) {
	w := newWorld(t)
	w.add(1, 1)
	w.steps(3)
	w.guests(1, 0)
	w.fakes[Studio].guests["zb-99"] = &supervisor.GuestState{Name: "zb-99", Ready: true}
	w.hostTick()
	keys := w.add(1, 3)
	r := w.steps(3)
	w.guests(2, 2) // the listener it had stays
	for _, key := range keys {
		if r.Offers[key] == Studio {
			t.Fatalf("offered %s to studio: %+v", key, r)
		}
	}
	if !slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, "outside its ledger") }) {
		t.Fatalf("%+v", r.Alerts)
	}
}

func TestStudioPressureMovesOnlyUnassignedWorkToCasa(t *testing.T) {
	w := newWorld(t)
	w.add(1, 3)
	w.steps(4)
	w.guests(3, 0)
	w.take(Studio)
	studio := w.fakes[Studio]
	var running *supervisor.GuestState
	for _, g := range studio.guests {
		if g.Job != nil {
			running = g
		}
	}

	// No launcher signalled a drain. The next host sample reports pressure.
	studio.obs.Pressure = 2
	w.steps(5)
	w.guests(1, 2)
	if studio.guests[running.Name] != running {
		t.Fatal("Studio interrupted the assigned job")
	}
	w.pickup()
	if len(w.queue[1]) != 0 {
		t.Fatal("Casa did not pick up both waiting jobs")
	}
	running.Done = true
	w.add(1, 1)
	w.steps(4)
	w.guests(0, 2)
	if len(w.queue[1]) != 1 {
		t.Fatal("new work should wait while Studio is under pressure and Casa is full")
	}
}

func TestStudioOnlyRequiresFreshProofAndSharesThreeSlots(t *testing.T) {
	w := newWorld(t)
	if err := w.d.Close(); err != nil {
		t.Fatal(err)
	}
	shared := w.path
	w.cfg.StudioOnly = true
	w.cfg.Owners[1] = Owner{Key: testKey(1), Repos: []int64{10}}
	w.cfg.Needs["linux"] = 4096
	w.asking = func(host string) {
		if host != Studio {
			t.Errorf("unexpected contact with %s", host)
		}
	}
	w.sending = w.asking
	if _, err := Open(w.cfg, shared, w); err == nil || !strings.Contains(err.Error(), "studio_only") {
		t.Fatalf("shared state: %v", err)
	}
	w.path = filepath.Join(filepath.Dir(shared), "studio-only.json")
	if err := InitStudioOnly(w.path); err != nil {
		t.Fatal(err)
	}
	w.open()
	w.step()
	w.restart()
	w.down[Studio] = true
	w.add(1, 3)
	second := w.add(2, 2)
	if r := w.steps(2); len(r.Offers) != 0 || !unprovenAlert(r, Studio) {
		t.Fatalf("restart: %+v", r)
	}
	w.down[Studio] = false
	w.fakes[Studio].obs.Boot = "new-studio-boot"
	w.reconfigure(Studio, func(*supervisor.Config) {})
	if r := w.controllerTick(); len(r.Offers) != 0 || !unprovenAlert(r, Studio) {
		t.Fatalf("unsampled: %+v", r)
	}
	w.hostTick()
	// A route that needs more than a Studio slot guarantees gets no offer.
	w.cfg.Needs["linux"] = 1 << 20
	w.restart()
	if r := w.steps(4); len(r.Offers) != 0 ||
		!slices.ContainsFunc(r.Alerts, func(a string) bool { return strings.Contains(a, "cannot guarantee") }) {
		t.Fatalf("unguaranteed route: %+v", r)
	}
	w.guests(0, 0)
	w.cfg.Needs["linux"] = 4096
	w.restart()
	r := w.steps(4)
	if len(r.Offers) != 3 || r.Offers[second[0]] != Studio {
		t.Fatalf("offers: %+v", r)
	}
	w.guests(3, 0)
	w.pickup()
	if len(w.queue[1])+len(w.queue[2]) != 2 {
		t.Fatal(w.queue)
	}
}
