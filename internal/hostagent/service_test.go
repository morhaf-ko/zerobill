package hostagent

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/control"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/localdrain"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
	"gopkg.in/yaml.v3"
)

// deployment is a complete synthetic host config, its controller and the fake
// machine below it. Nothing leaves loopback and the temporary directory.
type deployment struct {
	t             *testing.T
	m             *machine
	dir, state    string
	config        map[string]any
	server        *control.Server
	key, launcher ed25519.PrivateKey
	platform      Platform
}

func newDeployment(t *testing.T) *deployment {
	t.Helper()
	// The drain socket's path must stay short, which t.TempDir is not on macOS.
	dir, err := os.MkdirTemp("", "zb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	d := &deployment{t: t, m: &machine{unitMiB: 2304}, dir: dir, state: filepath.Join(dir, "state")}
	if err := os.Mkdir(d.state, 0o700); err != nil {
		t.Fatal(err)
	}

	service := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _ = d.m.service(r.Context()) }))
	t.Cleanup(service.Close)

	controller, controllerCert := identity(t)
	own, hostCert := identity(t)
	if d.server, err = control.NewServer(controller, map[string]*x509.Certificate{"casa": hostCert}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() { defer close(served); d.server.Serve(listener) }()
	t.Cleanup(func() { d.server.Close(); <-served })

	certificate := func(name string, cert *x509.Certificate) string {
		return d.write(name, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o644)
	}
	public := func(name string) (ed25519.PrivateKey, string) {
		pub, key, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		return key, d.write(name, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644)
	}
	der, err := x509.MarshalPKCS8PrivateKey(own.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	var ownerKey, launcherKey string
	d.key, ownerKey = public("owner.pub")
	d.launcher, launcherKey = public("launcher.pub")
	credentials := filepath.Join(dir, "jit")
	if err := os.Mkdir(credentials, 0o700); err != nil {
		t.Fatal(err)
	}
	d.config = map[string]any{
		"enabled": true, "start_guests": true, "host": "casa", "controller": listener.Addr().String(), "state": d.state,
		"controller_certificate": certificate("controller.crt", controllerCert),
		"certificate":            certificate("host.crt", hostCert),
		"key":                    d.write("host.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600),
		"launcher_public_key":    launcherKey,
		"label":                  "shared",
		"profile":                "linux",
		"credential_dir":         credentials,
		"owners": []map[string]any{{"id": 1, "login": "acme", "signing_public_key": ownerKey,
			"token_file": d.write("owner.token", []byte(ownerToken+"\n"), 0o600), "repositories": repository(10, "acme/app")}},
		"profiles":   map[string]any{"linux": map[string]any{"memory_mib": 2304, "cpus": 2, "overhead_mib": 256}},
		"slots":      []map[string]any{{"unit": unit, "profile": "linux"}},
		"systemctl":  "/usr/bin/systemctl",
		"shared_mib": 2560,
		// The service limits exceed a warm-up step, which a probe in flight reads
		// as latency.
		"calibration": map[string]any{"os_margin_mib": 1024, "service_url": service.URL, "service_limit": "1m",
			"service_recover": "1m", "horizon": "2m",
			"memory_stall": map[string]any{"elevated": 5, "severe": 20}, "io_stall": map[string]any{"elevated": 10, "severe": 40}},
	}
	d.platform = Platform{OS: "linux", Run: d.m.run, ReadFile: d.m.read, Now: d.m.now, Interval: pace,
		// The real Linux adapter, over the fake machine, GitHub and fence.
		Guests: func(dr Driver) (Guests, error) {
			return linuxhost.Open(dr.Guests, dr.Slots, d.m, dr.Meter, d.m, dr.Run)
		}}
	return d
}

func repository(id int, name string) []map[string]any {
	return []map[string]any{{"id": id, "name": name,
		"workflows": map[string][]string{".github/workflows/ci.yml": {strings.Repeat("a", 40)}}}}
}

func (d *deployment) write(name string, raw []byte, mode os.FileMode) string {
	d.t.Helper()
	path := filepath.Join(d.dir, name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		d.t.Fatal(err)
	}
	// The umask must not decide what a test checks.
	if err := os.Chmod(path, mode); err != nil {
		d.t.Fatal(err)
	}
	return path
}

func (d *deployment) path() string {
	d.t.Helper()
	raw, err := yaml.Marshal(d.config)
	if err != nil {
		d.t.Fatal(err)
	}
	return d.write("host.yaml", raw, 0o600)
}

func (d *deployment) load() *Config {
	d.t.Helper()
	c, err := Load(d.path())
	if err != nil {
		d.t.Fatal(err)
	}
	return c
}

func (d *deployment) wait(what string, done func() bool) {
	d.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			d.t.Fatal("timed out waiting for", what)
		}
	}
}

