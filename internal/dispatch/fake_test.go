package dispatch

import (
	"context"
	"crypto/ed25519"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

var errLink = errors.New("synthetic link failure")

// fakeHost keeps synthetic guests in memory under a real supervisor.
type fakeHost struct {
	obs    supervisor.Observation
	guests map[string]*supervisor.GuestState
	wants  map[string]string // guest name to the attempt it was started for
	stuck  string            // guest that cannot be destroyed
	broken map[string]bool   // attempts whose guests fail to start
	unsure string            // guest whose withdrawal cannot be confirmed
}

func (f *fakeHost) Observe(context.Context) (supervisor.Observation, error) {
	o := f.obs
	for _, name := range slices.Sorted(maps.Keys(f.guests)) {
		o.Guests = append(o.Guests, *f.guests[name])
	}
	return o, nil
}

func (*fakeHost) Verify(context.Context, int64, int64) error { return nil }

func (f *fakeHost) Start(_ context.Context, g supervisor.Guest) error {
	f.guests[g.Name] = &supervisor.GuestState{Name: g.Name, Ready: true}
	f.wants[g.Name] = g.Want.Key(g.Owner)
	if f.broken[g.Want.Key(g.Owner)] {
		return errors.New("synthetic start failure")
	}
	return nil
}

func (f *fakeHost) Withdraw(_ context.Context, name string) (bool, error) {
	if name == f.unsure {
		return false, errors.New("synthetic withdrawal failure")
	}
	g := f.guests[name]
	return g != nil && g.Job != nil && !g.Done, nil
}

func (f *fakeHost) Destroy(_ context.Context, name string) error {
	if name == f.stuck {
		return errors.New("synthetic shutdown failure")
	}
	delete(f.guests, name)
	return nil
}

// world is both hosts, the controller and the queue. It is also the Link.
type world struct {
	t           *testing.T
	d           *Dispatcher
	cfg         Config
	path        string
	now         time.Time
	seq         uint64 // drain requests
	nextJobID   int64
	supervisors map[string]*supervisor.Supervisor
	fakes       map[string]*fakeHost

	down, dropped, unacked map[string]bool          // unreadable, lease lost, reply lost
	skew                   map[string]time.Duration // a host's clock minus the controller's
	sending, asking        func(host string)

	queue    map[int64][]supervisor.Job
	withheld map[int64][]int64
	infra    int
	failed   map[int64]bool // owners whose demand read fails
}

func (w *world) Status(_ context.Context, host string) (supervisor.Status, error) {
	if w.asking != nil {
		w.asking(host)
	}
	if w.down[host] {
		return supervisor.Status{}, errLink
	}
	st, err := w.supervisors[host].Status()
	st.Now = w.hostNow(host)
	return st, err
}

func (w *world) hostNow(host string) time.Time { return w.now.Add(w.skew[host]) }

func (w *world) Send(_ context.Context, host string, raw, sig []byte) error {
	if w.down[host] || w.dropped[host] {
		return errLink
	}
	if w.sending != nil {
		w.sending(host)
	}
	if err := w.supervisors[host].Accept(w.hostNow(host), raw, sig); err != nil {
		return err
	}
	if w.unacked[host] {
		return errLink
	}
	return nil
}

func testKey(b byte) ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = b
	return ed25519.NewKeyFromSeed(seed)
}

func public(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

func hostConfig(name string) supervisor.Config {
	c := supervisor.Config{
		Host: name,
		Owners: map[int64]supervisor.Owner{
			1: {Key: public(testKey(1)), Repos: []int64{10}},
			2: {Key: public(testKey(2)), Repos: []int64{20}},
		},
		Launcher: public(testKey(9)),
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}},
		Linux:    3, OSMarginMiB: 2048,
		ServiceLimit: 100 * time.Millisecond, ServiceRecover: 50 * time.Millisecond,
	}
	if name == Casa {
		c.Profiles = map[string]supervisor.Profile{"linux": {RAMMiB: 2304, CPUs: 1, OverheadMiB: 256}}
		c.Linux, c.SharedMiB = 2, 5120
	}
	return c
}

