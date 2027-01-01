package hostagent

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/registration"
)

const (
	ownerToken = "ghs-synthetic-acme"
	jitConfig  = "synthetic-jit-config"
)

var adminToken = "eyJhbGciOiJIUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4102444800}`)) + ".c2ln"

// gitHub plays, for acme/app, the repository REST API and the two services the
// pinned SDK calls to remove a runner. It accepts only the owner's token where
// GitHub would see it.
type gitHub struct {
	mu     sync.Mutex
	srv    *httptest.Server
	runner string   // the registered runner's name, "" for none
	worker string   // the runner GitHub gave the job to
	calls  []string // register, lookup, remove or forced
	refuse int      // the status a removal draws instead of happening
	hang   bool     // the runner is made and the answer never comes
	job    string   // the status of job 1 in run 100, "" for no run
}

func newGitHub(t *testing.T) *gitHub {
	const (
		repo   = "/repos/acme/app"
		agent  = "/tenant/_apis/distributedtask/pools/0/agents/101"
		bearer = "Bearer " + ownerToken
	)
	g := &gitHub{}
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		reply := func(status int, body any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(body)
		}
		runner := map[string]any{"id": 101, "name": g.runner, "status": "online", "busy": false,
			"labels": []map[string]any{{"name": "self-hosted"}, {"name": "Linux"}, {"name": "shared"}}}
		want := bearer
		switch {
		case r.URL.Path == "/api/v3/actions/runner-registration":
			want = "RemoteAuth registration"
		case strings.HasPrefix(r.URL.Path, "/tenant/"):
			want = "Bearer " + adminToken
		}
		if r.Header.Get("Authorization") != want {
			t.Errorf("%s %s: wrong credential", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET " + repo:
			reply(200, map[string]any{"id": 10, "full_name": "acme/app", "private": true, "visibility": "private",
				"owner": map[string]any{"id": 1}})
		case "GET " + repo + "/actions/runs":
			runs := []any{}
			if status := r.URL.Query().Get("status"); g.job != "" && (status == "" || status == g.job) {
				runs = append(runs, map[string]any{"id": 100, "run_attempt": 1, "status": g.job, "event": "push",
					"path": ".github/workflows/ci.yml", "head_sha": "abc", "head_repository": map[string]any{"id": 10}})
			}
			reply(200, map[string]any{"total_count": len(runs), "workflow_runs": runs})
		case "GET " + repo + "/actions/runs/100/jobs":
			job := map[string]any{"id": 1, "run_attempt": 1, "status": g.job, "labels": []string{"shared"},
				"created_at": "2026-01-01T00:00:00Z"}
			if g.job != "queued" {
				job["runner_id"], job["runner_name"] = 101, g.worker
			}
			reply(200, map[string]any{"total_count": 1, "jobs": []any{job}})
		case "GET " + repo + "/contents/.github/workflows/ci.yml":
			reply(200, map[string]any{"sha": strings.Repeat("a", 40)})
		case "GET /orgs/acme/repos":
			reply(200, []any{map[string]any{"full_name": "acme/app", "private": true, "owner": map[string]any{"login": "acme"}}})
		case "GET " + repo + "/actions/runners":
			list := []any{}
			if g.runner != "" {
				list = append(list, runner)
			}
			reply(200, map[string]any{"total_count": len(list), "runners": list})
		case "POST " + repo + "/actions/runners/generate-jitconfig":
			// Read whole, so that the server notices a caller that gives up.
			var body struct{ Name string }
			raw, err := io.ReadAll(r.Body)
			if err == nil {
				err = json.Unmarshal(raw, &body)
			}
			if err != nil {
				t.Error(err)
			}
			g.runner, runner["name"] = body.Name, body.Name
			g.calls = append(g.calls, "register")
			if g.hang {
				g.mu.Unlock()
				<-r.Context().Done()
				g.mu.Lock()
				return
			}
			reply(201, map[string]any{"runner": runner, "encoded_jit_config": jitConfig})
		case "POST /api/v3" + repo + "/actions/runners/registration-token":
			reply(201, map[string]any{"token": "registration"})
		case "POST /api/v3/actions/runner-registration":
			reply(200, map[string]any{"url": g.srv.URL + "/tenant/", "token": adminToken})
		case "GET " + agent:
			g.calls = append(g.calls, "lookup")
			reply(200, map[string]any{"id": 101, "name": g.runner})
		case "DELETE " + agent:
			g.calls = append(g.calls, "remove")
			if g.refuse != 0 {
				reply(g.refuse, map[string]any{"message": ownerToken + " " + adminToken})
				return
			}
			g.runner = ""
			w.WriteHeader(http.StatusNoContent)
		default:
			if r.Method == http.MethodDelete {
				g.calls = append(g.calls, "forced")
			}
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gitHub) set(change func(*gitHub)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g)
}

func (g *gitHub) count(call string) (n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.calls {
		if c == call {
			n++
		}
	}
	return n
}

// realDriver sets OpenGuests, the real guest driver, and points its GitHub
// requests at the synthetic one. The command runner stays the fake machine's.
func (d *deployment) realDriver() *gitHub {
	g := newGitHub(d.t)
	d.platform.Guests = func(dr Driver) (Guests, error) {
		for _, o := range dr.Registration.Owners {
			o.Collector.GH.BaseURL = g.srv.URL
		}
		dr.Registration.Web = g.srv.URL
		return OpenGuests(dr)
	}
	return g
}

// secondOwner adds another owner that is valid beside the first.
func (d *deployment) secondOwner() map[string]any {
	d.t.Helper()
	public, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		d.t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		d.t.Fatal(err)
	}
	o := map[string]any{"id": 2, "login": "beta", "repositories": repository(20, "beta/app"),
		"token_file":         d.write("second.token", []byte("ghs-synthetic-beta"), 0o600),
		"signing_public_key": d.write("second.pub", pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644)}
	d.config["owners"] = append(d.config["owners"].([]map[string]any), o)
	return o
}

