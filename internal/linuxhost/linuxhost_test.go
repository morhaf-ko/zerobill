package linuxhost

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// One queued job goes from a signed lease through a real supervisor to a
// released charge, on both backends. Nothing on the normal path is alerted.
func TestOneJobThroughTheSupervisor(t *testing.T) {
	for name, config := range backends {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, config)
			c := newController(t, r)
			c.tick()
			if got := c.tick(); got.Started != "zb-1" {
				t.Fatalf("started %+v", got)
			}
			if len(r.auth.registered) != 1 || r.auth.registered[0] != r.cfg.Host+"-zb-1" {
				t.Fatalf("registrations %v", r.auth.registered)
			}
			if name == "systemd" {
				if r.credential() != secret || r.native.called("start --no-block "+unit) != 1 {
					t.Fatalf("launch: %v", r.native.calls)
				}
			} else {
				dd := "shell --start=false --workdir=/ " + lane + " sudo dd of=/run/zerobill/jitconfig status=none"
				for _, call := range []string{
					"--tty=false clone --start=false --mount-none --cpus=2 --memory=4 " + base + " " + lane,
					"--tty=false start " + lane, dd, "sudo systemctl start --no-block zerobill-runner.service",
				} {
					if r.native.called(call) != 1 {
						t.Fatalf("missing %q in %v", call, r.native.calls)
					}
				}
				if r.native.stdin[limactl+" --tty=false "+dd] != secret {
					t.Fatal("the registration did not arrive on standard input")
				}
			}
			c.tick()
			r.assign(c.job)
			c.tick()
			if got := c.held(); len(got) != 1 || got[0].Running != c.job.Key(1) {
				t.Fatalf("assigned %+v", got)
			}

			// GitHub drops a one-job runner when its job ends. That alone ends
			// nothing: the unit or VM has to exit.
			r.auth.set(func(a *fakeAuthority) { a.runners = map[string]*Runner{} })
			c.tick()
			if got := c.held(); len(got) != 1 || r.native.called(" stop ") != 0 {
				t.Fatalf("ended a live guest on a missing registration: %+v, %v", got, r.native.calls)
			}
			r.exit()
			c.ticks(4)
			c.released()
			if len(r.fence.excluded) != 0 || r.native.called(" stop ") != 0 {
				t.Fatal("an exited guest needed no exclusion or stop", r.native.calls)
			}
			if name == "systemd" && r.credential() != "" {
				t.Fatal("the registration file stayed")
			}
			if name == "lima" && r.native.called("--tty=false delete "+lane) != 1 {
				t.Fatalf("cleanup: %v", r.native.calls)
			}
		})
		t.Run(name+" idle", func(t *testing.T) {
			r := newRig(t, config)
			c := newController(t, r)
			c.ticks(3)
			c.limit = 0
			c.ticks(5)
			c.released()
			if !r.fence.excluded[r.cfg.Host+"-zb-1"] || r.fence.restored != 0 || r.native.called(" stop ") != 1 {
				t.Fatal("idle listener was not excluded and stopped once", r.native.calls)
			}
		})
	}
}

// controller leases one queued job to a supervisor over the rig's host.
type controller struct {
	r     *rig
	s     *supervisor.Supervisor
	key   ed25519.PrivateKey
	job   supervisor.Job
	seq   uint64
	limit int
}

func newController(t *testing.T, r *rig) *controller {
	t.Helper()
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	path := filepath.Join(t.TempDir(), "ledger.json")
	if err := supervisor.Init(path); err != nil {
		t.Fatal(err)
	}
	s, err := supervisor.Open(supervisor.Config{
		Host:     r.cfg.Host,
		Owners:   map[int64]supervisor.Owner{1: {Key: key.Public().(ed25519.PublicKey), Repos: []int64{10}}},
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}},
		Linux:    1, OSMarginMiB: 2048, ServiceLimit: 100 * time.Millisecond, ServiceRecover: 50 * time.Millisecond,
	}, path, r.host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &controller{r: r, s: s, key: key, limit: 1, job: supervisor.Job{Repo: 10, Run: 100, ID: 7, Attempt: 1, Profile: "linux"}}
}

func (c *controller) tick() supervisor.Report {
	t := c.r.t
	t.Helper()
	c.r.advance(5 * time.Second)
	if c.seq > 0 {
		raw, sig, err := supervisor.SignLease(c.key, supervisor.Lease{Owner: 1, Host: c.r.cfg.Host, Boot: "boot-1",
			Writer: "controller", Seq: c.seq, Expires: c.r.now().Add(supervisor.MaxLease), Limit: c.limit, JobMemoryMiB: 512, Jobs: []supervisor.Job{c.job}})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.s.Accept(c.r.now(), raw, sig); err != nil {
			t.Fatal(err)
		}
	}
	c.seq++
	report, err := c.s.Tick(context.Background(), c.r.now())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Alerts) != 0 {
		t.Fatalf("alerts on the normal path: %v", report.Alerts)
	}
	c.r.host.work.Wait()
	return report
}

func (c *controller) ticks(n int) {
	c.r.t.Helper()
	for range n {
		c.tick()
	}
}

func (c *controller) held() []supervisor.Commitment {
	c.r.t.Helper()
	st, err := c.s.Status()
	if err != nil {
		c.r.t.Fatal(err)
	}
	return st.Guests
}