func newWorld(t *testing.T, change ...func(*supervisor.Config)) *world {
	t.Helper()
	dir := t.TempDir()
	w := &world{
		t: t, path: filepath.Join(dir, "dispatch.json"), now: time.Unix(1_000_000, 0),
		cfg: Config{Writer: "controller", Needs: map[string]int{"linux": 2048}, Owners: map[int64]Owner{
			1: {Key: testKey(1), Repos: []int64{10}, Infrastructure: true},
			2: {Key: testKey(2), Repos: []int64{20}},
		}},
		supervisors: map[string]*supervisor.Supervisor{}, fakes: map[string]*fakeHost{},
		down: map[string]bool{}, dropped: map[string]bool{}, unacked: map[string]bool{}, skew: map[string]time.Duration{},
		queue: map[int64][]supervisor.Job{}, withheld: map[int64][]int64{}, failed: map[int64]bool{},
	}
	for _, name := range hosts {
		c := hostConfig(name)
		for _, f := range change {
			f(&c)
		}
		path := filepath.Join(dir, name+".json")
		if err := supervisor.Init(path); err != nil {
			t.Fatal(err)
		}
		w.fakes[name] = &fakeHost{guests: map[string]*supervisor.GuestState{}, wants: map[string]string{}, obs: supervisor.Observation{
			Boot: name + "-boot", AvailableMiB: 1 << 16, CPUs: 16, ServiceLatency: time.Millisecond, Complete: true,
		}}
		s, err := supervisor.Open(c, path, w.fakes[name])
		if err != nil {
			t.Fatal(err)
		}
		w.supervisors[name] = s
		t.Cleanup(func() { s.Close() })
	}
	if err := Init(w.path); err != nil {
		t.Fatal(err)
	}
	w.open()
	w.hostTick() // first samples
	return w
}

func (w *world) open() {
	w.t.Helper()
	d, err := Open(w.cfg, w.path, w)
	if err != nil {
		w.t.Fatal(err)
	}
	w.d = d
	w.t.Cleanup(func() { d.Close() })
}

// reconfigure restarts one host's agent with a changed config. Its ledger stays,
// and it has no boot session until it samples again.
func (w *world) reconfigure(host string, change func(*supervisor.Config)) {
	w.t.Helper()
	if err := w.supervisors[host].Close(); err != nil {
		w.t.Fatal(err)
	}
	c := hostConfig(host)
	change(&c)
	s, err := supervisor.Open(c, filepath.Join(filepath.Dir(w.path), host+".json"), w.fakes[host])
	if err != nil {
		w.t.Fatal(err)
	}
	w.supervisors[host] = s
	w.t.Cleanup(func() { s.Close() })
}

func (w *world) restart() {
	w.t.Helper()
	if err := w.d.Close(); err != nil {
		w.t.Fatal(err)
	}
	w.open()
}

// handshake is the first Tick after a start: it offers nothing new, and sends the
// leases the hosts must accept before they get work.
func (w *world) handshake() {
	w.t.Helper()
	if r := w.controllerTick(); len(r.Offers) != 0 {
		w.t.Fatalf("offered before a host accepted a lease: %+v", r)
	}
}

// add queues n jobs for an owner and returns their attempt keys.
func (w *world) add(owner int64, n int) (keys []string) {
	for range n {
		w.nextJobID++
		j := supervisor.Job{Repo: owner * 10, Run: 1, ID: w.nextJobID, Attempt: 1, Profile: "linux"}
		w.queue[owner] = append(w.queue[owner], j)
		keys = append(keys, j.Key(owner))
	}
	return keys
}

func (w *world) demand() map[int64]Demand {
	out := map[int64]Demand{}
	for id := range w.cfg.Owners {
		if !w.failed[id] {
			d := Demand{Jobs: slices.Clone(w.queue[id]), Withheld: w.withheld[id]}
			if w.cfg.Owners[id].Infrastructure {
				d.Infrastructure = w.infra
			}
			out[id] = d
		}
	}
	return out
}

