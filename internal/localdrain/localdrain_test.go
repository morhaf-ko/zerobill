package localdrain

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// fixture is a host kept in memory. It samples on the real clock at the start of
// each tick: the supervisor rejects a sample newer than the tick's time.
type fixture struct {
	mu        sync.Mutex
	boot      string
	at        time.Time
	guests    map[string]supervisor.GuestState
	destroyed []string
	spoil     func(*supervisor.Observation) error // damages the next samples
}

func (f *fixture) Observe(context.Context) (supervisor.Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := supervisor.Observation{At: f.at, Watchdog: f.at, Boot: f.boot, AvailableMiB: 16384, CPUs: 8,
		ServiceLatency: time.Millisecond, Complete: true}
	for _, name := range slices.Sorted(maps.Keys(f.guests)) {
		o.Guests = append(o.Guests, f.guests[name])
	}
	if f.spoil != nil {
		return o, f.spoil(&o)
	}
	return o, nil
}

func (f *fixture) Verify(context.Context, int64, int64) error { return nil }

func (f *fixture) Start(_ context.Context, g supervisor.Guest) error {
	f.change(func() { f.guests[g.Name] = supervisor.GuestState{Name: g.Name, Ready: true} })
	return nil
}

func (f *fixture) Withdraw(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g := f.guests[name]
	return g.Job != nil && !g.Done, nil
}

func (f *fixture) Destroy(_ context.Context, name string) error {
	f.change(func() {
		f.destroyed = append(f.destroyed, name)
		delete(f.guests, name)
	})
	return nil
}

func (f *fixture) change(do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do()
}

func key(b byte) ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = b
	return ed25519.NewKeyFromSeed(seed)
}

var owner, launcher = key(1), key(9)

func public(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

// host is a real supervisor on a real ledger behind a real socket, ticking.
type host struct {
	t      *testing.T
	fix    *fixture
	ledger string
	socket string
	sup    *supervisor.Supervisor
	server *Server
	seq    uint64
	halt   func()
}

func socketDir(t *testing.T) string {
	t.Helper()
	// Socket paths are limited to about 100 bytes, which t.TempDir can exceed.
	dir, err := os.MkdirTemp("", "zb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newHost(t *testing.T) *host {
	t.Helper()
	h := &host{t: t, ledger: filepath.Join(t.TempDir(), "ledger.json"), socket: filepath.Join(socketDir(t), "drain.sock"),
		fix: &fixture{boot: "boot-1", guests: map[string]supervisor.GuestState{}}}
	if err := supervisor.Init(h.ledger); err != nil {
		t.Fatal(err)
	}
	h.start()
	t.Cleanup(h.stop)
	return h
}

func (h *host) start() {
	h.t.Helper()
	sup, err := supervisor.Open(supervisor.Config{
		Host:     "studio",
		Owners:   map[int64]supervisor.Owner{1: {Key: public(owner), Repos: []int64{10}}},
		Launcher: public(launcher),
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}},
		Linux:    2, OSMarginMiB: 2048, ServiceLimit: 100 * time.Millisecond, ServiceRecover: 50 * time.Millisecond,
	}, h.ledger, h.fix)
	if err != nil {
		h.t.Fatal(err)
	}
	server, err := Listen(h.socket, sup)
	if err != nil {
		h.t.Fatal(err)
	}
	served, quit, done := make(chan error, 1), make(chan struct{}), make(chan struct{})
	go func() { served <- server.Serve() }()
	go func() {
		defer close(done)
		for {
			now := time.Now()
			h.fix.change(func() { h.fix.at = now })
			if _, err := sup.Tick(context.Background(), now); err != nil {
				h.t.Error(err)
				return
			}
			select {
			case <-quit:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	h.sup, h.server = sup, server
	h.halt = sync.OnceFunc(func() {
		close(quit)
		<-done
		server.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			h.t.Error(err)
		}
		sup.Close()
	})
}

func (h *host) stop() { h.halt() }

func (h *host) client() *Client {
	return &Client{Socket: h.socket, Host: "studio", Key: launcher, poll: 5 * time.Millisecond}
}

// patient bounds a call that is expected to succeed. Ledger writes sync to
// disk, which is slow on a busy machine.
const patient = 20 * time.Second

// eventually polls until ok, so no test depends on how fast ticks run.
func (h *host) eventually(what string, ok func() bool) {
	h.t.Helper()
	for end := time.Now().Add(patient); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			h.t.Fatal("never:", what)
		}
	}
}

