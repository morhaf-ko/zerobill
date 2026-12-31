package hostmeter_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// step is the collect and tick period the meter asks for.
const step = 5 * time.Second

const (
	answers = iota
	refuses
	hangs
)

// rig is the real watchdog, meter, Linux adapter and supervisor on the journey's
// host, on synctest's clock.
type rig struct {
	t         *testing.T
	j         *journey
	dir       string
	slot      linuxhost.Slot
	key       ed25519.PrivateKey
	seq       uint64
	probe     int
	limit     time.Duration // of the protected service's latency
	blind     bool          // /proc/meminfo cannot be read
	job       *supervisor.Job
	watchdog  *hostmeter.Watchdog
	meter     *hostmeter.Meter
	host      *linuxhost.Host
	sup       *supervisor.Supervisor
	began     time.Time // of the last collection
	collected error
}

// Runner reports the job GitHub gave the runner, if any.
func (r *rig) Runner(ctx context.Context, owner, repo int64, name string) (linuxhost.Runner, error) {
	got, err := r.j.Runner(ctx, owner, repo, name)
	if r.job != nil {
		got.Busy, got.Idle, got.Job = true, false, r.job
	}
	return got, err
}

func (r *rig) Scope(ctx context.Context, owner, repo int64) (linuxhost.Scope, error) {
	return r.j.Scope(ctx, owner, repo)
}

func (r *rig) Register(ctx context.Context, owner, repo int64, name, profile string) ([]byte, error) {
	return r.j.Register(ctx, owner, repo, name, profile)
}

func (r *rig) Remove(ctx context.Context, owner, repo int64, name string) error {
	return r.j.Remove(ctx, owner, repo, name)
}

func newRig(t *testing.T) *rig {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, j: &journey{}, dir: t.TempDir(), key: key, limit: time.Second,
		slot: linuxhost.Slot{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Unit: unit}}
	r.watchdog, err = hostmeter.OpenWatchdog(filepath.Join(r.dir, "heartbeat"), "linux", hostmeter.Readers{Now: time.Now,
		ReadFile: func(string) ([]byte, error) { return []byte("boot-1\n"), nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := linuxhost.Init(filepath.Join(r.dir, "slots.json")); err != nil {
		t.Fatal(err)
	}
	if err := supervisor.Init(filepath.Join(r.dir, "ledger.json")); err != nil {
		t.Fatal(err)
	}
	r.start()
	return r
}

// start builds everything that a restart of the supervising process loses.
func (r *rig) start() {
	r.t.Helper()
	meter, err := hostmeter.New(hostmeter.Config{OS: "linux", Slots: []linuxhost.Slot{r.slot}, Systemctl: "/usr/bin/systemctl",
		Heartbeat: filepath.Join(r.dir, "heartbeat"), Horizon: 2 * time.Minute, MemoryStall: hostmeter.Limits{Elevated: 5, Severe: 20},
		IOStall: hostmeter.Limits{Elevated: 10, Severe: 40}}, hostmeter.Readers{Run: r.j.run, Now: time.Now,
		ReadFile: func(path string) ([]byte, error) {
			if r.blind && path == "/proc/meminfo" {
				return nil, errors.New("unreadable")
			}
			return r.j.read(path)
		},
		Probe: func(ctx context.Context) error {
			if r.probe == hangs {
				<-ctx.Done()
				return ctx.Err()
			}
			time.Sleep(time.Millisecond)
			if r.probe == refuses {
				return errors.New("connection refused")
			}
			return nil
		}})
	if err != nil {
		r.t.Fatal(err)
	}
	meter.DisownPID()
	r.meter = meter
	r.host, err = linuxhost.Open(linuxhost.Config{Enabled: true, Host: "casa", Repos: map[int64][]int64{1: {10}},
		Slots: []linuxhost.Slot{r.slot}, Systemctl: "/usr/bin/systemctl", CredentialDir: filepath.Join(r.dir, "credentials")},
		filepath.Join(r.dir, "slots.json"), r, meter, r.j, r.j.run)
	if err != nil {
		r.t.Fatal(err)
	}
	// Two slots are permitted, so that recovery has a second step to take.
	r.sup, err = supervisor.Open(supervisor.Config{Host: "casa",
		Owners:   map[int64]supervisor.Owner{1: {Key: r.key.Public().(ed25519.PublicKey), Repos: []int64{10}}},
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}}, Linux: 2,
		OSMarginMiB: 1024, ServiceLimit: r.limit, ServiceRecover: r.limit},
		filepath.Join(r.dir, "ledger.json"), r.host)
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) stop() {
	r.sup.Close()
	r.host.Close()
}

