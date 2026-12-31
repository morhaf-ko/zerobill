package hostagent

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/control"
	"github.com/morhaf-ko/zerobill/internal/controller"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
	"gopkg.in/yaml.v3"
)

// emptyHost is a healthy host that must be given no guest.
type emptyHost struct{ t *testing.T }

func (emptyHost) Observe(context.Context) (supervisor.Observation, error) {
	// A sample dated after the tick that reads it is rejected as stale.
	now := time.Now().Add(-time.Second)
	return supervisor.Observation{At: now, Watchdog: now, Boot: "studio-boot", AvailableMiB: 1 << 16, CPUs: 16,
		ServiceLatency: time.Millisecond, Complete: true}, nil
}
func (emptyHost) Verify(context.Context, int64, int64) error { return nil }
func (h emptyHost) Start(context.Context, supervisor.Guest) error {
	h.t.Error("the drained Studio was given a guest")
	return errors.New("drained")
}
func (emptyHost) Withdraw(context.Context, string) (bool, error) { return false, nil }
func (emptyHost) Destroy(context.Context, string) error          { return nil }

// drainedStudio answers the controller as Studio and is drained before anything
// is queued.
func (d *deployment) drainedStudio(ctx context.Context, address string, studio tls.Certificate, ownCert *x509.Certificate) {
	d.t.Helper()
	ledger := filepath.Join(d.dir, "studio.json")
	if err := supervisor.Init(ledger); err != nil {
		d.t.Fatal(err)
	}
	sup, err := supervisor.Open(supervisor.Config{Host: "studio", Launcher: d.launcher.Public().(ed25519.PublicKey),
		Owners:   map[int64]supervisor.Owner{1: {Key: d.key.Public().(ed25519.PublicKey), Repos: []int64{10}}},
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}},
		Linux:    3, OSMarginMiB: 2048, ServiceLimit: time.Second, ServiceRecover: time.Second}, ledger, emptyHost{d.t})
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { sup.Close() })
	agent, err := control.NewAgent(address, studio, ownCert, sup)
	if err != nil {
		d.t.Fatal(err)
	}
	go agent.Run(ctx, func(error) {})
	go func() {
		for ctx.Err() == nil {
			_, _ = sup.Tick(ctx, time.Now())
			time.Sleep(pace)
		}
	}()
	d.wait("Studio's sample", func() bool { st, err := sup.Status(); return err == nil && st.Boot != "" })
	drain, sig, err := supervisor.SignDrain(d.launcher, supervisor.DrainRequest{Host: "studio", Boot: "studio-boot",
		Holder: "ai", Seq: 1, Expires: time.Now().Add(supervisor.MaxLease)})
	if err != nil {
		d.t.Fatal(err)
	}
	if err := sup.Drain(time.Now(), drain, sig); err != nil {
		d.t.Fatal(err)
	}
}

// TestOneQueuedJobRunsOnCasaWhileStudioIsDrained joins the real controller to a
// Casa host that sets start_guests: queue, signed lease, registration, start,
// the job GitHub assigned, its end and an empty slot. Studio reports its
// guarantee and is drained. Only GitHub and the machine are fakes.
func TestOneQueuedJobRunsOnCasaWhileStudioIsDrained(t *testing.T) { oneQueuedJob(t, false) }

// TestOneQueuedJobRunsWithOnlyCasaPinned takes the same path with casa_only for a
// personal account. There is no Studio, and the fake GitHub fails the test if
// anything lists the account's repositories.
func TestOneQueuedJobRunsWithOnlyCasaPinned(t *testing.T) { oneQueuedJob(t, true) }

