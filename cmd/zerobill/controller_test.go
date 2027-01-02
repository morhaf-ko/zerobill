package main

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/control"
	dynamic "github.com/morhaf-ko/zerobill/internal/controller"
	"github.com/morhaf-ko/zerobill/internal/localdrain"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
	"gopkg.in/yaml.v3"
)

// The test binary stands in for zerobill, so these tests go through main, its
// arguments and its signal handling.
func TestMain(m *testing.M) {
	if path := os.Getenv("ZEROBILL_TEST_CONTROLLER"); path != "" {
		controllerOptions = dynamic.Options{API: os.Getenv("ZEROBILL_TEST_API"), Interval: 100 * time.Millisecond}
		os.Args = []string{"zerobill", "controller", "run", path}
		main()
		os.Exit(0)
	}
	if os.Getenv("ZEROBILL_TEST_MAIN") != "" {
		main() // the command line as given
		os.Exit(0)
	}
	runHostMain()
	os.Exit(m.Run())
}

const (
	reviewedSHA = "0123456789abcdef0123456789abcdef01234567"
	acmeToken   = "fixture-token-acme"
	beaToken    = "fixture-token-bea"
)

// queueAPI is a synthetic GitHub. acme has one job while queued is set, numbered
// job or else 8; bea's credential is always refused.
type queueAPI struct {
	mu           sync.Mutex
	queued, down bool
	job          int64
}

func (q *queueAPI) set(change func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	change()
}