// lines is the command's output.
type lines struct {
	mu  sync.Mutex
	all strings.Builder
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.all.Write(p)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.all.String()
}

// serve runs the host. stop cancels it and returns its error and output.
func (d *deployment) serve(c *Config) (out *lines, stop func() error) {
	d.t.Helper()
	// Cancelled with a cause, as a signal does it.
	ctx, cancel := context.WithCancelCause(context.Background())
	out = &lines{}
	done := make(chan error, 1)
	go func() { done <- c.Serve(ctx, out, d.platform) }()
	stop = sync.OnceValue(func() error {
		cancel(errors.New("terminated"))
		select {
		case err := <-done:
			return err
		// The tick under way is finished first, which may take its whole limit.
		case <-time.After(limit + 10*time.Second):
			return errors.New("serve did not return")
		}
	})
	d.t.Cleanup(func() { _ = stop() })
	d.wait("the host to run", func() bool { return strings.Contains(out.String(), `"running"`) })
	return out, stop
}

const watchdogConfigEnv = "ZEROBILL_TEST_HOST_CONFIG"

// TestHostWatchdogProcess is the watchdog command's own process. It beats until
// its standard input closes.
func TestHostWatchdogProcess(t *testing.T) {
	path := os.Getenv(watchdogConfigEnv)
	if path == "" {
		return
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { defer cancel(); _, _ = io.Copy(io.Discard, os.Stdin) }()
	if err := c.Watchdog(ctx, Platform{OS: "linux", Interval: pace,
		ReadFile: func(string) ([]byte, error) { return []byte("boot-1\n"), nil }}); err != nil {
		t.Fatal(err)
	}
}

func (d *deployment) watchdog() {
	d.t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHostWatchdogProcess$")
	cmd.Env = append(os.Environ(), watchdogConfigEnv+"="+d.path())
	in, err := cmd.StdinPipe()
	if err != nil {
		d.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			d.t.Errorf("watchdog process: %v", err)
		}
	})
	d.wait("a heartbeat", func() bool { _, err := os.Stat(filepath.Join(d.state, heartbeatFile)); return err == nil })
}

func (d *deployment) status() supervisor.Status {
	st, err := d.server.Status(context.Background(), "casa")
	if err != nil {
		return supervisor.Status{Closed: err.Error()}
	}
	return st
}

func (d *deployment) send(seq uint64, lifetime time.Duration) error {
	d.t.Helper()
	raw, sig, err := supervisor.SignLease(d.key, supervisor.Lease{JobMemoryMiB: 2304, Owner: 1, Host: "casa", Boot: "boot-1",
		Writer: "w", Seq: seq, Expires: time.Now().Add(lifetime), Limit: 1,
		Jobs: []supervisor.Job{{Repo: 10, Run: 100, ID: 1, Attempt: 1, Profile: "linux"}}})
	if err != nil {
		d.t.Fatal(err)
	}
	return d.server.Send(context.Background(), "casa", raw, sig)
}