func oneQueuedJob(t *testing.T, casaOnly bool) {
	const job = "1/10/100/1/1"
	d := newDeployment(t)
	g := d.realDriver()
	socket := filepath.Join(d.dir, "control.sock")
	d.config["slots"] = []map[string]any{{"unit": unit, "profile": "linux", "control": socket}}
	requests := d.control(socket)

	block := func(kind string, raw []byte) []byte { return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: raw}) }
	private := func(name string, key any) string {
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return d.write(name, block("PRIVATE KEY", der), 0o600)
	}
	own, ownCert := identity(t)
	studio, studioCert := identity(t)
	certificate := d.write("live-controller.crt", block("CERTIFICATE", ownCert.Raw), 0o644)
	config := map[string]any{
		"enabled": true, "writer": "controller-1", "listen": "127.0.0.1:0", "state": filepath.Join(d.dir, "dispatch.json"),
		"certificate": certificate, "key": private("controller.key", own.PrivateKey),
		"hosts": map[string]string{"casa": filepath.Join(d.dir, "host.crt"),
			"studio": d.write("studio.crt", block("CERTIFICATE", studioCert.Raw), 0o644)},
		"label": "shared", "profile": "linux", "job_memory_mib": 2304,
		"owners": []map[string]any{{"id": 1, "login": "acme", "organization": true, "infrastructure_label": "infra",
			"token_file": filepath.Join(d.dir, "owner.token"), "signing_key": private("lease.key", d.key),
			"repositories": repository(10, "acme/app")}},
	}
	if casaOnly {
		config["casa_only"] = true
		delete(config["hosts"].(map[string]string), "studio")
		owner := config["owners"].([]map[string]any)[0]
		owner["organization"] = false
		delete(owner, "infrastructure_label")
	}
	raw, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	c, err := controller.Load(d.write("controller.yaml", raw, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Init(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	offers, done := &lines{}, make(chan error, 1)
	go func() {
		done <- c.Run(ctx, offers, controller.Options{API: g.srv.URL, Interval: 50 * time.Millisecond})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("controller: %v", err)
		}
	})
	var address []string
	d.wait("the controller", func() bool {
		address = regexp.MustCompile(`"address":"([^"]+)"`).FindStringSubmatch(offers.String())
		return address != nil
	})
	d.config["controller"], d.config["controller_certificate"] = address[1], certificate

	if !casaOnly {
		d.drainedStudio(ctx, address[1], studio, ownCert)
	}

	host := d.load()
	if err := host.Init(d.platform); err != nil {
		t.Fatal(err)
	}
	d.watchdog()
	out, stop := d.serve(host)
	d.warm()
	state := func(name string) string {
		raw, err := os.ReadFile(filepath.Join(d.state, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	g.set(func(g *gitHub) { g.job = "queued" })
	d.wait("a listener", func() bool { return d.m.is(func() bool { return d.m.active }) && g.count("register") == 1 })
	// The controller reports an offer after sending it, so the listener can be first.
	d.wait("the offer to Casa", func() bool { return strings.Contains(offers.String(), `"offers":{"`+job+`":"casa"}`) })
	// GitHub gives the listener the job. The host must learn it from GitHub.
	g.set(func(g *gitHub) { g.job, g.worker = "in_progress", g.runner })
	d.wait("the job on Casa", func() bool {
		return strings.Contains(state(ledgerFile), `"Actual":{"repo":10,"run":100,"id":1,"attempt":1,"profile":"linux"},"Phase":"assigned"`)
	})
	if got := requests(); !slices.Equal(got, []string{"start zb-1\n"}) {
		t.Fatalf("control saw %q while the job runs", got)
	}

	// The job ends, GitHub drops its one-job runner and the unit exits.
	g.set(func(g *gitHub) { g.job, g.runner = "completed", "" })
	d.m.set(func() { d.m.active, d.m.held = false, false })
	d.wait("an empty slot", func() bool { return !strings.Contains(state(slotsFile), "zb-1") })
	d.wait("an empty ledger", func() bool { return !strings.Contains(state(ledgerFile), "zb-1") })
	d.wait("nothing held", func() bool {
		all := strings.Split(strings.TrimSpace(offers.String()), "\n")
		return strings.Contains(all[len(all)-1], `"held":0,"unreadable_hosts":0`)
	})
	if _, err := os.Lstat(filepath.Join(d.dir, "jit", unit+".jit")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("credential left behind: %v", err)
	}
	if got := requests(); !slices.Equal(got, []string{"start zb-1\n", "release zb-1\n"}) || len(d.commands()) != 0 {
		t.Fatalf("control saw %q, systemctl %v", got, d.commands())
	}
	if g.count("register") != 1 || g.count("forced") != 0 {
		t.Fatalf("GitHub saw %v", g.calls)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	d.secretFree(out.String())
}