func (c *controller) released() {
	t := c.r.t
	t.Helper()
	if got := c.held(); len(got) != 0 {
		t.Fatalf("charge not released: %+v, %v", got, c.r.native.calls)
	}
	if len(c.r.auth.registered) != 1 {
		t.Fatalf("started again: %v", c.r.auth.registered)
	}
	if o := c.r.observe(); len(o.Guests) != 0 {
		t.Fatalf("leftovers %+v", o.Guests)
	}
}

// GitHub is read after the host was measured. A slow answer must neither age the
// measurement out, which closes every owner's listeners, nor use up another
// owner's read or the time its caller has to act.
func TestASlowReadLeavesTheSampleFresh(t *testing.T) {
	const second = "zerobill-slot2.service"
	for name, test := range map[string]struct {
		slow   []int64
		spent  time.Duration // age of the watchdog's beat when the host is measured
		within time.Duration // the caller's deadline, none if zero
	}{
		"one owner hangs":     {slow: []int64{1}},
		"both owners hang":    {slow: []int64{1, 2}},
		"after an older beat": {slow: []int64{1, 2}, spent: 8 * time.Second},
		"within a short tick": {slow: []int64{1, 2}, within: 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, unitConfig, func(c *Config) {
				c.Repos[2] = []int64{20}
				c.Slots = append(c.Slots, Slot{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Unit: second})
			})
			r.native.set(func(f *fakeNative) { f.units[second] = idleUnit() })
			r.auth.set(func(a *fakeAuthority) { a.scopes[20] = Scope{Owner: 2, Private: true, Trusted: true} })
			r.meter.set(func(s *Sample) {
				s.ResidentMiB = map[string]int{unit: 0, second: 0}
				s.Watchdog = s.At.Add(-test.spent)
			})
			r.start()
			other := guest("zb-2")
			other.Owner, other.Want.Repo = 2, 20
			if err := r.host.Start(t.Context(), other); err != nil {
				t.Fatal(err)
			}
			r.host.work.Wait()

			// A hung read lasts until its deadline, or a whole GitHub timeout.
			r.auth.set(func(a *fakeAuthority) {
				a.reading = func(ctx context.Context, owner int64) error {
					if !slices.Contains(test.slow, owner) {
						return ctx.Err()
					}
					wait := 30 * time.Second
					if deadline, ok := ctx.Deadline(); ok {
						wait = time.Until(deadline)
					}
					r.advance(wait)
					return context.DeadlineExceeded
				}
			})
			ctx := t.Context()
			if test.within > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, test.within)
				defer cancel()
			}
			began := r.now()
			o, err := r.host.Observe(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if spent := r.now().Sub(began); test.within > 0 && spent > test.within/2 {
				t.Fatalf("reads took %s of the caller's %s", spent, test.within)
			}
			for what, at := range map[string]time.Time{"sample": o.At, "watchdog": o.Watchdog} {
				if age := r.now().Sub(at); age >= fresh {
					t.Fatalf("the %s is %s old", what, age)
				}
			}
			if len(o.Guests) != 2 {
				t.Fatalf("guests %+v", o.Guests)
			}
			for i, g := range o.Guests {
				// Unread is neither ready nor finished, so the guest is kept.
				if want := !slices.Contains(test.slow, int64(i+1)); g.Ready != want || g.Done {
					t.Errorf("owner %d: %+v", i+1, g)
				}
			}
		})
	}
}

func TestOpenRejectsUnsafeBindings(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"no host":            func(c *Config) { c.Host = "" },
		"no slots":           func(c *Config) { c.Slots = nil },
		"no scope":           func(c *Config) { c.Repos = nil },
		"shared repository":  func(c *Config) { c.Repos = map[int64][]int64{1: {10}, 2: {10}} },
		"no memory":          func(c *Config) { c.Slots[0].MemoryMiB = 0 },
		"no CPUs":            func(c *Config) { c.Slots[0].CPUs = 0 },
		"no profile":         func(c *Config) { c.Slots[0].Profile = "" },
		"both backends":      func(c *Config) { c.Slots[0].Instance = lane },
		"neither backend":    func(c *Config) { c.Slots[0].Unit = "" },
		"option as unit":     func(c *Config) { c.Slots[0].Unit = "--force.service" },
		"reserved name":      func(c *Config) { c.Slots[0].Unit, c.Slots[0].Instance = "", "zb-1" },
		"slot bound twice":   func(c *Config) { c.Slots = append(c.Slots, c.Slots[0]) },
		"relative systemctl": func(c *Config) { c.Systemctl = "systemctl" },
		"no credential dir":  func(c *Config) { c.CredentialDir = "" },
		"base is a slot": func(c *Config) {
			*c = limaTestConfig("/srv")
			c.LimaBase = lane
		},
		"no autostart check": func(c *Config) {
			*c = limaTestConfig("/srv")
			c.AutostartDirs = nil
		},
	} {
		cfg := unitConfig("/srv")
		change(&cfg)
		r := &fakeNative{}
		if h, err := Open(cfg, filepath.Join(t.TempDir(), "slots.json"), &fakeAuthority{}, &fakeMeter{}, &fakeFence{}, r.run); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v %v", name, h, err)
		}
	}
	// A missing record is the operator's to initialize, never repaired.
	if _, err := Open(unitConfig("/srv"), filepath.Join(t.TempDir(), "slots.json"), &fakeAuthority{}, &fakeMeter{}, &fakeFence{}, (&fakeNative{}).run); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing record: %v", err)
	}
}

