package hostagent

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/control"
	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	unit  = "zerobill-slot1.service"
	group = "/ci.slice/" + unit
	pace  = 20 * time.Millisecond
)

// machine fakes everything below the meter and the Linux adapter: systemd,
// procfs, GitHub, the listener fence and the protected service.
type machine struct {
	mu                 sync.Mutex
	offset             time.Duration // of the meter's clock, to build history
	active, held       bool          // the unit runs; its control group has memory
	registered, proven bool          // on GitHub; the fence can exclude
	commands           []string
	ticks, probes      int
	unitMiB            int // the unit's MemoryMax, the slot's memory
	// scope and probe, when set, answer those calls instead.
	scope, probe func(context.Context) error
}

func (m *machine) set(change func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change()
}

func (m *machine) is(check func() bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return check()
}

func (m *machine) now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Now().Add(m.offset)
}

func (m *machine) run(_ context.Context, _ []byte, _ string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if args[0] != "show" {
		m.commands = append(m.commands, args[0])
	}
	switch args[0] {
	case "start":
		m.active, m.held = true, true
	case "stop":
		m.active = false // its memory returns only when the test says so
	case "show":
		state, cg := "inactive", ""
		if m.active {
			state = "active"
		}
		if m.held {
			cg = group
		}
		return []byte("Id=" + unit + "\nLoadState=loaded\nActiveState=" + state + "\nControlGroup=" + cg +
			"\nInvocationID=run-1\nUnitFileState=static\nRestart=no\nNeedDaemonReload=no\nSendSIGKILL=no\n" +
			"Slice=-.slice\nMemoryHigh=infinity\nMemoryMax=" + strconv.Itoa(m.unitMiB<<20) + "\nCPUQuotaPerSecUSec=2s\n"), nil
	}
	return nil, nil
}

func (m *machine) read(path string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	files := map[string]string{
		"/proc/sys/kernel/random/boot_id": "boot-1\n",
		"/proc/meminfo":                   "MemTotal: 33554432 kB\nMemAvailable: 17825792 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n",
		"/proc/pressure/memory":           "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
		"/proc/pressure/io":               "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
	}
	if m.held {
		dir := "/sys/fs/cgroup" + group
		files[dir+"/memory.current"] = "1073741824"
		files[dir+"/memory.stat"] = "anon 536870912\nshmem 0\nslab_unreclaimable 0\nkernel_stack 0\npagetables 0\n"
		files[dir+"/cpu.stat"] = "usage_usec 0\n"
	}
	if path == "/proc/stat" {
		m.ticks += 1000
		return []byte("cpu  0 0 0 " + strconv.Itoa(m.ticks) + " 0 0 0 0\n" + strings.Repeat("cpu0 0\n", 6)), nil
	}
	out, ok := files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return []byte(out), nil
}

func (m *machine) service(ctx context.Context) error {
	m.mu.Lock()
	m.probes++
	probe := m.probe
	m.mu.Unlock()
	if probe != nil {
		return probe(ctx)
	}
	time.Sleep(time.Millisecond)
	return nil
}

func (m *machine) Scope(ctx context.Context, _, _ int64) (linuxhost.Scope, error) {
	m.mu.Lock()
	scope := m.scope
	m.mu.Unlock()
	if scope != nil {
		if err := scope(ctx); err != nil {
			return linuxhost.Scope{}, err
		}
	}
	return linuxhost.Scope{Owner: 1, Private: true, Trusted: true, CheckedAt: time.Now()}, nil
}

func (m *machine) Register(context.Context, int64, int64, string, string) ([]byte, error) {
	m.set(func() { m.registered = true })
	return []byte("synthetic-jit-config"), nil
}

func (m *machine) Runner(context.Context, int64, int64, string) (linuxhost.Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return linuxhost.Runner{CheckedAt: time.Now(), Registered: m.registered, Online: m.registered, Idle: true}, nil
}

func (m *machine) Remove(context.Context, int64, int64, string) error {
	m.set(func() { m.registered = false })
	return nil
}