// leased runs an initialized host until it has one idle listener for a leased
// job.
func (d *deployment) leased(g *gitHub) (*Config, *lines, func() error) {
	d.t.Helper()
	c := d.load()
	if err := c.Init(d.platform); err != nil {
		d.t.Fatal(err)
	}
	d.watchdog()
	out, stop := d.serve(c)
	d.warm()
	d.wait("an open host", func() bool { st := d.status(); return st.Boot == "boot-1" && st.Closed == "" })
	if err := d.send(1, 20*time.Second); err != nil {
		d.t.Fatal(err)
	}
	d.wait("a listener", func() bool { return d.m.is(func() bool { return d.m.active }) && g.count("register") == 1 })
	d.wait("an idle guest", func() bool {
		st := d.status()
		return len(st.Guests) == 1 && st.Guests[0].Live && st.Guests[0].Listening != ""
	})
	return c, out, stop
}

// secretFree requires that no credential or registration reached the output or
// the state directory.
func (d *deployment) secretFree(out string) {
	d.t.Helper()
	entries, err := os.ReadDir(d.state)
	if err != nil {
		d.t.Fatal(err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(d.state, e.Name()))
		// The watchdog replaces its heartbeat through a temporary file.
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			d.t.Fatal(err)
		}
		out += string(raw)
	}
	for _, secret := range []string{ownerToken, adminToken, jitConfig} {
		if strings.Contains(out, secret) {
			d.t.Fatalf("the output or the state holds %q", secret)
		}
	}
}

// TestGuestDriver follows one leased job through the real driver: a registration
// with the owner's token, one listener, a drain that removes it through the SDK
// with the same token and a slot released only with its memory.
func TestGuestDriver(t *testing.T) {
	d := newDeployment(t)
	g := d.realDriver()
	_, out, stop := d.leased(g)

	credential := filepath.Join(d.dir, "jit", unit+".jit")
	if raw, err := os.ReadFile(credential); err != nil || string(raw) != jitConfig {
		t.Fatalf("credential %q: %v", raw, err)
	}
	if err := d.drain(refused); err == nil {
		t.Fatal("receipt while the memory is still held")
	}
	// The unit is asked to stop again while its control group holds memory.
	if got := d.commands(); len(got) < 2 || got[0] != "start" || slices.ContainsFunc(got[1:], func(c string) bool { return c != "stop" }) {
		t.Fatalf("commands %v", got)
	}
	d.m.set(func() { d.m.held = false })
	if err := d.drain(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if st := d.status(); len(st.Guests) != 0 {
		t.Fatalf("still charged: %+v", st)
	}
	if _, err := os.Lstat(credential); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("credential left behind: %v", err)
	}
	if g.count("remove") != 1 || g.count("forced") != 0 {
		t.Fatalf("GitHub saw %v", g.calls)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	d.secretFree(out.String())
}

// control plays the far end of a slot's control socket on the fake machine: it
// starts the unit, and answers closed once the unit and its memory are gone.
func (d *deployment) control(socket string) (requests func() []string) {
	d.t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		d.t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			raw, err := io.ReadAll(conn)
			if err != nil {
				d.t.Error(err)
			}
			mu.Lock()
			got = append(got, string(raw))
			mu.Unlock()
			start, reply := strings.HasPrefix(string(raw), "start "), "closed\n"
			if start {
				reply = "started\n"
			}
			d.m.set(func() { d.m.active, d.m.held = start, start })
			_, _ = io.WriteString(conn, reply)
			conn.Close()
		}
	}()
	d.t.Cleanup(func() { listener.Close(); <-done })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