func (h *host) guests() (n int) {
	h.fix.change(func() { n = len(h.fix.guests) })
	return n
}

// demand offers one queued job, as the controller would.
func (h *host) demand(id int64) {
	h.t.Helper()
	h.seq++
	raw, sig, err := supervisor.SignLease(owner, supervisor.Lease{Owner: 1, Host: "studio", Boot: "boot-1", Writer: "controller",
		Seq: h.seq, Expires: time.Now().Add(supervisor.MaxLease), Limit: 2, JobMemoryMiB: 512,
		Jobs: []supervisor.Job{{Repo: 10, Run: 100, ID: id, Attempt: 1, Profile: "linux"}}})
	if err != nil {
		h.t.Fatal(err)
	}
	h.eventually("lease accepted", func() bool {
		err := h.sup.Accept(time.Now(), raw, sig)
		return err == nil
	})
}

// runJob leaves one guest with an assigned job.
func (h *host) runJob() {
	h.t.Helper()
	h.demand(1)
	h.eventually("guest started", func() bool { return h.guests() == 1 })
	h.fix.change(func() {
		g := h.fix.guests["zb-1"]
		g.Job = &supervisor.Job{Repo: 10, Run: 100, ID: 1, Attempt: 1}
		h.fix.guests["zb-1"] = g
	})
	h.eventually("job seen", func() bool {
		st, err := h.sup.Status()
		return err == nil && len(st.Guests) == 1 && st.Guests[0].Running != ""
	})
}

func (h *host) finishJob() {
	h.fix.change(func() {
		g := h.fix.guests["zb-1"]
		g.Done = true
		h.fix.guests["zb-1"] = g
	})
}

func (h *host) untouched() {
	h.t.Helper()
	h.fix.change(func() {
		if len(h.fix.guests) != 1 || len(h.fix.destroyed) != 0 {
			h.t.Fatalf("running job touched: %v destroyed %v", h.fix.guests, h.fix.destroyed)
		}
	})
}

func (h *host) state(holder string) state {
	h.t.Helper()
	st, err := h.client().state(context.Background(), holder)
	if err != nil {
		h.t.Fatal(err)
	}
	return st
}

func (h *host) closed() string {
	h.t.Helper()
	st, err := h.sup.Status()
	if err != nil {
		h.t.Fatal(err)
	}
	return st.Closed
}

func within(d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	time.AfterFunc(d+time.Second, cancel)
	return ctx
}

func TestDrainWaitsForTheRunningJobAndResumeReopens(t *testing.T) {
	h := newHost(t)
	h.runJob()
	c, released := h.client(), make(chan error, 1)
	go func() { released <- c.Drain(within(patient), "ai") }()
	h.eventually("drain held", func() bool { return h.state("ai").Held })
	select {
	case err := <-released:
		t.Fatal("returned during a job:", err)
	case <-time.After(100 * time.Millisecond):
	}
	h.untouched()

	h.finishJob()
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if h.guests() != 0 || h.closed() != "exclusive" {
		t.Fatal(h.guests(), h.closed())
	}
	h.demand(2)
	time.Sleep(50 * time.Millisecond)
	if h.guests() != 0 {
		t.Fatal("started a guest during the drain")
	}
	if err := c.Resume(within(patient), "ai"); err != nil {
		t.Fatal(err)
	}
	h.eventually("admission reopened", func() bool { return h.guests() == 1 })
}