func (m *machine) Exclude(_ context.Context, slot, runner string) (linuxhost.Exclusion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return linuxhost.Exclusion{Slot: slot, Runner: runner, CheckedAt: time.Now(), ListenerExcluded: m.proven, NoWorker: m.proven}, nil
}

func (m *machine) Restore(context.Context, string, string) error { return nil }

// identity is a throwaway certificate that exists only in this process.
func identity(t *testing.T) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(nil, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: private}, cert
}

// fixture is a whole host and its controller: the real meter, Linux adapter,
// supervisor and pinned mutual TLS link on the fake machine.
type fixture struct {
	t            *testing.T
	m            *machine
	server       *control.Server
	agent        *control.Agent
	meter        *hostmeter.Meter
	sup          *supervisor.Supervisor
	key          ed25519.PrivateKey
	launcher     ed25519.PrivateKey
	stopWatchdog func()

	mu     sync.Mutex
	last   supervisor.Report
	err    error
	alerts []string
	losses int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	m := &machine{unitMiB: 4096}
	f := &fixture{t: t, m: m}

	slot := linuxhost.Slot{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Unit: unit}
	beat := filepath.Join(dir, "heartbeat")
	var err error
	if f.meter, err = hostmeter.New(hostmeter.Config{OS: "linux", Slots: []linuxhost.Slot{slot}, Systemctl: "/usr/bin/systemctl",
		Heartbeat: beat, Horizon: 2 * time.Minute, MemoryStall: hostmeter.Limits{Elevated: 5, Severe: 20},
		IOStall: hostmeter.Limits{Elevated: 10, Severe: 40}},
		hostmeter.Readers{Run: m.run, ReadFile: m.read, Now: m.now, Probe: m.service}); err != nil {
		t.Fatal(err)
	}
	f.stopWatchdog = startWatchdog(t, beat)

	slots := filepath.Join(dir, "slots.json")
	if err := linuxhost.Init(slots); err != nil {
		t.Fatal(err)
	}
	host, err := linuxhost.Open(linuxhost.Config{Enabled: true, Host: "casa", Repos: map[int64][]int64{1: {10}},
		Slots: []linuxhost.Slot{slot}, Systemctl: "/usr/bin/systemctl", CredentialDir: filepath.Join(dir, "credentials")},
		slots, m, f.meter, m, m.run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close() })
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	f.key = private
	launcher, launcherKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	f.launcher = launcherKey
	ledger := filepath.Join(dir, "ledger.json")
	if err := supervisor.Init(ledger); err != nil {
		t.Fatal(err)
	}
	if f.sup, err = supervisor.Open(supervisor.Config{Host: "casa", Owners: map[int64]supervisor.Owner{1: {Key: public, Repos: []int64{10}}}, Launcher: launcher,
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}}, Linux: 1,
		OSMarginMiB: 1024, ServiceLimit: time.Second, ServiceRecover: time.Second}, ledger, host); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.sup.Close() })

	controller, controllerCert := identity(t)
	own, hostCert := identity(t)
	if f.server, err = control.NewServer(controller, map[string]*x509.Certificate{"casa": hostCert}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() { defer close(served); f.server.Serve(listener) }()
	t.Cleanup(func() { f.server.Close(); <-served })
	if f.agent, err = control.NewAgent(listener.Addr().String(), own, controllerCert, f.sup); err != nil {
		t.Fatal(err)
	}
	return f
}

// warm gives the meter the history it needs before it reports anything.
func (f *fixture) warm() {
	for ago := 40 * time.Second; ago > 0; ago -= 10 * time.Second {
		f.m.set(func() { f.m.offset = -ago })
		_ = f.meter.Collect(context.Background())
	}
	f.m.set(func() { f.m.offset = 0 })
}

// start runs the loop. stop cancels it, and stopped yields what it returned.
func (f *fixture) start(limit time.Duration) (stop context.CancelFunc, stopped <-chan error) {
	return f.startEvery(pace, limit)
}