func TestDisabledUntilTheOperatorEnablesIt(t *testing.T) {
	if (Config{}).Enabled {
		t.Fatal("enabled by default")
	}
	r := newRig(t, unitConfig, func(c *Config) { c.Enabled = false })
	if err := r.host.Start(context.Background(), guest("zb-1")); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	if o := r.observe(); o.CPUs != 0 {
		t.Fatalf("a disabled host lends %d CPUs", o.CPUs)
	}
	if len(r.auth.registered) != 0 || r.native.called(" start ") != 0 {
		t.Fatal(r.native.calls)
	}
}

func TestLaunchIsRefused(t *testing.T) {
	scope := func(change func(*Scope)) func(*rig) {
		return func(r *rig) {
			s := r.auth.scopes[10]
			change(&s)
			r.auth.scopes[10] = s
		}
	}
	measure := func(change func(*Sample)) func(*rig) { return func(r *rig) { r.meter.set(change) } }
	property := func(key, value string) func(*rig) { return func(r *rig) { r.native.units[unit][key] = value } }
	for _, test := range []struct {
		name   string
		config func(string) Config
		break_ func(*rig)
	}{
		{"public repository", unitConfig, scope(func(s *Scope) { s.Private = false })},
		{"untrusted repository", unitConfig, scope(func(s *Scope) { s.Trusted = false })},
		{"transferred repository", unitConfig, scope(func(s *Scope) { s.Owner = 2 })},
		{"stale scope", unitConfig, scope(func(s *Scope) { s.CheckedAt = time.Unix(1_000_000-15, 0) })},
		{"scope outage", unitConfig, func(r *rig) { r.auth.scopeErr = errors.New("unreachable") }},
		{"outside local scope", unitConfig, func(r *rig) { r.host.cfg.Repos = map[int64][]int64{1: {11}} }},
		{"no watchdog", unitConfig, measure(func(s *Sample) { s.Watchdog = time.Time{} })},
		{"stopped watchdog", unitConfig, measure(func(s *Sample) { s.Watchdog = s.At.Add(-15 * time.Second) })},
		{"stale measurement", unitConfig, measure(func(s *Sample) { s.At = s.At.Add(-15 * time.Second) })},
		{"invalid measurement", unitConfig, measure(func(s *Sample) { s.AvailableMiB = -1 })},
		{"measured autostart", unitConfig, measure(func(s *Sample) { s.Autostart = true })},
		{"wanted unit", unitConfig, property("WantedBy", "default.target")},
		{"timer unit", unitConfig, property("TriggeredBy", "zerobill.timer")},
		{"enabled unit", unitConfig, property("UnitFileState", "enabled")},
		{"restarting unit", unitConfig, property("Restart", "always")},
		{"unknown unit", unitConfig, func(r *rig) { delete(r.native.units, unit) }},
		{"busy unit", unitConfig, property("ActiveState", "active")},
		{"unbounded memory", unitConfig, property("MemoryMax", "infinity")},
		{"oversized memory", unitConfig, property("MemoryMax", "8589934592")},
		{"unbounded CPU", unitConfig, property("CPUQuotaPerSecUSec", "infinity")},
		{"oversized CPU", unitConfig, property("CPUQuotaPerSecUSec", "1min 30s")},
		{"killed on stop", unitConfig, property("SendSIGKILL", "yes")},
		{"unreloaded unit", unitConfig, property("NeedDaemonReload", "yes")},
		{"login autostart", limaTestConfig, func(r *rig) { plist(r, "io.lima-vm.autostart."+lane+".plist") }},
		{"boot autostart", limaTestConfig, func(r *rig) { plist(r, "io.lima-vm.daemon."+base+".plist") }},
		{"autostarted base", limaTestConfig, func(r *rig) { r.native.instances[base].AutoStartedIdentifier = "x" }},
		{"leftover instance", limaTestConfig, func(r *rig) { r.native.instances[lane] = &instance{Name: lane, Status: "Stopped"} }},
		{"missing base", limaTestConfig, func(r *rig) { delete(r.native.instances, base) }},
		{"running base", limaTestConfig, func(r *rig) { r.native.instances[base].Status = "Running" }},
		{"wrong clone size", limaTestConfig, func(r *rig) { r.native.mismatch = true }},
		{"unreadable inventory", limaTestConfig, func(r *rig) { r.native.fail["list"] = errors.New("synthetic") }},
		{"scope lost while booting", limaTestConfig, func(r *rig) {
			r.native.afterBoot = func() { r.auth.set(func(a *fakeAuthority) { a.scopeErr = errors.New("now public") }) }
		}},
		{"watchdog lost while booting", limaTestConfig, func(r *rig) {
			r.native.afterBoot = func() { r.meter.set(func(s *Sample) { s.Watchdog = time.Time{} }) }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t, test.config)
			test.break_(r)
			err := r.host.Start(context.Background(), guest("zb-1"))
			r.host.work.Wait()
			if len(r.auth.registered) != 0 {
				t.Fatalf("registered %v", r.auth.registered)
			}
			// A refusal after the slot was taken leaves a finished guest behind.
			if err == nil {
				if o := r.observe(); !slices.ContainsFunc(o.Guests, func(g supervisor.GuestState) bool { return g.Name == "zb-1" && g.Done && !g.Ready }) {
					t.Fatalf("launch neither refused nor failed: %+v", o.Guests)
				}
			}
		})
	}
}