func (q *queueAPI) serve(t *testing.T) string {
	type m = map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q.mu.Lock()
		defer q.mu.Unlock()
		if r.Method != http.MethodGet || strings.Contains(r.URL.Path, "/variables") {
			t.Errorf("the controller must only read: %s %s", r.Method, r.URL.Path)
		}
		switch {
		case r.Header.Get("Authorization") != "Bearer "+acmeToken:
			w.WriteHeader(http.StatusUnauthorized)
			return
		case q.down:
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var body any
		switch r.URL.Path {
		case "/repos/acme/app":
			body = m{"id": 10, "full_name": "acme/app", "private": true, "visibility": "private", "owner": m{"id": 1}}
		case "/orgs/acme/repos":
			body = []m{{"full_name": "acme/app", "private": true, "owner": m{"login": "acme"}}}
		case "/repos/acme/app/actions/runs":
			runs := []m{}
			if status := r.URL.Query().Get("status"); q.queued && (status == "" || status == "queued") {
				runs = append(runs, m{"id": 7, "run_attempt": 2, "status": "queued", "event": "push",
					"path": ".github/workflows/ci.yml", "head_sha": "abc", "head_repository": m{"id": 10}})
			}
			body = m{"total_count": len(runs), "workflow_runs": runs}
		case "/repos/acme/app/actions/runs/7/jobs":
			body = m{"total_count": 1, "jobs": []m{{"id": cmp.Or(q.job, 8), "run_attempt": 2, "status": "queued", "labels": []string{"zb-shared"}, "created_at": "2026-01-01T00:00:00Z"}}}
		case "/repos/acme/app/contents/.github/workflows/ci.yml":
			body = m{"sha": reviewedSHA}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// guestHost keeps synthetic guests in memory under a real supervisor. Only the
// test goroutine ticks it.
type guestHost struct {
	boot     string
	guests   []supervisor.Guest
	pressure int
	accepted map[string]supervisor.Job // by guest name, as GitHub assigned it
	stopped  []string                  // guests asked to withdraw or destroyed
	job      *supervisor.Job           // what GitHub gave the guest
	done     bool
}

func (h *guestHost) Observe(context.Context) (supervisor.Observation, error) {
	// A sample dated after the tick that reads it is rejected as stale.
	now := time.Now().Add(-time.Second)
	o := supervisor.Observation{At: now, Watchdog: now, Boot: h.boot, AvailableMiB: 1 << 16, CPUs: 16,
		ServiceLatency: time.Millisecond, Complete: true, Pressure: h.pressure}
	for _, g := range h.guests {
		state := supervisor.GuestState{Name: g.Name, Ready: true, Job: h.job, Done: h.done}
		if job, ok := h.accepted[g.Name]; ok {
			state.Job = &job
		}
		o.Guests = append(o.Guests, state)
	}
	return o, nil
}
func (*guestHost) Verify(context.Context, int64, int64) error { return nil }
func (h *guestHost) Start(_ context.Context, g supervisor.Guest) error {
	h.guests = append(h.guests, g)
	return nil
}
func (h *guestHost) Withdraw(_ context.Context, name string) (bool, error) {
	h.stopped = append(h.stopped, name)
	return false, nil
}
func (h *guestHost) Destroy(_ context.Context, name string) error {
	h.stopped = append(h.stopped, name)
	return nil
}

type testIdentity struct {
	tls     tls.Certificate
	cert    *x509.Certificate
	certPEM []byte
	keyPEM  []byte
}

func privatePEM(t *testing.T, key ed25519.PrivateKey) []byte {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func newTestIdentity(t *testing.T) testIdentity {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: serial.String()},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testIdentity{tls: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, cert: cert,
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), keyPEM: privatePEM(t, key)}
}

// controllerFixture is a complete synthetic deployment in one directory.
type controllerFixture struct {
	t                                  *testing.T
	dir                                string
	config                             map[string]any
	controller, studio, casa, launcher testIdentity
	owners                             map[int64]ed25519.PublicKey
}

func (f *controllerFixture) path(name string) string { return filepath.Join(f.dir, name) }

func (f *controllerFixture) write(name string, raw []byte, mode os.FileMode) string {
	path := f.path(name)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		f.t.Fatal(err)
	}
	// The umask must not decide what a test checks.
	if err := os.Chmod(path, mode); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *controllerFixture) save() string {
	raw, err := yaml.Marshal(f.config)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.write("controller.yaml", raw, 0o600)
}

func (f *controllerFixture) owner(i int) map[string]any {
	return f.config["owners"].([]map[string]any)[i]
}

func newControllerFixture(t *testing.T) *controllerFixture {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &controllerFixture{t: t, dir: dir, owners: map[int64]ed25519.PublicKey{},
		controller: newTestIdentity(t), studio: newTestIdentity(t), casa: newTestIdentity(t), launcher: newTestIdentity(t)}
	owner := func(id int64, login, token string, org bool, repo int64) map[string]any {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		f.owners[id] = pub
		return map[string]any{"login": login, "id": id, "organization": org,
			"token_file":  f.write(login+".token", []byte(token+"\n"), 0o400),
			"signing_key": f.write(login+".key", privatePEM(t, key), 0o600),
			"repositories": []map[string]any{{"id": repo, "name": login + "/app",
				"workflows": map[string][]string{".github/workflows/ci.yml": {reviewedSHA}}}}}
	}
	acme := owner(1, "acme", acmeToken, true, 10)
	acme["infrastructure_label"] = "casa-infra"
	f.config = map[string]any{
		"enabled": true, "writer": "controller-1", "listen": "127.0.0.1:0", "state": f.path("dispatch.json"),
		"certificate": f.write("controller.crt", f.controller.certPEM, 0o644),
		"key":         f.write("controller.key", f.controller.keyPEM, 0o400),
		"hosts": map[string]string{
			"studio": f.write("studio.crt", f.studio.certPEM, 0o644),
			"casa":   f.write("casa.crt", f.casa.certPEM, 0o644),
		},
		"label": "zb-shared", "profile": "standard", "job_memory_mib": 2048,
		"owners": []map[string]any{acme, owner(2, "bea", beaToken, false, 20)},
	}
	return f
}

// running is a controller process with its configured synthetic hosts connected to it.
type running struct {
	t       *testing.T
	cmd     *exec.Cmd
	mu      sync.Mutex
	lines   []string
	done    chan struct{}
	stderr  strings.Builder
	hosts   map[string]*supervisor.Supervisor
	drivers map[string]*guestHost
}

func (f *controllerFixture) start(api string) *running {
	t := f.t
	r := &running{t: t, done: make(chan struct{}), hosts: map[string]*supervisor.Supervisor{}, drivers: map[string]*guestHost{}}
	r.cmd = exec.Command(os.Args[0])
	r.cmd.Env = append(os.Environ(), "ZEROBILL_TEST_CONTROLLER="+f.save(), "ZEROBILL_TEST_API="+api)
	r.cmd.Stderr = &r.stderr
	out, err := r.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.cmd.Process.Kill() })
	go func() {
		defer close(r.done)
		s := bufio.NewScanner(out)
		for s.Scan() {
			r.mu.Lock()
			r.lines = append(r.lines, s.Text())
			r.mu.Unlock()
		}
	}()
	var listening struct{ Address string }
	r.wait("the listener", func() bool {
		return json.Unmarshal([]byte(r.line(`"listening"`)), &listening) == nil && listening.Address != ""
	})

	for name, id := range map[string]testIdentity{"studio": f.studio, "casa": f.casa} {
		if _, ok := f.config["hosts"].(map[string]string)[name]; !ok {
			continue
		}
		cfg := supervisor.Config{Host: name, Launcher: f.launcher.cert.PublicKey.(ed25519.PublicKey),
			Owners: map[int64]supervisor.Owner{1: {Key: f.owners[1], Repos: []int64{10}}, 2: {Key: f.owners[2], Repos: []int64{20}}},
			Linux:  3, OSMarginMiB: 2048, ServiceLimit: 100 * time.Millisecond, ServiceRecover: 50 * time.Millisecond,
			Profiles: map[string]supervisor.Profile{"standard": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}}}
		if name == "casa" {
			cfg.Linux, cfg.SharedMiB = 2, 5120
			cfg.Profiles = map[string]supervisor.Profile{"standard": {RAMMiB: 2304, CPUs: 1, OverheadMiB: 256}}
		}
		ledger := filepath.Join(t.TempDir(), name+".json")
		if err := supervisor.Init(ledger); err != nil {
			t.Fatal(err)
		}
		r.drivers[name] = &guestHost{boot: name + "-boot"}
		s, err := supervisor.Open(cfg, ledger, r.drivers[name])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		r.hosts[name] = s
		agent, err := control.NewAgent(listening.Address, id.tls, f.controller.cert, s)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() { defer close(stopped); agent.Run(ctx, func(error) {}) }()
		t.Cleanup(func() { cancel(); <-stopped })
	}
	return r
}