// A slot's control passes from the config through OpenGuests to the adapter,
// which starts and releases the unit through that socket, never systemctl.
func TestGuestDriverUsesTheSlotsControl(t *testing.T) {
	d := newDeployment(t)
	socket := filepath.Join(d.dir, "control.sock")
	d.config["slots"] = []map[string]any{{"unit": unit, "profile": "linux", "control": socket}}
	requests := d.control(socket)
	g := d.realDriver()
	_, _, stop := d.leased(g)

	if err := d.drain(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if st := d.status(); len(st.Guests) != 0 {
		t.Fatalf("still charged: %+v", st)
	}
	if got := requests(); !slices.Equal(got, []string{"start zb-1\n", "release zb-1\n"}) || len(d.commands()) != 0 {
		t.Fatalf("control saw %q, systemctl %v", got, d.commands())
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// A removal the SDK does not confirm keeps the guest, also across restarts, and
// nothing falls back to the forced REST DELETE.
func TestGuestDriverKeepsAnUnconfirmedGuestAcrossRestarts(t *testing.T) {
	d := newDeployment(t)
	g := d.realDriver()
	c, out, stop := d.leased(g)
	g.set(func(g *gitHub) { g.refuse = http.StatusInternalServerError })

	all := ""
	for range 2 {
		if err := d.drain(refused); err == nil {
			t.Fatal("receipt without a confirmed removal")
		}
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		all += out.String()
		out, stop = d.serve(c)
		d.warm()
	}
	if err := d.drain(refused); err == nil {
		t.Fatal("receipt without a confirmed removal")
	}
	if got := d.commands(); !slices.Equal(got, []string{"start"}) || g.count("remove") < 3 || g.count("forced") != 0 {
		t.Fatalf("commands %v, GitHub saw %v", got, g.calls)
	}

	g.set(func(g *gitHub) { g.refuse = 0 })
	d.wait("a stop", func() bool { return slices.Contains(d.commands(), "stop") })
	d.m.set(func() { d.m.held = false })
	if err := d.drain(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if g.count("forced") != 0 {
		t.Fatalf("GitHub saw %v", g.calls)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	d.secretFree(all + out.String())
}

// Shutting down during a registration ends the launch before the records are
// released. GitHub may have made the runner, so the slot stays charged, no unit
// starts and nothing removes what cannot be proved ours.
func TestGuestDriverShutdownDuringRegistration(t *testing.T) {
	d := newDeployment(t)
	g := d.realDriver()
	g.hang = true
	c := d.load()
	if err := c.Init(d.platform); err != nil {
		t.Fatal(err)
	}
	d.watchdog()
	out, stop := d.serve(c)
	d.warm()
	d.wait("an open host", func() bool { st := d.status(); return st.Boot == "boot-1" && st.Closed == "" })
	if err := d.send(1, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	d.wait("a registration", func() bool { return g.count("register") == 1 })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	all := out.String()

	g.set(func(g *gitHub) { g.hang = false })
	out, stop = d.serve(c)
	d.warm()
	if err := d.drain(refused); err == nil {
		t.Fatal("receipt while a runner of unknown origin is listed")
	}
	if st := d.status(); len(st.Guests) != 1 {
		t.Fatalf("charge dropped: %+v", st)
	}
	if got := d.commands(); len(got) != 0 || g.count("register") != 1 || g.count("remove")+g.count("forced") != 0 {
		t.Fatalf("commands %v, GitHub saw %v", got, g.calls)
	}
	// Once the operator removes that runner in GitHub, the slot is released.
	g.set(func(g *gitHub) { g.runner = "" })
	d.wait("release", func() bool { return len(d.status().Guests) == 0 })
	if got := d.commands(); len(got) != 0 || g.count("remove")+g.count("forced") != 0 {
		t.Fatalf("commands %v, GitHub saw %v", got, g.calls)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	d.secretFree(all + out.String())
}

// A driver that cannot take every record takes none, and a missing registrar
// record is never made up.
func TestGuestDriverNeedsEveryRecord(t *testing.T) {
	d := newDeployment(t)
	g := d.realDriver()
	c := d.load()
	if err := c.Init(d.platform); err != nil {
		t.Fatal(err)
	}
	runners, slots := filepath.Join(d.state, runnersFile), filepath.Join(d.state, slotsFile)
	refuses := func() {
		t.Helper()
		bounded, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := c.Serve(bounded, io.Discard, d.platform); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ran without a record: %v", err)
		}
	}

	// A state directory from before the registrar had a record.
	if err := os.Remove(runners); err != nil {
		t.Fatal(err)
	}
	refuses()
	if err := c.Init(d.platform); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("init replaced state: %v", err)
	}
	if _, err := os.Lstat(runners); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("made up a registrar record: %v", err)
	}

	// The registrar opens and the adapter cannot.
	if err := errors.Join(registration.Init(runners), os.Remove(slots)); err != nil {
		t.Fatal(err)
	}
	refuses()
	if err := linuxhost.Init(slots); err != nil {
		t.Fatal(err)
	}

	// Both locks were given back, and a second writer gets neither.
	_, stop := d.serve(c)
	bounded, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Serve(bounded, io.Discard, d.platform); err == nil || !strings.Contains(err.Error(), "another process holds "+runners) {
		t.Fatalf("second writer: %v", err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if got := d.commands(); len(got) != 0 || len(g.calls) != 0 {
		t.Fatalf("commands %v, GitHub saw %v", got, g.calls)
	}
}

// Every owner registers and removes with its own token, and the driver accepts
// two of them.
func TestGuestDriverGivesEveryOwnerItsOwnToken(t *testing.T) {
	d := newDeployment(t)
	d.secondOwner()
	d.realDriver()
	var got Driver
	open := d.platform.Guests
	d.platform.Guests = func(dr Driver) (Guests, error) {
		got = dr
		return open(dr)
	}
	c := d.load()
	if err := c.Init(d.platform); err != nil {
		t.Fatal(err)
	}
	_, stop := d.serve(c)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	owners := got.Registration.Owners
	if len(owners) != 2 || got.Registration.Withdrawal[1] != ownerToken || got.Registration.Withdrawal[2] != "ghs-synthetic-beta" ||
		owners[0].Collector.GH == owners[1].Collector.GH || got.Guests.Repos[2][0] != 20 || owners[1].Scope.Repos[0].Name != "beta/app" {
		t.Fatalf("owners %+v, repositories %v", owners, got.Guests.Repos)
	}
}

type idleMeter struct{}

func (idleMeter) Sample(context.Context) (linuxhost.Sample, error) {
	return linuxhost.Sample{At: time.Now(), Boot: "boot-1"}, nil
}

// Instance slots look for Lima's autostart entries where Lima writes them.
func TestGuestDriverSeesLimaAutostart(t *testing.T) {
	d := newDeployment(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	delete(d.config, "systemctl")
	delete(d.config, "credential_dir")
	d.config["limactl"], d.config["lima_base"] = "/usr/local/bin/limactl", "zerobill-base"
	d.config["slots"] = []map[string]any{{"instance": "zerobill-test-slot", "profile": "linux"}}
	d.config["calibration"].(map[string]any)["disk_mbps"] = map[string]any{"elevated": 100, "severe": 500}
	d.platform.OS = "darwin"
	captured := errors.New("captured")
	var driver Driver
	d.platform.Guests = func(dr Driver) (Guests, error) {
		driver = dr
		return nil, captured
	}
	c := d.load()
	if err := c.Init(d.platform); err != nil {
		t.Fatal(err)
	}
	if err := c.Serve(context.Background(), io.Discard, d.platform); !errors.Is(err, captured) {
		t.Fatal(err)
	}
	// Nothing below asks GitHub; should that change, it must not leave the machine.
	for _, o := range driver.Registration.Owners {
		o.Collector.GH.BaseURL = "http://127.0.0.1:1"
	}
	driver.Registration.Web = "http://127.0.0.1:1"
	driver.Meter = idleMeter{}
	driver.Run = func(context.Context, []byte, string, ...string) ([]byte, error) { return nil, nil }
	guests, err := OpenGuests(driver)
	if err != nil {
		t.Fatal(err)
	}
	defer guests.Close()
	autostart := func() bool {
		o, err := guests.Observe(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return o.Autostart
	}
	if autostart() {
		t.Fatal("autostart without an entry")
	}
	agents := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agents, "io.lima-vm.autostart.zerobill-test-slot.plist"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !autostart() {
		t.Fatal("missed Lima's autostart entry")
	}
}