// Each patch is applied to the recorded configuration as `limactl list` would
// show it, where null stands for a setting it leaves out.
func TestLimaBaseAndCloneMustBeIsolated(t *testing.T) {
	for _, patch := range []string{
		`{"plain":null}`,
		`{"plain":false}`,
		`{"networkOpts":{"hostLoopback":null}}`,
		`{"networkOpts":{"hostLoopback":true}}`,
		`{"hostResolver":{"enabled":null}}`,
		`{"hostResolver":{"enabled":true}}`,
		`{"ssh":{"forwardAgent":null}}`,
		`{"ssh":{"forwardAgent":true}}`,
		`{"ssh":{"forwardX11":null}}`,
		`{"ssh":{"forwardX11":true}}`,
		`{"ssh":{"loadDotSSHPubKeys":null}}`,
		`{"ssh":{"loadDotSSHPubKeys":true}}`,
		`{"propagateProxyEnv":null}`,
		`{"propagateProxyEnv":true}`,
		`{"portForwards":[{"guestPort":1,"hostPort":2,"static":true}]}`,
		`{"blockDevices":["/dev/disk9"]}`,
		`{"copyToHost":[{"guest":"/etc/x","host":"/srv/x"}]}`,
		`{"mounts":[{}]}`,
		`{"networks":[{}]}`,
		`{"additionalDisks":[{}]}`,
	} {
		t.Run("base "+patch, func(t *testing.T) {
			r := newRig(t, limaTestConfig)
			if err := json.Unmarshal([]byte(patch), r.native.instances[base].Config); err != nil {
				t.Fatal(err)
			}
			r.host.Start(context.Background(), guest("zb-1"))
			r.host.work.Wait()
			if r.native.called(" clone ") != 0 || r.native.called(" start ") != 0 || len(r.auth.registered) != 0 {
				t.Fatalf("calls %v, registered %v", r.native.calls, r.auth.registered)
			}
		})
		t.Run("clone "+patch, func(t *testing.T) {
			r := newRig(t, limaTestConfig)
			r.native.drift = patch
			r.start()
			if r.native.called(" clone ") != 1 || r.native.called(" start ") != 0 || len(r.auth.registered) != 0 {
				t.Fatalf("calls %v, registered %v", r.native.calls, r.auth.registered)
			}
		})
	}
}