// line returns the newest output line containing text.
func (r *running) line(text string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.lines) - 1; i >= 0; i-- {
		if strings.Contains(r.lines[i], text) {
			return r.lines[i]
		}
	}
	return ""
}

func (r *running) tickHosts() {
	for _, s := range r.hosts {
		if _, err := s.Tick(context.Background(), time.Now()); err != nil {
			r.t.Fatal(err)
		}
	}
}

// wait ticks the configured hosts until done holds.
func (r *running) wait(what string, done func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		r.tickHosts()
		if done() {
			return
		}
		if time.Now().After(deadline) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.t.Fatalf("timed out waiting for %s:\n%s", what, strings.Join(r.lines, "\n"))
		}
	}
}

// settle lets several renewals pass.
func (r *running) settle() {
	for range 25 {
		r.tickHosts()
		time.Sleep(20 * time.Millisecond)
	}
}

// seq is the newest lease a host accepted from an owner.
func (r *running) seq(host string, owner int64) uint64 {
	st, err := r.hosts[host].Status()
	if err != nil {
		r.t.Fatal(err)
	}
	return st.Seq[owner]
}

// stop signals the process and requires a clean exit.
func (r *running) stop(signal os.Signal) {
	r.t.Helper()
	if err := r.cmd.Process.Signal(signal); err != nil {
		r.t.Fatal(err)
	}
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		r.t.Fatal("the controller did not stop")
	}
	if err := r.cmd.Wait(); err != nil {
		r.t.Fatalf("unclean exit: %v\n%s", err, r.stderr.String())
	}
	if all := strings.Join(r.lines, "\n") + r.stderr.String(); strings.Contains(all, "fixture-token") || strings.Contains(all, "PRIVATE KEY") {
		r.t.Fatal("output carries a secret")
	}
}