func (r *rig) close() {
	r.stop()
	r.watchdog.Close()
}

// collect takes one measurement, a step after the last one began or at once if
// that one ran longer, as hostagent's ticker does.
func (r *rig) collect() {
	r.t.Helper()
	time.Sleep(time.Until(r.began.Add(step)))
	r.began = time.Now()
	if err := r.watchdog.Beat(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	r.collected = r.meter.Collect(context.Background())
}

// tick renews the demand for one job and supervises.
func (r *rig) tick() supervisor.Report {
	r.t.Helper()
	r.seq++
	raw, sig, err := supervisor.SignLease(r.key, supervisor.Lease{Owner: 1, Host: "casa", Boot: "boot-1", Writer: "w", Seq: r.seq,
		Expires: time.Now().Add(20 * time.Second), Limit: 2, JobMemoryMiB: 512,
		Jobs: []supervisor.Job{{Repo: 10, Run: 100, ID: 1, Attempt: 1, Profile: "linux"}}})
	if err != nil {
		r.t.Fatal(err)
	}
	_ = r.sup.Accept(time.Now(), raw, sig) // refused until the first sample names the boot
	report, err := r.sup.Tick(context.Background(), time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	synctest.Wait() // for the adapter's launch or stop
	return report
}

func (r *rig) next() supervisor.Report {
	r.t.Helper()
	r.collect()
	return r.tick()
}

func (r *rig) status() supervisor.Status {
	r.t.Helper()
	s, err := r.sup.Status()
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// until steps until done, and returns how long that took.
func (r *rig) until(what string, done func(supervisor.Report) bool) time.Duration {
	r.t.Helper()
	began := time.Now()
	for range 100 {
		if done(r.next()) {
			return time.Since(began)
		}
	}
	r.t.Fatalf("never %s: %+v, %+v, collected %v", what, r.status(), r.meter.Gaps(), r.collected)
	return 0
}

// listen brings the host from cold to one idle listener.
func (r *rig) listen() {
	r.t.Helper()
	r.until("listening", func(supervisor.Report) bool {
		g := r.status().Guests
		return len(g) == 1 && g[0].Listening != ""
	})
	r.next()
}

// recovers requires admission to stay shut for three healthy minutes and then to
// reopen with one slot of the two.
func (r *rig) recovers() {
	r.t.Helper()
	open := r.until("reopened", func(got supervisor.Report) bool {
		if got.Reason != "pressure" && got.Reason != "stale" {
			return true
		}
		if got.Started != "" || r.status().Slots != 0 {
			r.t.Fatalf("admitted while shut: %+v", got)
		}
		return false
	})
	if open < 3*time.Minute || open > 4*time.Minute {
		r.t.Fatalf("reopened after %s", open)
	}
	if slots := r.status().Slots; slots != 1 {
		r.t.Fatalf("%d slots on reopening, want 1", slots)
	}
}

func TestFailedProbeShutsAdmissionUntilFullRecovery(t *testing.T) {
	for name, failure := range map[string]int{"error": refuses, "timeout": hangs} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				defer r.close()
				r.listen()

				r.probe = failure
				got := r.next()
				if got.Reason != "pressure" || r.collected == nil || r.meter.Gaps()["probe"] == "" ||
					(failure == hangs) != errors.Is(r.collected, context.DeadlineExceeded) {
					t.Fatalf("%+v, collected %v, gaps %v", got, r.collected, r.meter.Gaps())
				}
				// The unused listener goes, and its memory comes back with the
				// probe still failing.
				r.until("released", func(supervisor.Report) bool { return len(r.status().Guests) == 0 })
				if r.j.active || r.j.registered {
					t.Fatal("the idle guest is still there")
				}
				r.probe = answers
				r.recovers()
				second := r.until("given a second slot", func(supervisor.Report) bool { return r.status().Slots == 2 })
				if second < 3*time.Minute-step || second > 4*time.Minute {
					t.Fatalf("second slot after %s", second)
				}
			})
		})
	}
}