func TestNoReceiptWithoutFreshCompleteEvidence(t *testing.T) {
	frozen := time.Now()
	for name, spoil := range map[string]func(*supervisor.Observation) error{
		"stale sample":         func(o *supervisor.Observation) error { o.At = o.At.Add(-time.Minute); return nil },
		"sample from before":   func(o *supervisor.Observation) error { o.At = frozen; return nil },
		"observation fails":    func(*supervisor.Observation) error { return errors.New("synthetic") },
		"incomplete inventory": func(o *supervisor.Observation) error { o.Complete = false; return nil },
		"invalid memory":       func(o *supervisor.Observation) error { o.AvailableMiB = -1; return nil },
		"competing autostart":  func(o *supervisor.Observation) error { o.Autostart = true; return nil },
		"unaccounted guest":    func(o *supervisor.Observation) error { o.Guests = []supervisor.GuestState{{Name: "other"}}; return nil },
		"unattributable resident": func(o *supervisor.Observation) error {
			o.Guests = []supervisor.GuestState{{Name: "zb-9", ResidentMiB: -1}}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost(t)
			frozen = time.Now()
			h.fix.change(func() { h.fix.spoil = spoil })
			if name == "sample from before" {
				// Let a tick record the empty host before the drain arrives.
				h.eventually("sampled", func() bool { return h.state("ai").Boot != "" })
			}
			if name == "observation fails" || name == "stale sample" || name == "invalid memory" {
				h.fix.change(func() { h.fix.spoil = nil })
				h.eventually("boot known", func() bool { return h.state("ai").Boot != "" })
				h.fix.change(func() { h.fix.spoil = spoil })
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			released := make(chan error, 1)
			go func() { released <- h.client().Drain(ctx, "ai") }()
			h.eventually("drain held", func() bool { return h.state("ai").Held })
			select {
			case err := <-released:
				t.Fatal("receipt or early error:", err)
			case <-time.After(200 * time.Millisecond):
			}
			cancel()
			if err := <-released; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			h.fix.change(func() { h.fix.spoil = nil })
			if err := h.client().Drain(within(patient), "ai"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOverlappingHolders(t *testing.T) {
	h := newHost(t)
	c := h.client()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if err := c.Drain(within(patient), fmt.Sprint("render-", i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i := range 7 {
		if err := c.Resume(within(patient), fmt.Sprint("render-", i)); err != nil {
			t.Fatal(err)
		}
	}
	h.demand(1)
	time.Sleep(50 * time.Millisecond)
	if h.closed() != "exclusive" || h.guests() != 0 || !h.state("render-7").Released || h.state("render-0").Released {
		t.Fatal(h.closed(), h.guests())
	}
	if err := c.Resume(within(patient), "render-7"); err != nil {
		t.Fatal(err)
	}
	h.eventually("admission reopened", func() bool { return h.guests() == 1 })
}

func TestUnauthorizedRequestsChangeNothing(t *testing.T) {
	h := newHost(t)
	for name, change := range map[string]func(*Client){
		"owner key":   func(c *Client) { c.Key = owner },
		"unknown key": func(c *Client) { c.Key = key(7) },
		"no key":      func(c *Client) { c.Key = nil },
		"other host":  func(c *Client) { c.Host = "casa" },
	} {
		c := h.client()
		change(c)
		if err := c.Drain(within(patient), "ai"); err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if st := h.state("ai"); st.Held || st.Seq != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestSocketAndItsDirectoryStayPrivate(t *testing.T) {
	h := newHost(t)
	info, err := os.Lstat(h.socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode(), err)
	}
	if _, err := Listen(h.socket, h.sup); err == nil {
		t.Fatal("a second server took the socket")
	}
	dir := filepath.Dir(h.socket)
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := h.client().Drain(within(patient), "ai"); err == nil || !strings.Contains(err.Error(), "0700") {
		t.Fatal("trusted a shared directory:", err)
	}
	if _, err := Listen(filepath.Join(dir, "other.sock"), h.sup); err == nil {
		t.Fatal("listened in a shared directory")
	}

	other := filepath.Join(socketDir(t), "file")
	if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(other, h.sup); err == nil {
		t.Fatal("replaced a file")
	}
	if raw, err := os.ReadFile(other); err != nil || string(raw) != "keep" {
		t.Fatal(string(raw), err)
	}

	// A crashed server leaves its socket behind.
	stale := filepath.Join(socketDir(t), "drain.sock")
	l, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	server, err := Listen(stale, h.sup)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("socket left behind:", err)
	}
}

// post sends raw bytes as a launcher would, and returns the server's answer.
func (h *host) post(body string) string {
	h.t.Helper()
	_, err := h.client().call(context.Background(), http.MethodPost, "/drain", []byte(body))
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestDrainAndReplayDefenseSurviveRestart(t *testing.T) {
	h := newHost(t)
	h.eventually("boot known", func() bool { return h.state("ai").Boot != "" })
	raw, sig, err := supervisor.SignDrain(launcher, supervisor.DrainRequest{Host: "studio", Boot: "boot-1", Holder: "ai",
		Seq: 1, Expires: time.Now().Add(supervisor.MaxLease)})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(message{raw, sig})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.post(string(body)); got != "" {
		t.Fatal(got)
	}
	if got := h.post(string(body)); !strings.Contains(got, "replayed") {
		t.Fatal(got)
	}

	h.stop()
	if err := h.client().Resume(within(patient), "ai"); err == nil {
		t.Fatal("resumed with no supervisor")
	}
	h.start()
	h.eventually("boot known", func() bool { return h.state("ai").Boot != "" })
	if st := h.state("ai"); !st.Held || h.closed() != "exclusive" {
		t.Fatalf("drain lost: %+v", st)
	}
	if err := h.client().Drain(within(patient), "ai"); err != nil {
		t.Fatal(err)
	}
	if err := h.client().Resume(within(patient), "ai"); err != nil {
		t.Fatal(err)
	}
	h.stop()
	h.start()
	h.eventually("boot known", func() bool { return h.state("ai").Boot != "" })
	if got := h.post(string(body)); !strings.Contains(got, "replayed") || h.state("ai").Held {
		t.Fatal("replayed an old drain:", got)
	}
}

func TestRebootDuringTheWaitIsNotAReceipt(t *testing.T) {
	h := newHost(t)
	h.runJob()
	released := make(chan error, 1)
	go func() { released <- h.client().Drain(within(patient), "ai") }()
	h.eventually("drain held", func() bool { return h.state("ai").Held })
	h.fix.change(func() { h.fix.boot = "boot-2" })
	if err := <-released; err == nil || !strings.Contains(err.Error(), "rebooted") {
		t.Fatal(err)
	}
}

func TestCancelledWaitLeavesTheJobAndTheDrain(t *testing.T) {
	h := newHost(t)
	h.runJob()
	ctx, cancel := context.WithCancel(context.Background())
	released := make(chan error, 1)
	go func() { released <- h.client().Drain(ctx, "ai") }()
	h.eventually("drain held", func() bool { return h.state("ai").Held })
	cancel()
	if err := <-released; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	h.untouched()
	if h.closed() != "exclusive" {
		t.Fatal("the drain went away by itself")
	}
	if err := h.client().Resume(within(patient), "ai"); err != nil {
		t.Fatal(err)
	}
	h.untouched()
}

func TestMessagesAreBounded(t *testing.T) {
	h := newHost(t)
	for name, body := range map[string]string{
		"oversized":     `{"Request":"` + strings.Repeat("A", maxMessage) + `"}`,
		"trailing data": `{} {}`,
		"not JSON":      "drain",
	} {
		if got := h.post(body); !strings.Contains(got, "malformed or oversized") {
			t.Errorf("%s: %q", name, got)
		}
	}
	if err := h.client().Drain(within(patient), strings.Repeat("a", 65)); err == nil {
		t.Error("accepted a long holder name")
	}
	if err := h.client().Drain(within(patient), strings.Repeat("a", maxMessage)); err == nil {
		t.Error("accepted an oversized request")
	}
}

// stuck never answers until released, like a supervisor held up by its host.
type stuck struct{ release chan struct{} }

func (s stuck) Drain(time.Time, []byte, []byte) error { return nil }
func (s stuck) Released(time.Time, string) bool       { return true }
func (s stuck) DrainState(string) (supervisor.DrainState, error) {
	<-s.release
	return supervisor.DrainState{}, errors.New("late")
}

func TestTimeouts(t *testing.T) {
	socket := filepath.Join(socketDir(t), "drain.sock")
	c := &Client{Socket: socket, Host: "studio", Key: launcher}
	if err := c.Drain(context.Background(), "ai"); err == nil {
		t.Fatal("receipt with no server")
	}
	s := stuck{make(chan struct{})}
	server, err := Listen(socket, s)
	if err != nil {
		t.Fatal(err)
	}
	server.http.ReadHeaderTimeout = 50 * time.Millisecond
	go server.Serve()
	defer server.Close()
	defer close(s.release)
	if err := c.Drain(within(100*time.Millisecond), "ai"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	// The server hangs up on a caller that sends nothing.
	if _, err := io.ReadAll(conn); err != nil {
		t.Fatal("silent connection stayed open:", err)
	}
}