func (r *running) guests(studio, casa int) {
	r.t.Helper()
	if s, c := len(r.drivers["studio"].guests), len(r.drivers["casa"].guests); s != studio || c != casa {
		r.t.Fatalf("%d studio and %d casa guests, want %d and %d", s, c, studio, casa)
	}
}

func TestStudioOnlyControllerStartsWithOnePin(t *testing.T) {
	f := newControllerFixture(t)
	f.config["studio_only"] = true
	delete(f.config["hosts"].(map[string]string), "casa")
	delete(f.owner(0), "infrastructure_label")
	f.config["job_memory_mib"] = 4096
	if err := controllerCommand(context.Background(), []string{"init", f.save()}, io.Discard); err != nil {
		t.Fatal(err)
	}
	api := &queueAPI{queued: true}
	r := f.start(api.serve(t))
	r.wait("a verified Studio job", func() bool { return len(r.drivers["studio"].guests) == 1 })
	if g := r.drivers["studio"].guests[0]; g.Owner != 1 || g.Want.ID != 8 {
		t.Fatalf("guest %+v", g)
	}
	r.stop(os.Interrupt)
}

func TestControllerCommandFromZeroGuestsToOneLease(t *testing.T) {
	f := newControllerFixture(t)
	api := &queueAPI{}
	url := api.serve(t)
	ctx := context.Background()

	if err := controllerCommand(ctx, []string{"run", f.save()}, io.Discard); err == nil {
		t.Fatal("ran without initialized state")
	}
	if err := controllerCommand(ctx, []string{"init", f.save()}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := controllerCommand(ctx, []string{"init", f.save()}, io.Discard); err == nil {
		t.Fatal("init replaced existing state")
	}

	// Read the secrets the way a pod mounts them.
	for _, name := range []string{"controller.key", "acme.key", "acme.token"} {
		f.mount(name)
	}
	r := f.start(url)
	r.wait("leases on both hosts", func() bool { return r.seq("studio", 1) > 0 && r.seq("casa", 1) > 0 })
	r.settle()
	r.guests(0, 0)

	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := controllerCommand(bounded, []string{"run", f.save()}, io.Discard); err == nil || !strings.Contains(err.Error(), "another process holds") {
		t.Fatal("a second controller opened the same state:", err)
	}

	api.set(func() { api.queued = true })
	r.wait("one guest", func() bool { return len(r.drivers["studio"].guests) == 1 })
	r.settle()
	r.guests(1, 0)
	if g := r.drivers["studio"].guests[0]; g.Owner != 1 || g.Want != (supervisor.Job{Repo: 10, Run: 7, ID: 8, Attempt: 2, Profile: "standard"}) {
		t.Fatalf("guest %+v", g)
	}
	// The job has been queued since 2026-01-01.
	if r.line("acme/app run 7 job 8 is still queued") == "" {
		t.Fatal("the aging job was not reported")
	}
	// The refused owner gets no lease and delays nobody.
	if r.line(`"bea":{"error":"queue unknown`) == "" || r.seq("studio", 2) != 0 || r.seq("casa", 2) != 0 {
		t.Fatal("the owner with a refused credential was leased, or not reported")
	}

	// A failed read ends renewal at once, rather than repeating the last answer.
	api.set(func() { api.down = true })
	r.wait("the outage", func() bool { return r.line(`"acme":{"error":"queue unknown`) != "" })
	studio, casa := r.seq("studio", 1), r.seq("casa", 1)
	r.settle()
	if r.seq("studio", 1) != studio || r.seq("casa", 1) != casa {
		t.Fatal("leases were renewed without a readable queue")
	}
	api.set(func() { api.down = false })
	r.wait("renewal after the outage", func() bool { return r.seq("studio", 1) > studio })
	r.guests(1, 0)
	r.stop(syscall.SIGTERM)

	// The lock is free again and the offer survived the restart.
	r = f.start(url)
	r.wait("leases after a restart", func() bool { return r.line(`"held":1`) != "" })
	r.stop(os.Interrupt)
}

// Studio is taken for exclusive local work while it runs a job, then given back.
func TestControllerCommandMovesQueuedWorkWhileStudioIsDrained(t *testing.T) {
	f := newControllerFixture(t)
	api := &queueAPI{}
	ctx := context.Background()
	if err := controllerCommand(ctx, []string{"init", f.save()}, io.Discard); err != nil {
		t.Fatal(err)
	}
	r := f.start(api.serve(t))
	studio, casa := r.drivers["studio"], r.drivers["casa"]
	// Socket paths are limited to about 100 bytes, which t.TempDir can exceed.
	dir, err := os.MkdirTemp("", "zb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "drain.sock")
	server, err := localdrain.Listen(socket, r.hosts["studio"])
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve()
	t.Cleanup(func() { server.Close() })
	key := f.write("launcher.key", f.launcher.keyPEM, 0o400)
	drain := func(verb string) error {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return drainCommand(ctx, []string{verb, "studio", socket, key, "ai"}, io.Discard)
	}
	status := func() supervisor.Status {
		st, err := r.hosts["studio"].Status()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// pickUp queues a job, waits for the host's guest and has GitHub give it the job.
	pickUp := func(id int64, name string, h *guestHost) {
		t.Helper()
		api.set(func() { api.queued, api.job = true, id })
		r.wait("a "+name+" guest", func() bool { return len(h.guests) == 1 })
		if g := h.guests[0]; g.Want.ID != id {
			t.Fatalf("%s guest is for job %d, want %d", name, g.Want.ID, id)
		}
		api.set(func() { api.queued = false })
		h.job = &h.guests[0].Want
		r.wait("the job on "+name, func() bool {
			st, err := r.hosts[name].Status()
			return err == nil && len(st.Guests) == 1 && st.Guests[0].Running == h.job.Key(1)
		})
	}

	// Until both hosts have accepted a lease, only the other one is offered work.
	r.wait("leases on both hosts", func() bool { return r.seq("studio", 1) > 0 && r.seq("casa", 1) > 0 })
	r.settle()
	pickUp(8, "studio", studio)
	released := make(chan error, 1)
	go func() { released <- drain("acquire") }()
	// held asserts that Studio still carries the job's charge and gave no receipt.
	held := func(when string) {
		t.Helper()
		for range 3 { // longer than samples are backdated
			r.settle()
		}
		if st := status(); len(released) != 0 || st.Closed != "exclusive" || len(st.Guests) != 1 || len(studio.guests) != 1 {
			t.Fatalf("%s: %d receipts, %d guests, %+v", when, len(released), len(studio.guests), st)
		}
	}
	r.wait("the drain", func() bool { return status().Closed == "exclusive" })
	pickUp(9, "casa", casa)
	held("job running")
	if g := status().Guests[0]; !g.Live || g.Running != studio.job.Key(1) {
		t.Fatalf("the running job did not survive the drain: %+v", g)
	}
	// The guest stays listed after shutdown, so its charge stays too.
	studio.done = true
	r.wait("shutdown", func() bool { st := status(); return len(st.Guests) == 1 && !st.Guests[0].Live })
	held("guest still listed")
	studio.guests, studio.job, studio.done = nil, nil, false
	r.wait("the receipt", func() bool { return len(released) == 1 })
	if err := <-released; err != nil || len(status().Guests) != 0 {
		t.Fatalf("receipt: %v, %+v", err, status())
	}

	if err := drain("resume"); err != nil {
		t.Fatal(err)
	}
	r.wait("admission to reopen", func() bool { return status().Closed == "" })
	pickUp(10, "studio", studio)
	r.guests(1, 1)
	r.stop(syscall.SIGTERM)
}

func TestControllerCommandOffersNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		key      string
		value    any
		reported string
	}{
		"frozen for rollback": {"freeze", true, `"frozen":true`},
		// 2400 MiB is below the 2560 MiB slot, but above what Casa's overhead leaves.
		"more than Casa guarantees": {"job_memory_mib", 2400, "casa cannot guarantee 2400 MiB"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newControllerFixture(t)
			f.config[tt.key] = tt.value
			api := &queueAPI{}
			if err := controllerCommand(context.Background(), []string{"init", f.save()}, io.Discard); err != nil {
				t.Fatal(err)
			}
			r := f.start(api.serve(t))
			// Queue the job only once both hosts are connected.
			r.wait("leases on both hosts", func() bool { return r.seq("studio", 1) > 0 && r.seq("casa", 1) > 0 })
			api.set(func() { api.queued = true })
			r.wait("the report", func() bool { return r.line(tt.reported) != "" })
			r.settle()
			r.guests(0, 0)
			r.stop(syscall.SIGTERM)
		})
	}
}