// The supervisor accepts any limit, the largest duration included, which no
// measured latency is over.
func TestFailedProbeIsOverTheLargestLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.close()
		r.limit = math.MaxInt64
		r.stop()
		r.start()
		r.probe = refuses
		for range 12 { // past the meter's warm-up and the supervisor's baseline
			if got := r.next(); got.Started != "" {
				t.Fatalf("admitted on a failed probe: %+v", got)
			}
		}
		if got := r.tick(); got.Reason != "pressure" || r.status().Slots != 0 {
			t.Fatalf("%+v, %d slots", got, r.status().Slots)
		}
	})
}

func TestFailedProbeKeepsActiveJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.close()
		r.listen()
		r.job = &supervisor.Job{Repo: 10, Run: 100, ID: 1, Attempt: 1, Profile: "linux"}
		r.until("assigned", func(supervisor.Report) bool { return r.status().Guests[0].Running != "" })

		r.probe = hangs
		for range 4 {
			if got := r.next(); got.Reason != "pressure" {
				t.Fatalf("%+v", got)
			}
		}
		if g := r.status().Guests; len(g) != 1 || g[0].Running == "" || !r.j.active || !r.j.registered {
			t.Fatalf("the job was disturbed: %+v", g)
		}
	})
}

// A failure must reach the supervisor even if no tick follows it in time.
func TestFailedProbeIsNotLost(t *testing.T) {
	once := func(r *rig) {
		r.probe = refuses
		r.collect()
		r.probe = answers
	}
	for name, miss := range map[string]func(*rig){
		"a good collection before the tick": func(r *rig) { once(r); r.collect() },
		"the supervisor stalled": func(r *rig) {
			once(r)
			for range 12 {
				r.collect()
			}
		},
		"the meter was warming up": func(r *rig) {
			r.stop()
			r.start()
			once(r)
			for range 8 {
				r.collect()
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				defer r.close()
				r.listen()
				miss(r)
				if got := r.tick(); got.Reason != "pressure" {
					t.Fatalf("%+v, gaps %v", got, r.meter.Gaps())
				}
				r.recovers()
			})
		})
	}
}

func TestRecoveryStartsAgainAfterAnInterruption(t *testing.T) {
	for name, interrupt := range map[string]func(*rig){
		"restart": func(r *rig) { r.stop(); r.start() },
		"second failure": func(r *rig) {
			r.probe = refuses
			r.next()
			r.probe = answers
		},
		"missing evidence": func(r *rig) {
			r.blind = true
			if got := r.next(); got.Reason != "stale" {
				r.t.Fatalf("%+v", got)
			}
			r.blind = false
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				defer r.close()
				r.listen()
				r.probe = refuses
				r.next()
				r.probe = answers
				for range 30 { // two and a half of the three minutes
					r.next()
				}
				interrupt(r)
				r.recovers()
			})
		})
	}
}

// Evidence the meter cannot read is not an unhealthy service: admission is shut
// only while it is missing.
func TestMissingEvidenceNeedsNoRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.close()
		r.listen()
		r.blind = true
		if got := r.next(); got.Reason != "stale" || r.meter.Gaps()["probe"] != "" {
			t.Fatalf("%+v, gaps %v", got, r.meter.Gaps())
		}
		r.blind = false
		if got := r.next(); got.Reason == "stale" || got.Reason == "pressure" || r.status().Slots != 2 {
			t.Fatalf("%+v, %d slots", got, r.status().Slots)
		}
	})
}
