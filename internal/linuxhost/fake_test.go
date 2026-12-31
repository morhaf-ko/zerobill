package linuxhost

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	unit     = "zerobill-slot1.service"
	lane     = "lane1"
	base     = "zerobill-base"
	secret   = "synthetic-jit-config"
	systemct = "/usr/bin/systemctl"
	limactl  = "/opt/lima/bin/limactl"
)

// fakeNative stands in for systemd and Lima. It records every command and
// never runs one.
type fakeNative struct {
	mu        sync.Mutex
	units     map[string]map[string]string
	instances map[string]*instance
	calls     []string
	stdin     map[string]string

	fail      map[string]error // by a fragment of the command
	stuck     bool             // stopping leaves processes or the VM behind
	hold      string           // commands containing this wait for release
	release   chan struct{}
	held      chan struct{}
	afterBoot func()
	mismatch  bool   // clones ignore the requested size
	drift     string // a configuration patch that only clones get
}

// idleUnit wants the root mount, as systemd adds to a unit with mount settings.
func idleUnit() map[string]string {
	return map[string]string{"LoadState": "loaded", "ActiveState": "inactive", "UnitFileState": "static", "Restart": "no",
		"Wants": "-.mount", "NeedDaemonReload": "no", "SendSIGKILL": "no", "MemoryMax": "4294967296", "MemoryHigh": "infinity",
		"Slice": "-.slice", "CPUQuotaPerSecUSec": "2s"}
}

// recordedBase is one line of `limactl list --format=json` from limactl 2.3.2,
// cut to the settings that matter here and sized like a slot.
//
//go:embed testdata/lima-base.json
var recordedBase []byte

func baseInstance() *instance {
	var i instance
	if err := json.Unmarshal(recordedBase, &i); err != nil {
		panic(err)
	}
	return &i
}

func (f *fakeNative) run(_ context.Context, stdin []byte, path string, args ...string) ([]byte, error) {
	call := path + " " + strings.Join(args, " ")
	f.mu.Lock()
	hold, release, held := f.hold, f.release, f.held
	f.mu.Unlock()
	if hold != "" && strings.Contains(call, hold) {
		held <- struct{}{}
		<-release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	if stdin != nil {
		f.stdin[call] = string(stdin)
	}
	for fragment, err := range f.fail {
		if strings.Contains(call, fragment) {
			return nil, err
		}
	}
	switch path {
	case systemct:
		return f.systemctl(args)
	case limactl:
		return f.lima(args)
	}
	return nil, fmt.Errorf("unexpected program %s", path)
}

func (f *fakeNative) systemctl(args []string) ([]byte, error) {
	// Both managers share one map: their unit names here never collide.
	if args[0] == "--user" {
		args = args[1:]
	}
	switch args[0] {
	case "show":
		var blocks []string
		names := args[2:]
		if names[0] == "--" {
			names = names[1:]
		} else if i := slices.IndexFunc(names, func(n string) bool { return n[0] == '-' }); i >= 0 {
			return nil, fmt.Errorf("systemctl: invalid option -- '%c'", names[i][1])
		}
		for _, name := range names {
			p := f.units[name]
			if p == nil {
				p = map[string]string{"LoadState": "not-found", "ActiveState": "inactive"}
			}
			block := "Id=" + name + "\n"
			for _, key := range slices.Sorted(maps.Keys(p)) {
				if p[key] != "" {
					block += key + "=" + p[key] + "\n"
				}
			}
			blocks = append(blocks, block)
		}
		return []byte(strings.Join(blocks, "\n")), nil
	case "start":
		name := args[len(args)-1]
		p := f.units[name]
		p["ActiveState"], p["ControlGroup"] = "active", "/user.slice/"+name
	case "stop":
		p := f.units[args[len(args)-1]]
		if f.stuck {
			p["ActiveState"] = "failed"
		} else {
			p["ActiveState"], p["ControlGroup"] = "inactive", ""
		}
	default:
		return nil, fmt.Errorf("unexpected systemctl %v", args)
	}
	return nil, nil
}

func (f *fakeNative) lima(args []string) ([]byte, error) {
	if args[0] != "--tty=false" {
		return nil, errors.New("limactl must not prompt")
	}
	last := args[len(args)-1]
	switch args[1] {
	case "list":
		var out []byte
		for _, name := range slices.Sorted(maps.Keys(f.instances)) {
			raw, err := json.Marshal(f.instances[name])
			if err != nil {
				return nil, err
			}
			out = append(append(out, raw...), '\n')
		}
		return out, nil
	case "clone":
		var clone instance // copied, so drift leaves the base as it was
		raw, err := json.Marshal(f.instances[args[len(args)-2]])
		if err == nil {
			err = json.Unmarshal(raw, &clone)
		}
		if err == nil && f.drift != "" {
			err = json.Unmarshal([]byte(f.drift), clone.Config)
		}
		if err != nil {
			return nil, err
		}
		clone.Name = last
		if f.mismatch {
			clone.CPUs++
		}
		f.instances[last] = &clone
	case "start":
		f.instances[last].Status, f.instances[last].HostAgentPID, f.instances[last].DriverPID = "Running", 42, 42
		if f.afterBoot != nil {
			f.afterBoot()
		}
	case "stop":
		if !f.stuck {
			f.instances[last].Status, f.instances[last].HostAgentPID, f.instances[last].DriverPID = "Stopped", 0, 0
		}
	case "delete":
		delete(f.instances, last)
	case "shell":
	default:
		return nil, fmt.Errorf("unexpected limactl %v", args)
	}
	return nil, nil
}

func (f *fakeNative) set(change func(*fakeNative)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeNative) called(fragment string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if strings.Contains(call, fragment) {
			n++
		}
	}
	return n
}