func plist(r *rig, name string) {
	dir := r.cfg.AutostartDirs[0]
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func TestOnlyFittingFreeSlotsAreUsed(t *testing.T) {
	r := newRig(t, unitConfig)
	for name, change := range map[string]func(*supervisor.Guest){
		"no overhead":     func(g *supervisor.Guest) { g.RAMMiB = 4096 },
		"too few CPUs":    func(g *supervisor.Guest) { g.CPUs = 1 },
		"unknown profile": func(g *supervisor.Guest) { g.Profile = "heavy" },
		"Apple guest":     func(g *supervisor.Guest) { g.MacOS = true },
		"foreign name":    func(g *supervisor.Guest) { g.Name = unit },
	} {
		g := guest("zb-1")
		change(&g)
		if err := r.host.Start(context.Background(), g); err == nil {
			t.Errorf("%s: started", name)
		}
	}
	r.start()
	for _, name := range []string{"zb-1", "zb-2"} {
		if err := r.host.Start(context.Background(), guest(name)); err == nil {
			t.Errorf("%s: took an occupied slot", name)
		}
	}
	if len(r.auth.registered) != 1 {
		t.Fatal(r.auth.registered)
	}
}

func TestStudioDrainWaitsForRegisteredListener(t *testing.T) {
	r := newRig(t, backends["systemd"])
	r.start()
	// Use a fake unit for process operations while applying Studio's policy.
	r.host.cfg.Tart = &Tart{}
	ctx := context.Background()
	checkHeld := func() {
		t.Helper()
		if err := r.host.Destroy(ctx, "zb-1"); err == nil {
			t.Fatal("released a guest before withdrawal was proven")
		}
		if len(r.auth.removed) != 0 || len(r.auth.withdrawn) != 0 || r.native.called(" stop ") != 0 {
			t.Fatal("drain removed a registration or stopped the guest")
		}
		if got := r.only(); got.Name != "zb-1" {
			t.Fatalf("guest disappeared from accounting: %+v", got)
		}
	}
	if busy, err := r.host.Withdraw(ctx, "zb-1"); busy || !errors.Is(err, supervisor.ErrPending) {
		t.Fatalf("idle registered runner must keep the drain pending: busy=%v err=%v", busy, err)
	}
	checkHeld()

	job := supervisor.Job{Repo: 10, Run: 100, ID: 9, Attempt: 1}
	r.assign(job)
	if busy, err := r.host.Withdraw(ctx, "zb-1"); !busy || err != nil {
		t.Fatalf("assignment racing the drain must be kept: busy=%v err=%v", busy, err)
	}
	checkHeld()
	if got := r.only(); got.Job == nil || *got.Job != job {
		t.Fatalf("racing assignment disappeared: %+v", got)
	}

	r.auth.set(func(a *fakeAuthority) { a.runners = map[string]*Runner{} })
	if busy, err := r.host.Withdraw(ctx, "zb-1"); busy || !errors.Is(err, supervisor.ErrPending) {
		t.Fatalf("missing registration while guest runs must keep the drain pending: busy=%v err=%v", busy, err)
	}
	checkHeld()
	r.exit()
	if busy, err := r.host.Withdraw(ctx, "zb-1"); busy || err != nil {
		t.Fatalf("exited guest without registration should be releasable: busy=%v err=%v", busy, err)
	}
	released(t, r)
}

func TestWithdrawNeedsProof(t *testing.T) {
	job := supervisor.Job{Repo: 10, Run: 100, ID: 9, Attempt: 1}
	excluded := func(change func(*Exclusion)) func(*rig) { return func(r *rig) { r.fence.change = change } }
	vanished := func(r *rig) { r.auth.runners = map[string]*Runner{} }
	for name, test := range map[string]struct {
		arrange  func(*rig)
		assigned bool
		unproven bool
	}{
		"idle":                        {arrange: func(*rig) {}},
		"registration already gone":   {arrange: vanished},
		"already running":             {arrange: func(r *rig) { r.assign(job) }, assigned: true},
		"job lands during exclusion":  {arrange: func(r *rig) { r.fence.after = func() { r.assign(job) } }, assigned: true},
		"removal refused":             {arrange: func(r *rig) { r.auth.removeErr = ErrBusy }, assigned: true},
		"job lands on removal":        {arrange: func(r *rig) { r.auth.assignOnRemove = &job }, assigned: true},
		"GitHub unreadable":           {arrange: func(r *rig) { r.auth.readErr = errors.New("outage") }, unproven: true},
		"GitHub answer stale":         {arrange: func(r *rig) { r.auth.age = fresh }, unproven: true},
		"GitHub answer undated":       {arrange: func(r *rig) { r.auth.undated = true }, unproven: true},
		"GitHub not reconciled":       {arrange: func(r *rig) { r.auth.unreconciled = true }, unproven: true},
		"GitHub read before fence":    {arrange: func(r *rig) { r.auth.age = time.Second }, unproven: true},
		"removal unconfirmed":         {arrange: func(r *rig) { r.auth.removeErr = errors.New("timeout") }, unproven: true},
		"removal had no effect":       {arrange: func(r *rig) { r.auth.ignoreRemove = true }, unproven: true},
		"fence unreachable":           {arrange: func(r *rig) { r.fence.err = errors.New("synthetic") }, unproven: true},
		"no evidence":                 {arrange: excluded(func(x *Exclusion) { *x = Exclusion{} }), unproven: true},
		"listener not excluded":       {arrange: excluded(func(x *Exclusion) { x.ListenerExcluded = false }), unproven: true},
		"worker not ruled out":        {arrange: excluded(func(x *Exclusion) { x.NoWorker = false }), unproven: true},
		"worker seen":                 {arrange: excluded(func(x *Exclusion) { x.NoWorker, x.Working = false, true }), assigned: true},
		"evidence for another slot":   {arrange: excluded(func(x *Exclusion) { x.Slot = "other" }), unproven: true},
		"evidence for another runner": {arrange: excluded(func(x *Exclusion) { x.Runner = "casa-zb-0" }), unproven: true},
		"stale evidence":              {arrange: excluded(func(x *Exclusion) { x.CheckedAt = x.CheckedAt.Add(-fresh) }), unproven: true},
		"vanished and no evidence": {arrange: func(r *rig) {
			vanished(r)
			r.fence.change = func(x *Exclusion) { x.NoWorker = false }
		}, unproven: true},
	} {
		for backend, config := range backends {
			t.Run(backend+"/"+name, func(t *testing.T) {
				r := newRig(t, config)
				r.start()
				test.arrange(r) // nothing runs in the background now
				assigned, err := r.host.Withdraw(context.Background(), "zb-1")
				if assigned != test.assigned || (err != nil) != test.unproven {
					t.Fatalf("assigned %v, %v", assigned, err)
				}
				if errors.Is(err, supervisor.ErrPending) {
					t.Fatal("missing evidence reported as progress", err)
				}
				if !test.assigned && !test.unproven {
					if r.fence.restored != 0 {
						t.Fatal("gave back a removed listener")
					}
					return
				}
				// A job gets its listener back. Anything unknown never does, and
				// nothing is stopped or released either way.
				if test.assigned && len(r.fence.excluded) != 0 {
					t.Fatalf("job left without its listener: %v", r.fence.excluded)
				}
				if test.unproven && r.fence.restored != 0 {
					t.Fatal("reopened a draining listener on an unknown outcome")
				}
				if err := r.destroy(); err == nil || r.native.called(" stop ")+r.native.called("delete") != 0 {
					t.Fatalf("stopped an unproven listener: %v, %v", err, r.native.calls)
				}
			})
		}
	}
}

// After the listener was excluded, an unknown outcome keeps it that way. Only a
// job positively its own gives it back, whichever call sees the job first.
func TestUnknownOutcomeKeepsTheListenerExcluded(t *testing.T) {
	job := supervisor.Job{Repo: 10, Run: 100, ID: 9, Attempt: 1}
	for name, config := range backends {
		unknown := func(t *testing.T) *rig {
			t.Helper()
			r := newRig(t, config)
			r.start()
			r.fence.after = func() { r.auth.set(func(a *fakeAuthority) { a.readErr = errors.New("outage") }) }
			if assigned, err := r.host.Withdraw(context.Background(), "zb-1"); assigned || err == nil {
				t.Fatal(assigned, err)
			}
			r.fence.after = nil
			r.restart()
			if g := r.only(); g.Ready || g.Done {
				t.Fatalf("unknown guest %+v", g)
			}
			if r.fence.restored != 0 || len(r.fence.excluded) != 1 {
				t.Fatal("an unknown outcome reopened the listener")
			}
			r.auth.set(func(a *fakeAuthority) { a.readErr = nil })
			return r
		}
		t.Run(name+" job observed", func(t *testing.T) {
			r := unknown(t)
			r.assign(job)
			r.fence.restoreErr = errors.New("synthetic")
			r.only() // a failed restore is tried again
			r.fence.restoreErr = nil
			if g := r.only(); g.Job == nil || g.Done {
				t.Fatalf("accepted job %+v", g)
			}
			r.only()
			if r.fence.restored != 2 || len(r.fence.excluded) != 0 {
				t.Fatalf("restored %d times, excluded %v", r.fence.restored, r.fence.excluded)
			}
		})
		t.Run(name+" finished job", func(t *testing.T) {
			r := unknown(t)
			r.auth.set(func(a *fakeAuthority) { a.runners[r.cfg.Host+"-zb-1"] = &Runner{Job: &job} })
			if g := r.only(); g.Job == nil || !g.Done {
				t.Fatalf("finished job %+v", g)
			}
			if assigned, err := r.host.Withdraw(context.Background(), "zb-1"); assigned || err != nil {
				t.Fatal(assigned, err)
			}
			released(t, r)
		})
		t.Run(name+" reconciled idle", func(t *testing.T) {
			r := unknown(t)
			if assigned, err := r.host.Withdraw(context.Background(), "zb-1"); assigned || err != nil {
				t.Fatal(assigned, err)
			}
			released(t, r)
			if r.fence.restored != 0 {
				t.Fatal("reopened an idle listener")
			}
		})
	}
}

// A missing registration ends neither a live VM nor a live container.
func TestMissingRegistrationIsNotAnExit(t *testing.T) {
	for name, config := range backends {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, config)
			r.start()
			r.auth.set(func(a *fakeAuthority) { a.runners = map[string]*Runner{} })
			if g := r.only(); g.Done || g.Ready {
				t.Fatalf("guest %+v", g)
			}
		})
	}
}