func (f *fixture) startEvery(every, limit time.Duration) (stop context.CancelFunc, stopped <-chan error) {
	ctx, cancel := context.WithCancel(context.Background())
	done, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		done <- run(ctx, every, limit, f.agent, f.meter, f.sup, func(r supervisor.Report, err error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.last, f.err, f.alerts = r, err, append(f.alerts, r.Alerts...)
		}, func(error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.losses++
		})
	}()
	f.t.Cleanup(func() { cancel(); <-ended })
	return cancel, done
}

func (f *fixture) wait(what string, done func() bool) {
	f.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.t.Fatalf("timed out waiting for %s; last report %+v: %v", what, f.last, f.err)
		}
	}
}

func (f *fixture) returned(stopped <-chan error) {
	f.t.Helper()
	select {
	case err := <-stopped:
		if !errors.Is(err, context.Canceled) {
			f.t.Fatalf("run returned %v", err)
		}
	case <-time.After(10 * time.Second):
		f.t.Fatal("run did not return")
	}
}

func (f *fixture) reported(check func(supervisor.Report, error) bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return check(f.last, f.err)
}

func (f *fixture) guests() []supervisor.Commitment {
	f.t.Helper()
	st, err := f.sup.Status()
	if err != nil {
		f.t.Fatal(err)
	}
	return st.Guests
}

func (f *fixture) send(seq uint64, lifetime time.Duration) error {
	f.t.Helper()
	raw, sig, err := supervisor.SignLease(f.key, supervisor.Lease{JobMemoryMiB: 4096, Owner: 1, Host: "casa", Boot: "boot-1", Writer: "w", Seq: seq,
		Expires: time.Now().Add(lifetime), Limit: 1, Jobs: []supervisor.Job{{Repo: 10, Run: 100, ID: 1, Attempt: 1, Profile: "linux"}}})
	if err != nil {
		f.t.Fatal(err)
	}
	return f.server.Send(context.Background(), "casa", raw, sig)
}

func (f *fixture) drain(holder string) {
	f.t.Helper()
	raw, sig, err := supervisor.SignDrain(f.launcher, supervisor.DrainRequest{Host: "casa", Boot: "boot-1", Holder: holder,
		Seq: 1, Expires: time.Now().Add(20 * time.Second)})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.sup.Drain(time.Now(), raw, sig); err != nil {
		f.t.Fatal(err)
	}
}

// listen has the controller lease one job and waits for its idle listener.
func (f *fixture) listen(lifetime time.Duration) {
	f.t.Helper()
	f.wait("a usable status", func() bool {
		st, err := f.server.Status(context.Background(), "casa")
		return err == nil && st.Boot == "boot-1" && st.Closed == ""
	})
	if err := f.send(1, lifetime); err != nil {
		f.t.Fatal(err)
	}
	// Later ticks see it ready and record it as idle.
	f.wait("a listener", func() bool { return f.m.is(func() bool { return f.m.active && f.m.registered }) })
	seen := f.collections()
	f.wait("two more ticks", func() bool { return f.collections() >= seen+3 })
}

func (f *fixture) collections() (n int) {
	f.m.is(func() bool { n = f.m.probes; return true })
	return n
}

func (f *fixture) commands() (out []string) {
	f.m.is(func() bool { out = slices.Clone(f.m.commands); return true })
	return out
}