// warm gives the meter its history: four steps of its clock, two measurements
// at each.
func (d *deployment) warm() {
	d.t.Helper()
	probes := func() (n int) {
		d.m.is(func() bool { n = d.m.probes; return true })
		return n
	}
	for ago := 40 * time.Second; ago >= 0; ago -= 10 * time.Second {
		d.m.set(func() { d.m.offset = -ago })
		seen := probes()
		d.wait("measurements", func() bool { return probes() >= seen+2 })
	}
}

func (d *deployment) commands() (out []string) {
	d.m.is(func() bool { out = slices.Clone(d.m.commands); return true })
	return out
}

// listening waits for the idle listener and the two ticks that record it.
func (d *deployment) listening() {
	d.t.Helper()
	d.wait("a listener", func() bool { return d.m.is(func() bool { return d.m.active && d.m.registered }) })
	d.wait("an idle guest", func() bool {
		st := d.status()
		return len(st.Guests) == 1 && st.Guests[0].Live && st.Guests[0].Listening != ""
	})
}

// refused outlasts the launcher's one-second poll, so a receipt is asked for
// again after many ticks.
const refused = 1500 * time.Millisecond

func (d *deployment) drain(patience time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	client := &localdrain.Client{Socket: filepath.Join(d.state, drainFile), Host: "casa", Key: d.launcher}
	return client.Drain(ctx, "ai-model")
}