func TestWithdrawDuringLaunchPreventsRegistration(t *testing.T) {
	r := newRig(t, limaTestConfig)
	r.native.hold, r.native.held, r.native.release = " start "+lane, make(chan struct{}), make(chan struct{})
	if err := r.host.Start(context.Background(), guest("zb-1")); err != nil {
		t.Fatal(err)
	}
	<-r.native.held
	if g := r.only(); g.Done || g.Ready {
		t.Fatalf("launching guest %+v", g)
	}
	if assigned, err := r.host.Withdraw(context.Background(), "zb-1"); assigned || !errors.Is(err, supervisor.ErrPending) {
		t.Fatal("withdrew a guest that was still launching", err)
	}
	if err := r.host.Destroy(context.Background(), "zb-1"); err == nil {
		t.Fatal("destroyed a guest that was still launching")
	}
	close(r.native.release)
	r.host.work.Wait()
	if len(r.auth.registered) != 0 {
		t.Fatal("registered after withdrawal")
	}
	if g := r.only(); !g.Done {
		t.Fatalf("abandoned launch %+v", g)
	}
}

// withdrawn is a launched guest whose idle listener was proven removed.
func withdrawn(t *testing.T, config func(string) Config) *rig {
	t.Helper()
	r := newRig(t, config)
	r.start()
	if assigned, err := r.host.Withdraw(context.Background(), "zb-1"); assigned || err != nil {
		t.Fatal(assigned, err)
	}
	return r
}

// retained requires that repeated calls keep the guest listed. pending says
// whether they report it as ordinary progress.
func retained(t *testing.T, r *rig, pending bool) {
	t.Helper()
	var err error
	for range 3 {
		if err = r.destroy(); err == nil {
			t.Fatal("reported gone")
		}
	}
	if errors.Is(err, supervisor.ErrPending) != pending {
		t.Fatalf("pending %v: %v", pending, err)
	}
	if g := r.only(); g.Name != "zb-1" {
		t.Fatalf("dropped from inventory: %+v", g)
	}
}

// released requires the slot to empty within the calls a clean shutdown takes.
func released(t *testing.T, r *rig) {
	t.Helper()
	var err error
	for range 3 {
		if err = r.destroy(); err == nil {
			if o := r.observe(); len(o.Guests) != 0 {
				t.Fatal(o.Guests)
			}
			return
		}
		if !errors.Is(err, supervisor.ErrPending) {
			break
		}
	}
	t.Fatal("not released", err)
}

func TestMemoryReturnNeedsAFreshExplicitZero(t *testing.T) {
	for name, test := range map[string]struct {
		change  func(*rig) func(*Sample)
		pending bool
	}{
		"slot omitted": {change: func(*rig) func(*Sample) {
			return func(s *Sample) { s.ResidentMiB = nil }
		}},
		"only other slots": {change: func(*rig) func(*Sample) {
			return func(s *Sample) { s.ResidentMiB = map[string]int{"other.service": 0} }
		}},
		"stale": {change: func(*rig) func(*Sample) {
			return func(s *Sample) { s.At = s.At.Add(-fresh) }
		}},
		// Recent enough to pass as current, but taken while the guest still ran.
		"taken before shutdown": {change: func(r *rig) func(*Sample) {
			before := r.now()
			return func(s *Sample) {
				if s.At.Sub(before) < fresh {
					s.At = before
				} else {
					s.At = s.At.Add(-fresh)
				}
			}
		}},
		"memory still held": {change: func(*rig) func(*Sample) {
			return func(s *Sample) { s.ResidentMiB = map[string]int{unit: 512} }
		}, pending: true},
		"unknown": {change: func(*rig) func(*Sample) {
			return func(s *Sample) { s.ResidentMiB = map[string]int{unit: -1} }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := withdrawn(t, unitConfig)
			r.meter.set(test.change(r))
			for range 5 {
				if err := r.destroy(); err == nil {
					t.Fatal("released without proof")
				}
			}
			if name != "taken before shutdown" {
				retained(t, r, test.pending)
			}
			if r.credential() == "" {
				t.Fatal("cleaned up without proof")
			}
			r.meter.set(nil)
			released(t, r)
		})
	}

	t.Run("omitted is unattributed", func(t *testing.T) {
		r := withdrawn(t, unitConfig)
		r.meter.set(func(s *Sample) { s.ResidentMiB = nil })
		r.exit()
		if g := r.only(); g.ResidentMiB != -1 {
			t.Fatalf("assumed memory back: %+v", g)
		}
	})
}