// fakeAuthority stands in for GitHub behind the trusted local registrar.
type fakeAuthority struct {
	mu                sync.Mutex
	scopes            map[int64]Scope // by repository
	runners           map[string]*Runner
	registered        []string
	removed           []string
	now               func() time.Time
	scopeErr, readErr error
	removeErr         error
	assignOnRemove    *supervisor.Job // a job that lands as the listener goes
	ignoreRemove      bool
	onRegister        func()
	reading           func(context.Context, int64) error // one Runner read
	age               time.Duration                      // how old its runner answers are
	undated           bool
	unreconciled      bool // it cannot say there is no job
	withdrawn         []string
}

func (a *fakeAuthority) Scope(_ context.Context, _, repo int64) (Scope, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.scopes[repo]
	if !ok {
		return Scope{}, errors.New("unknown repository")
	}
	if s.CheckedAt.IsZero() {
		s.CheckedAt = a.now()
	}
	return s, a.scopeErr
}

func (a *fakeAuthority) Register(_ context.Context, _, _ int64, name, _ string) ([]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.registered = append(a.registered, name)
	a.runners[name] = &Runner{Registered: true, Online: true}
	if a.onRegister != nil {
		a.onRegister()
	}
	return []byte(secret), nil
}

func (a *fakeAuthority) Runner(ctx context.Context, owner, _ int64, name string) (Runner, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reading != nil {
		if err := a.reading(ctx, owner); err != nil {
			return Runner{}, err
		}
	}
	var out Runner
	if r := a.runners[name]; r != nil {
		out = *r
	}
	out.CheckedAt, out.Idle = a.now().Add(-a.age), !out.Busy && !a.unreconciled
	if a.undated {
		out.CheckedAt = time.Time{}
	}
	return out, a.readErr
}

func (a *fakeAuthority) Remove(_ context.Context, _, _ int64, name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.removeErr != nil {
		return a.removeErr
	}
	a.removed = append(a.removed, name)
	switch {
	case a.ignoreRemove:
	case a.assignOnRemove != nil:
		a.runners[name] = &Runner{Busy: true, Job: a.assignOnRemove}
	default:
		delete(a.runners, name)
	}
	return nil
}

func (a *fakeAuthority) set(change func(*fakeAuthority)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	change(a)
}

// Withdraw confirms only the removal of a registration that is there. No host
// without Config.Withdrawal may call it.
func (a *fakeAuthority) Withdraw(_ context.Context, _, _ int64, name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.withdrawn = append(a.withdrawn, name)
	if a.runners[name] == nil {
		return errors.New("runner not found")
	}
	delete(a.runners, name)
	return nil
}

// fakeFence stands in for the host-side control that can cut a listener off.
type fakeFence struct {
	mu              sync.Mutex
	now             func() time.Time
	change          func(*Exclusion)
	err, restoreErr error
	after           func() // runs once the listener is excluded
	excluded        map[string]bool
	restored        int
}

func (f *fakeFence) Exclude(_ context.Context, slot, runner string) (Exclusion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x := Exclusion{Slot: slot, Runner: runner, CheckedAt: f.now(), ListenerExcluded: true, NoWorker: true}
	if f.change != nil {
		f.change(&x)
	}
	// Like a real one, it changes nothing unless no worker is active.
	if x.ListenerExcluded && x.NoWorker {
		f.excluded[runner] = true
	}
	if f.after != nil {
		f.after()
	}
	return x, f.err
}

func (f *fakeFence) Restore(_ context.Context, _, runner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restored++
	if f.restoreErr == nil {
		delete(f.excluded, runner)
	}
	return f.restoreErr
}

type fakeMeter struct {
	mu     sync.Mutex
	sample Sample
	now    func() time.Time
	change func(*Sample)
	err    error
}

func (m *fakeMeter) Sample(context.Context) (Sample, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sample
	s.At, s.Watchdog = m.now(), m.now()
	if m.change != nil {
		m.change(&s)
	}
	return s, m.err
}

func (m *fakeMeter) set(change func(*Sample)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.change = change
}

type rig struct {
	t      *testing.T
	cfg    Config
	path   string
	host   *Host
	native *fakeNative
	auth   *fakeAuthority
	meter  *fakeMeter
	fence  *fakeFence
	mu     sync.Mutex
	clock  time.Time
}

func (r *rig) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clock
}

func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = r.clock.Add(d)
}