func (w *world) controllerTick() Report {
	w.t.Helper()
	r, err := w.d.Tick(context.Background(), w.now, w.demand())
	if err != nil {
		w.t.Fatal(err)
	}
	return r
}

func (w *world) hostTick() {
	w.t.Helper()
	w.now = w.now.Add(5 * time.Second)
	for _, name := range hosts {
		f := w.fakes[name]
		at := w.hostNow(name)
		f.obs.At, f.obs.Watchdog = at, at
		if _, err := w.supervisors[name].Tick(context.Background(), at); err != nil {
			w.t.Fatal(err)
		}
	}
}

// step runs the controller and then both hosts, and checks that no two unused
// guests anywhere wait for the same attempt and Casa never exceeds two.
func (w *world) step() Report {
	w.t.Helper()
	r := w.controllerTick()
	w.hostTick()
	waiting := map[string]string{}
	for _, name := range hosts {
		st, err := w.supervisors[name].Status()
		if err != nil {
			w.t.Fatal(err)
		}
		for _, g := range st.Guests {
			if g.Listening == "" {
				continue
			}
			if other := waiting[g.Listening]; other != "" {
				w.t.Fatalf("%s has a listener on %s and %s", g.Listening, other, name)
			}
			waiting[g.Listening] = name
		}
	}
	if n := len(w.fakes[Casa].guests); n > casaSlots {
		w.t.Fatalf("%d guests on casa", n)
	}
	return r
}

func (w *world) steps(n int) (last Report) {
	w.t.Helper()
	for range n {
		last = w.step()
	}
	return last
}

// pickup lets GitHub give every listening guest the oldest queued job.
func (w *world) pickup() {
	for _, name := range hosts {
		f := w.fakes[name]
		for _, guest := range slices.Sorted(maps.Keys(f.guests)) {
			if f.guests[guest].Job != nil {
				continue
			}
			for _, owner := range []int64{1, 2} {
				if len(w.queue[owner]) > 0 {
					j := w.queue[owner][0]
					w.queue[owner] = w.queue[owner][1:]
					f.guests[guest].Job = &j
					break
				}
			}
		}
	}
}

// take gives one host's first listening guest the job it was started for.
func (w *world) take(host string) {
	f := w.fakes[host]
	for _, guest := range slices.Sorted(maps.Keys(f.guests)) {
		for owner, jobs := range w.queue {
			i := slices.IndexFunc(jobs, func(j supervisor.Job) bool { return j.Key(owner) == f.wants[guest] })
			if f.guests[guest].Job == nil && i >= 0 {
				j := jobs[i]
				w.queue[owner] = slices.Delete(jobs, i, i+1)
				f.guests[guest].Job = &j
				return
			}
		}
	}
	w.t.Fatalf("no listening guest on %s", host)
}

// starts counts every guest ever started for an attempt, on either host.
func (w *world) starts(key string) (n int) {
	for _, f := range w.fakes {
		for _, want := range f.wants {
			if want == key {
				n++
			}
		}
	}
	return n
}

func (w *world) guests(studio, casa int) {
	w.t.Helper()
	if s, c := len(w.fakes[Studio].guests), len(w.fakes[Casa].guests); s != studio || c != casa {
		w.t.Fatalf("%d studio and %d casa guests, want %d and %d", s, c, studio, casa)
	}
}

func (w *world) drain(host, holder string, resume bool) {
	w.t.Helper()
	w.seq++
	raw, sig, err := supervisor.SignDrain(testKey(9), supervisor.DrainRequest{Host: host, Boot: w.fakes[host].obs.Boot,
		Holder: holder, Seq: w.seq, Expires: w.now.Add(supervisor.MaxLease), Resume: resume})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.supervisors[host].Drain(w.now, raw, sig); err != nil {
		w.t.Fatal(err)
	}
}