func TestControllerCommandRejects(t *testing.T) {
	set := func(key string, value any) func(*controllerFixture) {
		return func(f *controllerFixture) { f.config[key] = value }
	}
	second := func(key string, value any) func(*controllerFixture) {
		return func(f *controllerFixture) { f.owner(1)[key] = value }
	}
	sameAsFirst := func(key string) func(*controllerFixture) {
		return func(f *controllerFixture) { f.owner(1)[key] = f.owner(0)[key] }
	}
	repo := func(key string, value any) func(*controllerFixture) {
		return func(f *controllerFixture) { f.owner(1)["repositories"].([]map[string]any)[0][key] = value }
	}
	chmod := func(name string, mode os.FileMode) func(*controllerFixture) {
		return func(f *controllerFixture) {
			if err := os.Chmod(f.path(name), mode); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	// casaOnly makes the fixture a valid Casa-only config, on the state that init
	// wrote for both hosts.
	casaOnly := func(change func(*controllerFixture)) func(*controllerFixture) {
		return func(f *controllerFixture) {
			f.config["casa_only"] = true
			f.config["hosts"] = map[string]string{"casa": f.path("casa.crt")}
			f.config["owners"] = f.config["owners"].([]map[string]any)[:1]
			delete(f.owner(0), "infrastructure_label")
			change(f)
		}
	}
	link := func(f *controllerFixture, from, to string) string {
		if err := os.Symlink(f.path(from), f.path(to)); err != nil {
			f.t.Fatal(err)
		}
		return f.path(to)
	}
	for name, tt := range map[string]struct {
		change func(*controllerFixture)
		want   string
	}{
		"not enabled":           {set("enabled", false), "disabled"},
		"unknown setting":       {set("token", "x"), "field token not found"},
		"all interfaces":        {set("listen", ":7443"), "private IP"},
		"IPv4 wildcard":         {set("listen", "0.0.0.0:7443"), "not a loopback or private"},
		"IPv6 wildcard":         {set("listen", "[::]:7443"), "not a loopback or private"},
		"public address":        {set("listen", "203.0.113.5:7443"), "not a loopback or private"},
		"mapped public address": {set("listen", "[::ffff:203.0.113.5]:7443"), "not a loopback or private"},
		"host name":             {set("listen", "localhost:7443"), "private IP"},
		"polling too often":     {set("poll_interval", "1s"), "poll_interval"},
		"polling too rarely":    {set("poll_interval", "1h"), "poll_interval"},
		"polling never":         {set("poll_interval", "0s"), "poll_interval"},
		"hosted label":          {set("label", "ubuntu-latest"), "label"},
		"default label":         {set("label", "self-hosted"), "label"},
		"one host":              {set("hosts", map[string]string{"studio": "/x"}), "hosts"},
		"profile above Casa":    {set("job_memory_mib", 2561), "cannot share the label"},
		"no profile size":       {set("job_memory_mib", 0), "cannot share the label"},
		"no owners":             {set("owners", []map[string]any{}), "one to 2"},
		"no infrastructure":     {func(f *controllerFixture) { delete(f.owner(0), "infrastructure_label") }, "infrastructure demand"},
		"repeated owner id":     {second("id", 1), "listed twice"},
		"repeated login":        {second("login", "ACME"), "listed twice"},
		"shared token file":     {sameAsFirst("token_file"), "own GitHub credential"},
		"shared signing key":    {sameAsFirst("signing_key"), "own key"},
		"shared repository":     {repo("id", 10), "own numeric id"},
		"another owner's repo":  {repo("name", "acme/app"), "must be named bea/NAME"},
		"repo path":             {repo("name", "bea/.."), "must be named"},
		"unreviewed repo":       {repo("workflows", map[string][]string{}), "reviewed workflows"},
		"abbreviated blob":      {repo("workflows", map[string][]string{".github/workflows/ci.yml": {"abc"}}), "blob SHAs"},
		"readable TLS key":      {chmod("controller.key", 0o640), "chmod 600"},
		"readable signing key":  {chmod("acme.key", 0o604), "chmod 600"},
		"readable token":        {chmod("acme.token", 0o644), "chmod 600"},
		"writable host pin":     {chmod("studio.crt", 0o666), "chmod go-w"},
		"two tokens in a file":  {func(f *controllerFixture) { f.write("bea.token", []byte("a b"), 0o600) }, "exactly one token"},
		"relative key":          {set("key", "controller.key"), "absolute"},
		"token as token_file":   {second("token_file", beaToken), "absolute"},
		"link to a readable key": {func(f *controllerFixture) {
			f.write("open.key", f.controller.keyPEM, 0o644)
			f.config["key"] = link(f, "open.key", "linked")
		}, "chmod 600"},
		"env IP and a literal": {set("listen_ip_from_env", true), "no listen"},
		"port without opt-in":  {set("listen_port", 7443), "goes with listen_ip_from_env"},
		"env IP without port": {func(f *controllerFixture) {
			delete(f.config, "listen")
			f.config["listen_ip_from_env"] = true
		}, "give listen_port"},
		"key that is a pipe":     {func(f *controllerFixture) { f.config["key"] = f.pipe() }, "regular file"},
		"host reuses controller": {func(f *controllerFixture) { f.write("casa.crt", f.controller.certPEM, 0o644) }, "own key"},
		"wrong TLS key":          {func(f *controllerFixture) { f.config["key"] = f.write("other", f.casa.keyPEM, 0o600) }, "certificate and key"},
		"relative state":         {set("state", "dispatch.json"), "clean absolute path"},
		"unclean state":          {func(f *controllerFixture) { f.config["state"] = f.dir + "/./dispatch.json" }, "clean absolute path"},
		"state behind a link": {func(f *controllerFixture) {
			f.config["state"] = filepath.Join(link(f, ".", "again"), "dispatch.json")
		}, "symlink"},
		"linked state": {func(f *controllerFixture) { f.config["state"] = link(f, "dispatch.json", "state-link") }, "regular file"},
		"state with two names": {func(f *controllerFixture) {
			if err := os.Link(f.path("dispatch.json"), f.path("state-copy")); err != nil {
				f.t.Fatal(err)
			}
		}, "no other name"},
		"shared state directory": {chmod(".", 0o770), "not be writable by others"},
		"writable state":         {chmod("dispatch.json", 0o620), "not writable by others"},
		"Studio's pin is gone": {func(f *controllerFixture) {
			f.config["hosts"] = map[string]string{"casa": f.path("casa.crt")}
		}, "each for studio and casa"},
		"Studio only with Casa": {set("studio_only", true), "exactly one certificate, for studio"},
		"Studio only without Studio": {func(f *controllerFixture) {
			f.config["studio_only"] = true
			delete(f.config["hosts"].(map[string]string), "studio")
		}, "exactly one certificate, for studio"},
		"conflicting modes": {casaOnly(set("studio_only", true)), "studio_only and casa_only conflict"},
		"Studio only counting infrastructure": {func(f *controllerFixture) {
			f.config["studio_only"] = true
			delete(f.config["hosts"].(map[string]string), "casa")
		}, "no infrastructure_label"},
		"Casa only on two-host state": {casaOnly(func(*controllerFixture) {}), "written with casa_only false"},
		"Casa only with Studio": {casaOnly(func(f *controllerFixture) {
			f.config["hosts"] = map[string]string{"casa": f.path("casa.crt"), "studio": f.path("studio.crt")}
		}), "exactly one certificate, for casa"},
		"Casa only without Casa": {casaOnly(func(f *controllerFixture) {
			f.config["hosts"] = map[string]string{"studio": f.path("studio.crt")}
		}), "exactly one certificate, for casa"},
		"Casa only counting infrastructure": {casaOnly(func(f *controllerFixture) {
			f.owner(0)["infrastructure_label"] = "casa-infra"
		}), "no infrastructure_label"},
		"Casa only for two repositories": {casaOnly(func(f *controllerFixture) {
			f.owner(0)["repositories"] = append(f.owner(0)["repositories"].([]map[string]any), map[string]any{"id": 11, "name": "acme/other",
				"workflows": map[string][]string{".github/workflows/ci.yml": {reviewedSHA}}})
		}), "one repository"},
		"Casa only for two owners": {func(f *controllerFixture) {
			both := f.config["owners"]
			casaOnly(func(*controllerFixture) {})(f)
			f.config["owners"] = both
		}, "one owner"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newControllerFixture(t)
			if err := controllerCommand(context.Background(), []string{"init", f.save()}, io.Discard); err != nil {
				t.Fatal(err)
			}
			tt.change(f)
			// A check that stopped working would otherwise serve forever.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := controllerCommand(ctx, []string{"run", f.save()}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "fixture-token") {
				t.Fatal("error carries a token")
			}
		})
	}
}