func unitConfig(dir string) Config {
	return Config{Enabled: true, Host: "casa", Repos: map[int64][]int64{1: {10}},
		Slots:     []Slot{{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Unit: unit}},
		Systemctl: systemct, CredentialDir: filepath.Join(dir, "credentials")}
}

func limaTestConfig(dir string) Config {
	return Config{Enabled: true, Host: "studio", Repos: map[int64][]int64{1: {10}},
		Slots:   []Slot{{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Instance: lane}},
		Limactl: limactl, LimaBase: base, AutostartDirs: []string{filepath.Join(dir, "LaunchAgents")}}
}

var backends = map[string]func(string) Config{"systemd": unitConfig, "lima": limaTestConfig}

func newRig(t *testing.T, config func(string) Config, change ...func(*Config)) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{t: t, cfg: config(dir), path: filepath.Join(dir, "slots.json"), clock: time.Unix(1_000_000, 0)}
	for _, c := range change {
		c(&r.cfg)
	}
	r.native = &fakeNative{units: map[string]map[string]string{unit: idleUnit()},
		instances: map[string]*instance{base: baseInstance()}, stdin: map[string]string{}, fail: map[string]error{}}
	r.auth = &fakeAuthority{scopes: map[int64]Scope{10: {Owner: 1, Private: true, Trusted: true}},
		runners: map[string]*Runner{}, now: r.now}
	r.meter = &fakeMeter{now: r.now, sample: Sample{Boot: "boot-1", AvailableMiB: 17408, CPUs: 6, ServiceLatency: time.Millisecond,
		ResidentMiB: map[string]int{unit: 0, lane: 0}}}
	r.fence = &fakeFence{now: r.now, excluded: map[string]bool{}}
	if err := Init(r.path); err != nil {
		t.Fatal(err)
	}
	r.open()
	// No test may reach a forced or shell-interpreted cleanup.
	t.Cleanup(func() {
		if !r.cfg.Withdrawal && len(r.auth.withdrawn) != 0 {
			t.Errorf("a fenced host asked for withdrawals %v", r.auth.withdrawn)
		}
		for _, forbidden := range []string{"--force", " -f ", "kill", " sh ", "bash", "factory-reset", "prune", "reset-failed"} {
			if r.native.called(forbidden) != 0 {
				t.Errorf("a command used %q: %v", forbidden, r.native.calls)
			}
		}
		if r.native.called(secret) != 0 {
			t.Error("the registration appeared in an argument list")
		}
	})
	return r
}

func (r *rig) open() {
	r.t.Helper()
	fence := Fence(r.fence)
	if r.cfg.Withdrawal {
		fence = nil
	}
	h, err := Open(r.cfg, r.path, r.auth, r.meter, fence, r.native.run)
	if err != nil {
		r.t.Fatal(err)
	}
	h.now = r.now
	r.host = h
	r.t.Cleanup(func() { h.Close() })
}

func (r *rig) restart() {
	r.t.Helper()
	if err := r.host.Close(); err != nil {
		r.t.Fatal(err)
	}
	r.open()
}

func guest(name string) supervisor.Guest {
	return supervisor.Guest{Name: name, Owner: 1, Profile: "linux", Want: supervisor.Job{Repo: 10, Run: 100, ID: 1, Attempt: 1},
		RAMMiB: 4352, CPUs: 2}
}

// start launches one guest and waits for the background work.
func (r *rig) start() {
	r.t.Helper()
	if err := r.host.Start(context.Background(), guest("zb-1")); err != nil {
		r.t.Fatal(err)
	}
	r.host.work.Wait()
}

func (r *rig) observe() supervisor.Observation {
	r.t.Helper()
	o, err := r.host.Observe(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return o
}

func (r *rig) only() supervisor.GuestState {
	r.t.Helper()
	o := r.observe()
	if len(o.Guests) != 1 {
		r.t.Fatalf("guests %+v, want one", o.Guests)
	}
	return o.Guests[0]
}

func (r *rig) assign(job supervisor.Job) {
	r.auth.set(func(a *fakeAuthority) {
		a.runners[r.cfg.Host+"-zb-1"] = &Runner{Registered: true, Online: true, Busy: true, Job: &job}
	})
}

// exit is the unit or VM ending by itself, as after its one job.
func (r *rig) exit() {
	r.native.set(func(f *fakeNative) {
		if i := f.instances[lane]; i != nil {
			i.Status, i.HostAgentPID, i.DriverPID = "Stopped", 0, 0
			return
		}
		f.units[unit]["ActiveState"], f.units[unit]["ControlGroup"] = "inactive", ""
	})
}

// destroy asks once, as a later tick would, and waits for background work.
func (r *rig) destroy() error {
	r.advance(5 * time.Second)
	err := r.host.Destroy(context.Background(), "zb-1")
	r.host.work.Wait()
	return err
}

func (r *rig) credential() string {
	raw, err := os.ReadFile(filepath.Join(r.cfg.CredentialDir, unit+".jit"))
	if err != nil {
		return ""
	}
	return string(raw)
}