// An exited unit or VM still needs GitHub's answer before its slot empties.
func TestExitedGuestStillNeedsGitHub(t *testing.T) {
	job := supervisor.Job{Repo: 10, Run: 100, ID: 9, Attempt: 1}
	for name, change := range map[string]func(*fakeAuthority){
		"outage":         func(a *fakeAuthority) { a.readErr = errors.New("outage") },
		"stale":          func(a *fakeAuthority) { a.age = fresh },
		"not reconciled": func(a *fakeAuthority) { a.unreconciled = true },
		"job shown":      func(a *fakeAuthority) { a.runners["casa-zb-1"] = &Runner{Busy: true, Job: &job} },
	} {
		t.Run(name, func(t *testing.T) {
			r := withdrawn(t, unitConfig)
			r.exit()
			r.auth.set(change)
			retained(t, r, false)
			r.auth.set(func(a *fakeAuthority) {
				a.readErr, a.age, a.unreconciled, a.runners = nil, 0, false, map[string]*Runner{}
			})
			released(t, r)
		})
	}
}

func TestShutdownIsRetainedUntilProven(t *testing.T) {
	ctx := context.Background()
	job := supervisor.Job{Repo: 10, Run: 100, ID: 9, Attempt: 1}
	for name, config := range backends {
		t.Run(name+" clean", func(t *testing.T) {
			r := withdrawn(t, config)
			if err := r.destroy(); !errors.Is(err, supervisor.ErrPending) {
				t.Fatal("shutdown not reported as progress", err)
			}
			released(t, r)
		})
		t.Run(name+" restart during shutdown", func(t *testing.T) {
			r := withdrawn(t, config)
			if err := r.destroy(); err == nil {
				t.Fatal("stop is not immediate")
			}
			r.restart()
			released(t, r)
		})
		t.Run(name+" job surfaces after removal", func(t *testing.T) {
			r := withdrawn(t, config)
			r.assign(job)
			retained(t, r, false)
			if r.native.called(" stop ") != 0 || r.fence.restored != 1 || len(r.fence.excluded) != 0 {
				t.Fatal("did not give the listener back", r.native.calls)
			}
			if assigned, err := r.host.Withdraw(ctx, "zb-1"); !assigned || err != nil {
				t.Fatal(assigned, err)
			}
			if g := r.only(); g.Done || g.Job == nil {
				t.Fatalf("running %+v", g)
			}
		})
		// The job was never accepted: the listener was excluded before the stop.
		// Reopening it now could start it on a guest that is shutting down.
		t.Run(name+" job surfaces after the stop was asked", func(t *testing.T) {
			r := withdrawn(t, config)
			r.native.stuck = true
			if err := r.destroy(); err == nil {
				t.Fatal("stop is not immediate")
			}
			r.restart()
			r.assign(job)
			retained(t, r, false)
			r.only()
			if r.fence.restored != 0 || len(r.fence.excluded) != 1 {
				t.Fatal("reopened a listener on a stopping guest")
			}
			if err := r.destroy(); err == nil || !strings.Contains(err.Error(), "operator must check") {
				t.Fatal(err)
			}
		})
		t.Run(name+" worker appears before the stop", func(t *testing.T) {
			r := withdrawn(t, config)
			r.fence.change = func(x *Exclusion) { x.NoWorker, x.Working = false, true }
			retained(t, r, false)
			if r.native.called(" stop ") != 0 || r.fence.restored == 0 || len(r.fence.excluded) != 0 {
				t.Fatal("a real worker lost its listener or guest", r.native.calls)
			}
		})
		t.Run(name+" evidence lost before the stop", func(t *testing.T) {
			r := withdrawn(t, config)
			r.fence.change = func(x *Exclusion) { *x = Exclusion{} }
			retained(t, r, false)
			if r.native.called(" stop ") != 0 || r.fence.restored != 0 || len(r.fence.excluded) != 1 {
				t.Fatal("stopped or reopened without evidence", r.native.calls)
			}
		})
	}
	t.Run("unnamed job surfaces after removal", func(t *testing.T) {
		r := withdrawn(t, unitConfig)
		r.auth.set(func(a *fakeAuthority) { a.runners["casa-zb-1"] = &Runner{Busy: true} })
		retained(t, r, false)
		if g := r.only(); g.Done || r.native.called(" stop ") != 0 {
			t.Fatalf("stopped a running job: %+v", g)
		}
		// It finishes without ever being named, and the slot still empties.
		r.auth.set(func(a *fakeAuthority) { a.runners = map[string]*Runner{} })
		released(t, r)
	})
	t.Run("unit leaves processes", func(t *testing.T) {
		r := withdrawn(t, unitConfig)
		r.native.stuck = true
		retained(t, r, true)
		if r.credential() == "" {
			t.Fatal("cleaned up a running unit")
		}
		r.native.set(func(f *fakeNative) { f.units[unit]["ControlGroup"] = "" })
		released(t, r)
		// The unit stays failed, with its start rate limit: clearing that is not
		// among the host's rights. It can be started again as it is.
		if r.native.called("reset-failed") != 0 || r.native.units[unit]["ActiveState"] != "failed" {
			t.Fatal(r.native.calls)
		}
		if err := r.host.Start(ctx, guest("zb-2")); err != nil {
			t.Fatal(err)
		}
		r.host.work.Wait()
		if r.native.called(" start --no-block "+unit) != 2 {
			t.Fatal(r.native.calls)
		}
	})
	t.Run("VM will not stop", func(t *testing.T) {
		r := withdrawn(t, limaTestConfig)
		r.native.stuck = true
		retained(t, r, true)
		if r.native.called("delete") != 0 {
			t.Fatal(r.native.calls)
		}
	})
	t.Run("broken VM", func(t *testing.T) {
		r := withdrawn(t, limaTestConfig)
		r.native.instances[lane].Status = "Broken"
		retained(t, r, false)
		if r.native.called(" stop ")+r.native.called("delete") != 0 {
			t.Fatal(r.native.calls)
		}
		if err := r.destroy(); err == nil || !strings.Contains(err.Error(), "operator must inspect") {
			t.Fatal(err)
		}
	})
	t.Run("deletion fails", func(t *testing.T) {
		r := withdrawn(t, limaTestConfig)
		r.native.fail["delete"] = errors.New("synthetic")
		retained(t, r, false)
	})
}