// A state written for settings run refuses would have to be removed by hand.
func TestControllerCommandInitRejectsBeforeWritingState(t *testing.T) {
	f := newControllerFixture(t)
	delete(f.owner(0), "infrastructure_label")
	err := controllerCommand(context.Background(), []string{"init", f.save()}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "infrastructure demand") {
		t.Fatal("init accepted a config without infrastructure demand:", err)
	}
	if _, err := os.Stat(f.path("dispatch.json")); !os.IsNotExist(err) {
		t.Fatal("init wrote state:", err)
	}
}

// envListen opts in to taking the listen IP from the environment.
func (f *controllerFixture) envListen() {
	delete(f.config, "listen")
	f.config["listen_ip_from_env"], f.config["listen_port"] = true, 0
}

func TestControllerCommandListenAddressFromEnvironment(t *testing.T) {
	const name = "ZEROBILL_CONTROLLER_LISTEN_IP"
	f := newControllerFixture(t)
	if err := controllerCommand(context.Background(), []string{"init", f.save()}, io.Discard); err != nil {
		t.Fatal(err)
	}

	f.envListen()
	for value, want := range map[string]string{
		"": "one private IP", "0.0.0.0": "not a loopback or private", "::": "not a loopback or private",
		"203.0.113.5": "not a loopback or private", "::ffff:203.0.113.5": "not a loopback or private",
		"fe80::1%lo0": "not a loopback or private", "localhost": "one private IP",
		"127.0.0.1:7443": "one private IP", "127.0.0.1 ": "one private IP",
	} {
		t.Setenv(name, value)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := controllerCommand(ctx, []string{"run", f.save()}, io.Discard)
		cancel()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want %q", value, err, want)
		}
	}
	os.Unsetenv(name) // t.Setenv above restores it
	if err := controllerCommand(context.Background(), []string{"run", f.save()}, io.Discard); err == nil || !strings.Contains(err.Error(), "one private IP") {
		t.Error("ran with the variable unset:", err)
	}

	url := (&queueAPI{}).serve(t)
	t.Setenv(name, "127.0.0.1")
	r := f.start(url)
	r.wait("leases from the environment's address", func() bool { return r.seq("studio", 1) > 0 })
	r.stop(syscall.SIGTERM)

	// Without the opt-in the variable changes nothing.
	delete(f.config, "listen_ip_from_env")
	delete(f.config, "listen_port")
	f.config["listen"] = "127.0.0.1:0"
	t.Setenv(name, "203.0.113.5")
	r = f.start(url)
	r.wait("leases from the literal address", func() bool { return r.seq("studio", 1) > 0 })
	r.stop(syscall.SIGTERM)
}

// mount moves a file behind the symlink layout of a mounted secret volume.
func (f *controllerFixture) mount(name string) {
	data := f.path("..data-" + name)
	for _, err := range []error{os.Mkdir(data, 0o700), os.Rename(f.path(name), filepath.Join(data, name)),
		os.Symlink(filepath.Join(filepath.Base(data), name), f.path(name))} {
		if err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *controllerFixture) pipe() string {
	if err := syscall.Mkfifo(f.path("pipe"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return f.path("pipe")
}