// TestHostSupervisesWithoutItsController follows one queued job from a cold host
// to released memory, losing the controller and then the watchdog on the way.
func TestHostSupervisesWithoutItsController(t *testing.T) {
	f := newFixture(t)

	// Without enough history the host is linked but takes no lease and starts
	// nothing.
	stop, stopped := f.start(5 * time.Second)
	f.wait("a cold status", func() bool {
		st, err := f.server.Status(context.Background(), "casa")
		return err == nil && st.Boot == "" && st.Closed == "stale"
	})
	if err := f.send(1, 20*time.Second); err == nil || !strings.Contains(err.Error(), "stale boot session") {
		t.Fatalf("cold host answered a lease with %v", err)
	}
	f.wait("a cold report", func() bool {
		return f.reported(func(r supervisor.Report, err error) bool {
			return r.Reason == "stale" && err != nil && strings.Contains(err.Error(), "warming up")
		})
	})
	stop()
	f.returned(stopped)
	if got := f.commands(); len(got) != 0 {
		t.Fatalf("cold host ran %v", got)
	}

	f.warm()
	f.start(5 * time.Second)
	f.listen(3 * time.Second)

	// The controller goes away. The lease expires with no proof that the
	// listener can be withdrawn, so the guest stays up and charged.
	f.server.Close()
	f.wait("quarantine", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.losses > 0 && slices.ContainsFunc(f.alerts, func(a string) bool {
			return strings.Contains(a, "withdrawal unconfirmed")
		})
	})

	// The watchdog process dies. Only continued local observation notices.
	f.stopWatchdog()
	f.wait("a closed host", func() bool {
		return f.reported(func(r supervisor.Report, _ error) bool { return r.Reason == "watchdog" })
	})
	if got := f.guests(); len(got) != 1 || got[0].Live {
		t.Fatalf("unproven guest: %+v", got)
	}
	if got := f.commands(); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("unproven guest was touched: %v", got)
	}

	// Proof arrives: the unit is asked to stop, and keeps its charge while its
	// control group still holds memory.
	f.m.set(func() { f.m.proven = true })
	f.wait("a stop", func() bool { return slices.Contains(f.commands(), "stop") })
	seen := f.collections()
	f.wait("more measurements", func() bool { return f.collections() >= seen+3 })
	if got := f.guests(); len(got) != 1 {
		t.Fatalf("memory was assumed back: %+v", got)
	}
	f.m.set(func() { f.m.held = false })
	f.wait("release", func() bool { return len(f.guests()) == 0 })
	if got := f.commands(); slices.ContainsFunc(got[1:], func(c string) bool { return c != "stop" }) {
		t.Fatalf("commands %v", got)
	}
}

// TestDrainOfAnEmptyHostDoesNotWaitForTheSamplingInterval drains a host whose
// interval never comes round, so only samples taken on demand can release it.
func TestDrainOfAnEmptyHostDoesNotWaitForTheSamplingInterval(t *testing.T) {
	f := newFixture(t)
	f.warm()
	warmed := f.collections()
	f.startEvery(time.Hour, 5*time.Second)
	f.wait("the first tick", func() bool {
		return f.reported(func(r supervisor.Report, _ error) bool { return r.Reason != "" })
	})
	f.drain("ai")
	f.wait("a receipt", func() bool { return f.sup.Released(time.Now(), "ai") })
	// The first tick, then the three distinct samples a receipt needs, and no more.
	time.Sleep(1500 * time.Millisecond)
	if got := f.collections() - warmed; got != 4 {
		t.Fatalf("%d collections, want 4", got)
	}
}

// TestAnEarlySampleRestartsTheInterval has the interval come round half a second
// after an early sample. A collection that close would replace a history point.
func TestAnEarlySampleRestartsTheInterval(t *testing.T) {
	f := newFixture(t)
	f.warm()
	var at []time.Time
	f.m.set(func() {
		f.m.probe = func(context.Context) error {
			f.m.set(func() { at = append(at, time.Now()) })
			time.Sleep(time.Millisecond)
			return nil
		}
	})
	f.startEvery(1500*time.Millisecond, 5*time.Second)
	f.wait("the first tick", func() bool {
		return f.reported(func(r supervisor.Report, _ error) bool { return r.Reason != "" })
	})
	f.drain("ai")
	f.wait("a collection after the early ones", func() bool { return f.m.is(func() bool { return len(at) == 5 }) })
	f.m.is(func() bool {
		for i := 1; i < len(at); i++ {
			if gap := at[i].Sub(at[i-1]); gap < 900*time.Millisecond {
				t.Errorf("collection %d followed the one before after %s", i, gap)
			}
		}
		return true
	})
}