// TestColdHost runs the wired host from nothing: no lease and no receipt before
// it has measured, one guest for one leased job, a receipt only after the memory
// is back, one writer, a lost controller and a shutdown that touches no guest.
func TestColdHost(t *testing.T) {
	d := newDeployment(t)
	c := d.load()
	if err := c.Serve(context.Background(), io.Discard, d.platform); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ran without initialized state: %v", err)
	}
	if err := c.Init(d.platform); err != nil {
		t.Fatal(err)
	}
	if err := c.Init(d.platform); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("init replaced state: %v", err)
	}
	d.watchdog()
	out, stop := d.serve(c)

	d.wait("a cold status", func() bool { st := d.status(); return st.Boot == "" && st.Closed == "stale" })
	if err := d.send(1, 20*time.Second); err == nil || !strings.Contains(err.Error(), "stale boot session") {
		t.Fatalf("cold host answered a lease with %v", err)
	}
	if err := d.drain(refused); err == nil {
		t.Fatal("receipt from a host that has measured nothing")
	}
	if got := d.commands(); len(got) != 0 {
		t.Fatalf("cold host ran %v", got)
	}

	d.warm()
	d.wait("an open host", func() bool { st := d.status(); return st.Boot == "boot-1" && st.Closed == "" })
	if err := d.send(1, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	d.listening()

	// Without proof that the listener is gone there is no receipt.
	if err := d.drain(refused); err == nil {
		t.Fatal("receipt while a listener is up")
	}
	if got := d.commands(); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("unproven guest was touched: %v", got)
	}
	d.m.set(func() { d.m.proven = true })
	d.wait("a stop", func() bool { return slices.Contains(d.commands(), "stop") })
	if err := d.drain(refused); err == nil {
		t.Fatal("receipt while the memory is still held")
	}
	d.m.set(func() { d.m.held = false })
	if err := d.drain(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if got := d.status(); len(got.Guests) != 0 || got.Closed != "exclusive" {
		t.Fatalf("after the receipt: %+v", got)
	}
	client := &localdrain.Client{Socket: filepath.Join(d.state, drainFile), Host: "casa", Key: d.launcher}
	if err := client.Resume(context.Background(), "ai-model"); err != nil {
		t.Fatal(err)
	}
	d.m.set(func() { d.m.proven = false })
	d.wait("an open host again", func() bool { return d.status().Closed == "" })
	if err := d.send(2, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	d.listening()

	// A second host or watchdog reaches nothing.
	held := func(err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "another process holds") {
			t.Fatalf("second writer: %v", err)
		}
	}
	bounded, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	held(c.Serve(bounded, io.Discard, d.platform))
	held(c.Watchdog(bounded, d.platform))

	// The controller goes away. The host keeps ticking, and the expired lease's
	// listener stays charged because nothing proves it can be withdrawn.
	mark := len(out.String())
	d.server.Close()
	after := func(text string) func() bool {
		return func() bool { return strings.Contains(out.String()[mark:], text) }
	}
	d.wait("a lost controller", after(`"controller_lost"`))
	d.wait("quarantine", after("withdrawal unconfirmed"))

	before := d.commands()
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	all := strings.Split(strings.TrimSpace(out.String()), "\n")
	if last := all[len(all)-1]; last != `{"event":"stopped","held":1}` {
		t.Fatalf("last line %s", last)
	}
	if got := d.commands(); !slices.Equal(got, before) || !d.m.is(func() bool { return d.m.active && d.m.registered }) {
		t.Fatalf("shutdown touched the guest: %v", got)
	}
	if strings.Contains(out.String(), "synthetic-jit-config") || strings.Contains(out.String(), "PRIVATE KEY") {
		t.Fatal("output carries a secret")
	}
	if _, err := os.Lstat(filepath.Join(d.state, drainFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("drain socket left behind: %v", err)
	}
	if err := d.drain(time.Second); err == nil {
		t.Fatal("receipt from a stopped host")
	}

	// Every lock is free again and the commitment survived.
	_, stop = d.serve(c)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

func TestHostWithoutLauncherOpensNoSocket(t *testing.T) {
	d := newDeployment(t)
	delete(d.config, "launcher_public_key")
	c := d.load()
	if err := c.Init(d.platform); err != nil {
		t.Fatal(err)
	}
	_, stop := d.serve(c)
	if _, err := os.Lstat(filepath.Join(d.state, drainFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("socket without a launcher key: %v", err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// The platform has a driver here, so only the setting holds it back.
func TestServeWithoutStartGuestsTouchesNothing(t *testing.T) {
	d := newDeployment(t)
	delete(d.config, "start_guests")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	d.config["controller"] = listener.Addr().String()
	c := d.load()
	if err := c.Init(d.platform); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadDir(d.state)
	var out lines
	bounded, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Serve(bounded, &out, d.platform); !errors.Is(err, ErrUnavailable) || out.String() != "" {
		t.Fatalf("error %v, output %q", err, out.String())
	}
	after, _ := os.ReadDir(d.state)
	listener.(*net.TCPListener).SetDeadline(time.Now().Add(100 * time.Millisecond))
	if conn, err := listener.Accept(); err == nil {
		conn.Close()
		t.Fatal("dialed the controller")
	}
	if len(after) != len(before) || len(d.commands()) != 0 {
		t.Fatalf("state %v then %v, commands %v", before, after, d.commands())
	}
}

// Conservative accounting is off unless a Studio config turns it on.
func TestConservativeAccountingIsOptIn(t *testing.T) {
	for name, set := range map[string]any{"unset": nil, "false": false, "true": true} {
		d := newDeployment(t)
		d.config["host"], d.config["shared_mib"] = "studio", 0
		delete(d.config, "start_guests")
		delete(d.config, "systemctl")
		d.config["slots"] = []map[string]any{{"instance": "lane1", "profile": "linux"}}
		d.config["limactl"], d.config["lima_base"] = "/opt/lima/bin/limactl", "zerobill-base"
		d.config["calibration"].(map[string]any)["disk_mbps"] = map[string]any{"elevated": 100, "severe": 400}
		d.platform.OS, d.platform.Run = "darwin", runningMac
		if set != nil {
			d.config["conservative_accounting"] = set
		}
		h, err := d.load().check(d.platform)
		if err != nil {
			t.Fatal(name, err)
		}
		if got := h.supervisor.ConservativeAccounting; got != (set == true) {
			t.Errorf("%s: %v", name, got)
		}
		// The meter gets the same setting: only then does it try to identify a
		// running VM. The collection itself is still warming up.
		_ = h.meter.Collect(context.Background())
		if gap := h.meter.Gaps()["lane1"]; strings.Contains(gap, "VZ identity") != (set == true) {
			t.Errorf("%s: meter gap %q", name, gap)
		}
		// A declared background VM reaches the meter only with the option.
		d.config["background_vm"] = map[string]any{"name": "background", "lima_home": "/Users/ci/.lima",
			"autostart": "io.lima-vm.autostart.background", "cpus": 4, "memory_mib": 8192, "overhead_mib": 1024,
			"overhead_cpus": 1, "disk_device": 1, "disk_inode": 2}
		if !h.driver.Guests.Enabled {
			t.Errorf("%s: the driver is disabled without a background VM", name)
		}
		h, err = d.load().check(d.platform)
		if set != true {
			if err == nil || !strings.Contains(err.Error(), "needs conservative accounting") {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(name, err)
		}
		if h.driver.Guests.Enabled {
			t.Errorf("%s: the driver may start guests beside a background VM", name)
		}
		_ = h.meter.Collect(context.Background())
		if gap := h.meter.Gaps()["lane1"]; !strings.Contains(gap, "declared background VM") {
			t.Errorf("%s: meter gap %q", name, gap)
		}
	}
}

// runningMac answers for a Mac with one running slot whose disk does not exist.
func runningMac(_ context.Context, _ []byte, path string, _ ...string) ([]byte, error) {
	return []byte(map[string]string{
		"sysctl": "boot-1\n68719476736\n10\n1\ntotal = 0.00M  used = 0.00M  free = 0.00M\n",
		"vm_stat": "Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free: 1048576.\n" +
			"Pages active: 0.\nPages speculative: 0.\nPages purgeable: 0.\nFile-backed pages: 0.\n",
		"top":    "CPU usage: 1% user, 1% sys, 98% idle\nCPU usage: 1% user, 1% sys, 98% idle\n",
		"iostat": "disk0\nKB/t tps MB/s\n1 1 1\n1 1 1\n",
		"ps":     "/sbin/launchd\ncom.apple.Virtualization.VirtualMachine\n",
		"limactl": `{"name":"zerobill-base","status":"Stopped","LimaHome":"/nowhere"}
{"name":"lane1","status":"Running","hostAgentPID":41,"driverPID":41,"dir":"/nowhere/lane1","vmType":"vz","LimaHome":"/nowhere"}
`,
	}[filepath.Base(path)]), nil
}

// The one-slot limit and the half share are Casa's alone.
func TestStudioIsNotHeldToTheCasaShare(t *testing.T) {
	d := newDeployment(t)
	d.config["host"], d.config["shared_mib"] = "studio", 0
	delete(d.config, "start_guests")
	d.config["slots"] = []map[string]any{{"unit": unit, "profile": "linux"}, {"unit": "zerobill-slot2.service", "profile": "linux"}}
	if err := d.load().Init(d.platform); err != nil {
		t.Fatal(err)
	}
}

func TestConfigRejects(t *testing.T) {
	type change = func(*deployment)
	set := func(key string, value any) change { return func(d *deployment) { d.config[key] = value } }
	drop := func(key string) change { return func(d *deployment) { delete(d.config, key) } }
	section := func(d *deployment, key string) map[string]any { return d.config[key].(map[string]any) }
	calibrate := func(key string, value any) change {
		return func(d *deployment) { section(d, "calibration")[key] = value }
	}
	uncalibrated := func(key string) change {
		return func(d *deployment) { delete(section(d, "calibration"), key) }
	}
	owner := func(key string, value any) change {
		return func(d *deployment) { d.config["owners"].([]map[string]any)[0][key] = value }
	}
	chmod := func(name string, mode os.FileMode) change {
		return func(d *deployment) {
			if err := os.Chmod(filepath.Join(d.dir, name), mode); err != nil {
				d.t.Fatal(err)
			}
		}
	}
	same := func(key, other string) change { return func(d *deployment) { d.config[key] = d.config[other] } }
	// second adds another valid owner with one setting changed.
	second := func(key string, value any) change {
		return func(d *deployment) {
			o := d.secondOwner()
			o[key] = value
		}
	}
	link := func(d *deployment, from, to string) string {
		to = filepath.Join(d.dir, to)
		if err := os.Symlink(from, to); err != nil {
			d.t.Fatal(err)
		}
		return to
	}
	// controlled gives the unit slot a control.
	controlled := func(socket string) change {
		return set("slots", []map[string]any{{"unit": unit, "profile": "linux", "control": socket}})
	}
	for name, tt := range map[string]struct {
		change change
		want   string
	}{
		"relative control": {controlled("slot1.sock"), "absolute control socket"},
		"control of a user unit": {func(d *deployment) {
			controlled("/run/zerobill/slot1.sock")(d)
			d.config["user_units"] = true
		}, "needs a system unit"},
		"control of an instance": {func(d *deployment) {
			d.platform.OS = "darwin"
			d.config["limactl"], d.config["lima_base"] = "/usr/local/bin/limactl", "zerobill-base"
			d.config["slots"] = []map[string]any{{"instance": "lane1", "profile": "linux", "control": "/run/zerobill/slot1.sock"}}
			section(d, "calibration")["disk_mbps"] = map[string]any{"elevated": 100, "severe": 500}
		}, "needs a system unit"},
		"shared control": {func(d *deployment) {
			d.config["host"], d.config["shared_mib"] = "studio", 0
			d.config["slots"] = []map[string]any{{"unit": unit, "profile": "linux", "control": "/run/zerobill/slot1.sock"},
				{"unit": "zerobill-slot2.service", "profile": "linux", "control": "/run/zerobill/./slot1.sock"}}
		}, "control socket of its own"},
		"disabled":             {set("enabled", false), "disabled"},
		"disabled by default":  {drop("enabled"), "disabled"},
		"unknown setting":      {set("fence", "none"), "field fence not found"},
		"unknown host":         {set("host", "laptop"), "studio or casa"},
		"public controller":    {set("controller", "203.0.113.5:7443"), "not a loopback or private"},
		"controller name":      {set("controller", "localhost:7443"), "private IP"},
		"no calibration":       {drop("calibration"), "os_margin_mib"},
		"no OS margin":         {uncalibrated("os_margin_mib"), "os_margin_mib"},
		"no service URL":       {uncalibrated("service_url"), "service_url"},
		"public service URL":   {calibrate("service_url", "http://203.0.113.5:80/"), "not a loopback or private"},
		"URL with credentials": {calibrate("service_url", "http://a:b@127.0.0.1:1/"), "without credentials"},
		"no service limit":     {uncalibrated("service_limit"), "service_limit"},
		"no recovery limit":    {uncalibrated("service_recover"), "service_recover"},
		"limit below recovery": {calibrate("service_limit", "1ms"), "service_limit"},
		"no horizon":           {uncalibrated("horizon"), "horizon"},
		"no memory stall":      {uncalibrated("memory_stall"), "stall limits"},
		"no IO stall":          {uncalibrated("io_stall"), "stall limits"},
		"no overhead":          {func(d *deployment) { delete(section(d, "profiles")["linux"].(map[string]any), "overhead_mib") }, "overhead_mib"},
		"no profiles":          {drop("profiles"), "no configured profile"},
		"no slots":             {drop("slots"), "one to 3"},
		"four slots":           {set("slots", make([]map[string]any, 4)), "one to 3"},
		"negative ceiling":     {set("shared_mib", -1), "shared_mib"},
		"conservative Casa":    {set("conservative_accounting", true), "only for studio"},
		"conservative ceiling": {func(d *deployment) {
			d.config["host"], d.config["conservative_accounting"] = "studio", true
		}, "without shared_mib"},
		// The deployment is a Linux host, so this is the meter's refusal.
		"conservative on Linux": {func(d *deployment) {
			d.config["host"], d.config["shared_mib"], d.config["conservative_accounting"] = "studio", 0, true
		}, "needs darwin"},
		"guests on Studio": {func(d *deployment) {
			d.config["host"], d.config["shared_mib"] = "studio", 0
		}, "start_guests is only for casa"},
		"no Casa ceiling":       {drop("shared_mib"), "between 1 and 2560"},
		"zero Casa ceiling":     {set("shared_mib", 0), "between 1 and 2560"},
		"Casa above its half":   {set("shared_mib", 2561), "between 1 and 2560"},
		"Casa's whole ceiling":  {set("shared_mib", 5120), "between 1 and 2560"},
		"unit without .service": {set("slots", []map[string]any{{"unit": "zerobill-slot1", "profile": "linux"}}), "is invalid"},
		"studio ceiling below its slot": {func(d *deployment) {
			d.config["host"], d.config["shared_mib"] = "studio", 2559
		}, "does not fit the shared ceiling"},
		"two Casa slots":        {set("slots", []map[string]any{{"unit": unit, "profile": "linux"}, {"unit": "zerobill-slot2.service", "profile": "linux"}}), "exactly one slot"},
		"profile above ceiling": {func(d *deployment) { section(d, "profiles")["linux"].(map[string]any)["memory_mib"] = 2305 }, "exceeds shared_mib"},
		"unused profile above ceiling": {func(d *deployment) {
			section(d, "profiles")["large"] = map[string]any{"memory_mib": 4096, "cpus": 2, "overhead_mib": 256}
		}, "exceeds shared_mib"},
		"overhead above ceiling": {func(d *deployment) { section(d, "profiles")["linux"].(map[string]any)["overhead_mib"] = math.MaxInt }, "exceeds shared_mib"},
		"no owners":              {drop("owners"), "one to 2"},
		"no repository":          {owner("repositories", []int{}), "enrolls no repository"},
		"repeated repository": {owner("repositories", append(repository(10, "acme/app"), repository(10, "acme/other")...)),
			"own numeric id"},
		"repository enrolled twice": {owner("repositories", append(repository(10, "acme/app"), repository(11, "acme/App")...)),
			"enrolled twice"},
		"another owner's repository": {owner("repositories", repository(10, "other/app")), "must be named acme/NAME"},
		"no login":                   {owner("login", ""), "login and a numeric id"},
		"no owner id":                {owner("id", 0), "login and a numeric id"},
		"no token file":              {owner("token_file", ""), "token_file"},
		"readable token":             {chmod("owner.token", 0o640), "chmod 600"},
		"no workflows": {owner("repositories", []map[string]any{{"id": 10, "name": "acme/app"}}),
			"reviewed workflows"},
		"unreviewed workflow": {owner("repositories", []map[string]any{{"id": 10, "name": "acme/app",
			"workflows": map[string][]string{".github/workflows/ci.yml": {"main"}}}}), "blob SHAs"},
		"shared infrastructure label": {owner("infrastructure_label", "Shared"), "other than the shared one"},
		"no label":                    {drop("label"), "new self-hosted label"},
		"hosted label":                {set("label", "ubuntu-latest"), "new self-hosted label"},
		"default label":               {set("label", "linux"), "new self-hosted label"},
		"no profile":                  {drop("profile"), "profile is required"},
		"slot nothing registers for":  {set("profile", "other"), "registered for \"other\" only"},
		"no credential directory":     {drop("credential_dir"), "credential_dir"},
		"open credential directory":   {chmod("jit", 0o755), "mode 0700"},
		"linked credential":           {func(d *deployment) { link(d, "../host.key", "jit/"+unit+".jit") }, "regular file"},
		"repeated owner":              {second("id", 1), "listed twice"},
		"repeated login":              {second("login", "ACME"), "listed twice"},
		"repository of two owners":    {second("repositories", repository(10, "beta/app")), "own numeric id"},
		"shared credential": {func(d *deployment) {
			second("token_file", d.write("copy.token", []byte(ownerToken), 0o600))(d)
		}, "own GitHub credential"},
		"shared owner key": {func(d *deployment) {
			second("signing_public_key", d.config["owners"].([]map[string]any)[0]["signing_public_key"])(d)
		}, "own key"},
		"readable TLS key":       {chmod("host.key", 0o640), "chmod 600"},
		"writable owner key":     {chmod("owner.pub", 0o666), "chmod go-w"},
		"writable pin":           {chmod("controller.crt", 0o666), "chmod go-w"},
		"private key as public":  {func(d *deployment) { owner("signing_public_key", d.config["key"])(d) }, "PUBLIC KEY"},
		"not a public key":       {func(d *deployment) { d.config["launcher_public_key"] = d.config["certificate"] }, "PUBLIC KEY"},
		"shared key":             {func(d *deployment) { owner("signing_public_key", d.config["launcher_public_key"])(d) }, "own key"},
		"pin of own key":         {same("controller_certificate", "certificate"), "own keys"},
		"relative key":           {set("key", "host.key"), "absolute"},
		"relative state":         {set("state", "state"), "clean absolute path"},
		"open state directory":   {chmod("state", 0o755), "mode 0700"},
		"shared state directory": {chmod("state", 0o770), "not be writable by others"},
		"state behind a link":    {func(d *deployment) { d.config["state"] = link(d, d.state, "again") }, "symlink"},
		"linked ledger":          {func(d *deployment) { link(d, "../host.key", "state/"+ledgerFile) }, "regular file"},
		"linked heartbeat lock":  {func(d *deployment) { link(d, "../host.key", "state/"+heartbeatFile+".lock") }, "regular file"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDeployment(t)
			tt.change(d)
			// Init, and a run started straight on the config, reject alike.
			for _, start := range []func(*Config) error{
				func(c *Config) error { return c.Init(d.platform) },
				func(c *Config) error {
					bounded, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					return c.Serve(bounded, io.Discard, d.platform)
				},
			} {
				c, err := Load(d.path())
				if err == nil {
					err = start(c)
				}
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("error %v, want %q", err, tt.want)
				}
				if strings.Contains(err.Error(), "ghs-") {
					t.Fatal("the error carries a credential:", err)
				}
			}
			for _, name := range []string{runnersFile, slotsFile, ledgerFile} {
				if info, err := os.Lstat(filepath.Join(d.state, name)); err == nil && info.Mode().IsRegular() {
					t.Fatal("a rejected config wrote", name)
				}
			}
		})
	}
}

func TestStudioStartRequiresIsolatedTart(t *testing.T) {
	d := newDeployment(t)
	d.config["host"], d.config["shared_mib"] = "studio", 0
	d.config["start_guests"], d.config["conservative_accounting"] = true, true
	delete(d.config, "systemctl")
	d.config["slots"] = []map[string]any{{"instance": "lane1", "profile": "linux"}}
	d.config["limactl"] = "/opt/lima/bin/limactl"
	d.config["calibration"].(map[string]any)["disk_mbps"] = map[string]any{"elevated": 100, "severe": 400}
	d.platform.OS, d.platform.Run = "darwin", runningMac
	d.config["tart"] = map[string]any{"path": "/opt/bin/tart", "base": "clean", "home": "/private/ci"}
	h, err := d.load().check(d.platform)
	if err != nil {
		t.Fatal(err)
	}
	if !h.driver.Guests.Enabled || h.driver.Guests.Tart == nil {
		t.Fatal("missing Tart driver")
	}
	d.config["lima_base"] = "other"
	if _, err := d.load().check(d.platform); err == nil {
		t.Fatal("allowed mixed backends")
	}
}
