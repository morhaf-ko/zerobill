package supervisor

import (
	"context"
	"crypto/ed25519"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

// fakeHost keeps synthetic guests in memory. Nothing leaves the test process.
type fakeHost struct {
	mu      sync.Mutex
	obs     Observation
	cached  *Observation // if set, Observe repeats it instead of looking
	guests  map[string]*GuestState
	started []Guest
	// Names of guests that were asked to withdraw or were destroyed.
	withdrew, destroyed []string

	observeErr, startErr, withdrawErr, destroyErr error
	ineligible                                    map[int64]bool // by repository
	busy, lingering                               bool           // withdrawal loses the race, shutdown stays listed
	assignAtStart, neverReady                     bool
	failing, hanging                              map[int64]bool // by job ID

	// entering, when set, runs as each call arrives, so a test can hold it open.
	entering func(call string)
}

func (f *fakeHost) enter(call string) {
	f.mu.Lock()
	entering := f.entering
	f.mu.Unlock()
	if entering != nil {
		entering(call)
	}
}

func (f *fakeHost) Observe(context.Context) (Observation, error) {
	f.enter("observe")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cached != nil {
		return *f.cached, f.observeErr
	}
	o := f.obs
	for _, name := range slices.Sorted(maps.Keys(f.guests)) {
		o.Guests = append(o.Guests, *f.guests[name])
	}
	return o, f.observeErr
}

func (f *fakeHost) Verify(_ context.Context, _, repo int64) error {
	f.enter("verify")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ineligible[repo] {
		return errors.New("repository became public")
	}
	return nil
}

func (f *fakeHost) Start(_ context.Context, g Guest) error {
	f.enter("start")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started = append(f.started, g)
	f.guests[g.Name] = &GuestState{Name: g.Name, Ready: !f.neverReady && !f.hanging[g.Want.ID]}
	if f.assignAtStart {
		job := g.Want
		f.guests[g.Name].Job = &job
	}
	if f.failing[g.Want.ID] {
		return errors.New("synthetic start failure")
	}
	return f.startErr
}

func (f *fakeHost) Withdraw(_ context.Context, name string) (bool, error) {
	f.enter("withdraw")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withdrew = append(f.withdrew, name)
	g := f.guests[name]
	return f.busy || g != nil && g.Job != nil && !g.Done, f.withdrawErr
}

func (f *fakeHost) Destroy(_ context.Context, name string) error {
	f.enter("destroy")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.destroyErr != nil {
		return f.destroyErr
	}
	f.destroyed = append(f.destroyed, name)
	if !f.lingering {
		delete(f.guests, name)
	}
	return nil
}

func (f *fakeHost) set(change func(*fakeHost)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

type harness struct {
	t        *testing.T
	s        *Supervisor
	host     *fakeHost
	cfg      Config
	path     string
	now      time.Time
	seq      uint64
	keys     map[int64]ed25519.PrivateKey
	launcher ed25519.PrivateKey
	demand   map[int64][]Job // renewed as a fresh lease before every tick
	withheld map[int64][]int64
	noBeat   bool // the watchdog stops
}

func testKey(b byte) ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = b
	return ed25519.NewKeyFromSeed(seed)
}

func public(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

func testConfig() Config {
	return Config{
		Host: "studio",
		Owners: map[int64]Owner{
			1: {Key: public(testKey(1)), Repos: []int64{10, 11}},
			2: {Key: public(testKey(2)), Repos: []int64{20}},
		},
		Launcher: public(testKey(9)),
		Profiles: map[string]Profile{
			"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256},
			"apple": {MacOS: true, RAMMiB: 10240, CPUs: 4, OverheadMiB: 2048, OverheadCPUs: 1},
		},
		Linux: 3, MacOS: 1, OSMarginMiB: 2048,
		ServiceLimit: 100 * time.Millisecond, ServiceRecover: 50 * time.Millisecond,
	}
}

// newHarness leaves a supervisor that has seen its first sample, with 15 GiB
// and six CPUs to lend.
func newHarness(t *testing.T, change ...func(*Config)) *harness {
	t.Helper()
	h := &harness{
		t: t, cfg: testConfig(), path: filepath.Join(t.TempDir(), "ledger.json"),
		now:  time.Unix(1_000_000, 0),
		keys: map[int64]ed25519.PrivateKey{1: testKey(1), 2: testKey(2)}, launcher: testKey(9),
		demand: map[int64][]Job{}, withheld: map[int64][]int64{},
		host: &fakeHost{guests: map[string]*GuestState{}, obs: Observation{
			Boot: "boot-1", AvailableMiB: 15360 + 2048, CPUs: 6, ServiceLatency: time.Millisecond, Complete: true,
		}},
	}
	for _, c := range change {
		c(&h.cfg)
	}
	if err := Init(h.path); err != nil {
		t.Fatal(err)
	}
	h.open()
	h.tick()
	return h
}

func (h *harness) open() {
	h.t.Helper()
	s, err := Open(h.cfg, h.path, h.host)
	if err != nil {
		h.t.Fatal(err)
	}
	h.s = s
	h.t.Cleanup(func() { s.Close() })
}

func (h *harness) restart() {
	h.t.Helper()
	if err := h.s.Close(); err != nil {
		h.t.Fatal(err)
	}
	h.open()
}

func (h *harness) lease(owner int64) Lease {
	h.seq++
	return Lease{Owner: owner, Host: "studio", Boot: h.host.obs.Boot, Writer: "controller", Seq: h.seq,
		Expires: h.now.Add(MaxLease), Limit: 4, JobMemoryMiB: 2048, Jobs: h.demand[owner], Withheld: h.withheld[owner]}
}

func (h *harness) accept(l Lease) error {
	h.t.Helper()
	raw, sig, err := SignLease(h.keys[l.Owner], l)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.s.Accept(h.now, raw, sig)
}

func (h *harness) drain(holder string, resume bool) error {
	h.t.Helper()
	h.seq++
	raw, sig, err := SignDrain(h.launcher, DrainRequest{Host: "studio", Boot: h.host.obs.Boot,
		Holder: holder, Seq: h.seq, Expires: h.now.Add(MaxLease), Resume: resume})
	if err != nil {
		h.t.Fatal(err)
	}
	return h.s.Drain(h.now, raw, sig)
}

const sampleStep = 5 * time.Second

// advance moves time on one sample.
func (h *harness) advance() {
	h.now = h.now.Add(5 * time.Second)
	h.host.set(func(f *fakeHost) {
		f.obs.At = h.now
		if !h.noBeat {
			f.obs.Watchdog = h.now
		}
	})
}

// tick moves time on one sample, renews the leases and ticks.
func (h *harness) tick() Report {
	h.t.Helper()
	h.advance()
	if h.s.boot == h.host.obs.Boot {
		for _, owner := range slices.Sorted(maps.Keys(h.demand)) {
			if err := h.accept(h.lease(owner)); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	r, err := h.s.Tick(context.Background(), h.now)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) ticks(n int) (last Report) {
	h.t.Helper()
	for range n {
		last = h.tick()
	}
	return last
}

func (h *harness) names() []string {
	h.host.mu.Lock()
	defer h.host.mu.Unlock()
	return slices.Sorted(maps.Keys(h.host.guests))
}

func (h *harness) want(names ...string) {
	h.t.Helper()
	if got := h.names(); !slices.Equal(got, names) {
		h.t.Fatalf("guests %v, want %v", got, names)
	}
}

// running starts one Linux guest per queued job and assigns the first.
func (h *harness) running(jobs int) {
	h.t.Helper()
	for i := range jobs {
		h.demand[1] = append(h.demand[1], linux(10, int64(i+1)))
	}
	h.ticks(jobs)
	h.assign("zb-1", h.demand[1][0])
	h.tick()
}

func (h *harness) assign(name string, job Job) {
	h.host.set(func(f *fakeHost) { f.guests[name].Job = &job })
}

func (h *harness) finish(name string) {
	h.host.set(func(f *fakeHost) { f.guests[name].Done = true })
}

func linux(repo, id int64) Job {
	return Job{Repo: repo, Run: 100, ID: id, Attempt: 1, Profile: "linux"}
}

func apple(repo, id int64) Job {
	return Job{Repo: repo, Run: 100, ID: id, Attempt: 1, Profile: "apple"}
}