func TestRestartKeepsSlotsAndReportsLeftovers(t *testing.T) {
	ctx := context.Background()
	for name, config := range backends {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, config)
			r.start()
			job := supervisor.Job{Repo: 10, Run: 100, ID: 9, Attempt: 1}
			r.assign(job)
			if g := r.only(); g.Job == nil || *g.Job != job || g.Done || !g.Ready {
				t.Fatalf("running %+v", g)
			}
			r.restart()
			r.auth.set(func(a *fakeAuthority) { a.readErr = errors.New("outage") })
			if g := r.only(); g.Name != "zb-1" || g.Job == nil || *g.Job != job || g.Ready || g.Done {
				t.Fatalf("after restart %+v", g)
			}
		})
	}

	t.Run("orphan", func(t *testing.T) {
		r := newRig(t, unitConfig)
		r.native.units[unit]["ActiveState"] = "active"
		if g := r.only(); g.Name != unit || g.ResidentMiB != -1 {
			t.Fatalf("orphan %+v", g)
		}
		// It might be the guest asked about, so nothing is confirmed.
		if _, err := r.host.Withdraw(ctx, "zb-1"); err == nil {
			t.Fatal("ruled out an unexplained unit")
		}
		if err := r.host.Destroy(ctx, "zb-1"); err == nil {
			t.Fatal("ruled out an unexplained unit")
		}
		if r.native.called(" stop ") != 0 {
			t.Fatal("touched an unmanaged guest")
		}
		r.native.set(func(f *fakeNative) { f.units[unit]["ActiveState"] = "inactive" })
		if _, err := r.host.Withdraw(ctx, "zb-1"); err != nil {
			t.Fatal(err)
		}
		if err := r.host.Destroy(ctx, "zb-1"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("interrupted launch", func(t *testing.T) {
		r := newRig(t, limaTestConfig)
		r.native.fail["sudo dd"] = errors.New("synthetic")
		r.start()
		r.restart()
		if g := r.only(); !g.Done {
			t.Fatalf("interrupted %+v", g)
		}
		r.auth.set(func(a *fakeAuthority) { a.runners["studio-zb-1"] = &Runner{Registered: true} })
		if _, err := r.host.Withdraw(ctx, "zb-1"); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(r.auth.removed, []string{"studio-zb-1"}) {
			t.Fatal("registration left behind", r.auth.removed)
		}
	})

	t.Run("slot removed from config", func(t *testing.T) {
		r := newRig(t, unitConfig)
		r.start()
		if err := r.host.Close(); err != nil {
			t.Fatal(err)
		}
		cfg := r.cfg
		cfg.Slots = []Slot{{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Unit: "other.service"}}
		if _, err := Open(cfg, r.path, r.auth, r.meter, r.fence, r.native.run); err == nil {
			t.Fatal("forgot an occupied slot")
		}
	})
}

func TestExecRunsWithoutAShell(t *testing.T) {
	out, err := Exec(context.Background(), []byte("$(false); input"), "/bin/cat")
	if err != nil || string(out) != "$(false); input" {
		t.Fatal(string(out), err)
	}
	if out, err = Exec(context.Background(), nil, "/bin/echo", "a;b", "$HOME"); err != nil || string(out) != "a;b $HOME\n" {
		t.Fatal(string(out), err)
	}
	if _, err = Exec(context.Background(), []byte(secret), "/bin/cat", "/does/not/exist"); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal(err)
	}
	// A program may echo its input on standard error before it fails.
	if _, err = Exec(context.Background(), []byte(secret), "/bin/sh", "-c", "cat >&2; exit 3"); err == nil ||
		!strings.Contains(err.Error(), "exit status 3") || strings.Contains(err.Error(), secret) {
		t.Fatal(err)
	}
	// The arguments also name the word, so only standard error can end with it.
	if _, err = Exec(context.Background(), nil, "/bin/sh", "-c", "echo diagnostic >&2; exit 3"); err == nil ||
		!strings.HasSuffix(err.Error(), "exit status 3: diagnostic") {
		t.Fatal(err)
	}
}