// TestCancelKeepsListenersAndTicksDoNotOverlap cancels the loop inside a tick and
// inside a measurement. Neither may read as a failing host.
func TestCancelKeepsListenersAndTicksDoNotOverlap(t *testing.T) {
	f := newFixture(t)
	f.warm()
	stop, stopped := f.start(30 * time.Second)
	f.listen(30 * time.Second)

	// The hung fakes also let go when the test ends, so a regression fails
	// instead of hanging its cleanup.
	entered, release := make(chan struct{}, 1), make(chan struct{})
	f.m.set(func() {
		f.m.scope = func(ctx context.Context) error {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return nil
			case <-t.Context().Done():
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	<-entered
	during := f.collections()
	stop()
	select {
	case err := <-stopped:
		t.Fatalf("run returned %v inside a tick", err)
	case <-time.After(10 * pace):
	}
	if got := f.collections(); got != during {
		t.Fatalf("%d measurements began during one tick", got-during)
	}
	close(release)
	f.returned(stopped)
	f.listening("cancelled inside a tick")

	measuring := make(chan struct{}, 1)
	f.m.set(func() {
		f.m.scope = nil
		f.m.probe = func(ctx context.Context) error {
			select {
			case measuring <- struct{}{}:
			default:
			}
			select {
			case <-t.Context().Done():
			case <-ctx.Done():
			}
			return ctx.Err()
		}
	})
	stop, stopped = f.start(30 * time.Second)
	<-measuring
	stop()
	f.returned(stopped)
	f.listening("cancelled inside a measurement")
}

func (f *fixture) listening(when string) {
	f.t.Helper()
	got := f.guests()
	if len(got) != 1 || !got[0].Live || got[0].Listening == "" || !slices.Equal(f.commands(), []string{"start"}) {
		f.t.Fatalf("%s: guests %+v, commands %v", when, got, f.commands())
	}
}

// TestHungCallDoesNotEndSupervision lets GitHub hang while a listener is
// rechecked. The tick's bound ends it, and the listener is withdrawn.
func TestHungCallDoesNotEndSupervision(t *testing.T) {
	f := newFixture(t)
	f.warm()
	f.start(500 * time.Millisecond)
	f.listen(30 * time.Second)
	f.m.set(func() {
		f.m.proven = true
		f.m.scope = func(ctx context.Context) error {
			select {
			case <-t.Context().Done():
			case <-ctx.Done():
			}
			return ctx.Err()
		}
	})
	f.wait("a stop", func() bool { return slices.Contains(f.commands(), "stop") })
	f.m.set(func() { f.m.held = false })
	f.wait("release", func() bool { return len(f.guests()) == 0 })
}

const watchdogEnv = "ZEROBILL_TEST_HEARTBEAT"

// TestWatchdogProcess is the watchdog's own process, re-executed from the test
// binary. It beats until its standard input closes.
func TestWatchdogProcess(t *testing.T) {
	path := os.Getenv(watchdogEnv)
	if path == "" {
		return
	}
	w, err := hostmeter.OpenWatchdog(path, "linux", hostmeter.Readers{Now: time.Now,
		ReadFile: func(string) ([]byte, error) { return []byte("boot-1\n"), nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	closed := make(chan struct{})
	go func() { defer close(closed); _, _ = io.Copy(io.Discard, os.Stdin) }()
	for first := true; ; first = false {
		if err := w.Beat(context.Background()); err != nil {
			t.Fatal(err)
		}
		if first {
			fmt.Println("beat")
		}
		select {
		case <-closed:
			return
		case <-time.After(pace):
		}
	}
}

// startWatchdog returns once the other process has beaten, with a call that ends
// it.
func startWatchdog(t *testing.T, path string) (stop func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWatchdogProcess$")
	cmd.Env = append(os.Environ(), watchdogEnv+"="+path)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop = sync.OnceFunc(func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("watchdog process: %v", err)
		}
	})
	t.Cleanup(stop)
	if line, err := bufio.NewReader(out).ReadString('\n'); line != "beat\n" {
		t.Fatalf("watchdog process answered %q: %v", line, err)
	}
	return stop
}
