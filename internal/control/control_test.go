package control

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"maps"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/morhaf-ko/zerobill/internal/dispatch"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

var _ dispatch.Link = (*Server)(nil)

// identity is a throwaway certificate that exists only in this process.
type identity struct {
	tls  tls.Certificate
	cert *x509.Certificate
}

// newIdentity self-signs, or signs with parent. Every identity may sign, so the
// tests show that signing does not extend a pin.
func newIdentity(t *testing.T, expires time.Time, parent *identity) identity {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: serial.String()}, NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: expires,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		IsCA:        true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	issuer, signer := template, any(key)
	if parent != nil {
		issuer, signer = parent.cert, parent.tls.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, template, issuer, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return identity{tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, cert}
}

func later() time.Time { return time.Now().Add(time.Hour) }

type fixture struct {
	t            *testing.T
	s            *Server
	address      string
	controller   identity
	studio, casa identity
}

func newFixture(t *testing.T, change ...func(*Server)) *fixture {
	t.Helper()
	f := &fixture{t: t, controller: newIdentity(t, later(), nil), studio: newIdentity(t, later(), nil), casa: newIdentity(t, later(), nil)}
	s, err := NewServer(f.controller.tls, map[string]*x509.Certificate{dispatch.Studio: f.studio.cert, dispatch.Casa: f.casa.cert})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range change {
		c(s)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Serve(l) }()
	t.Cleanup(func() { s.Close(); <-done })
	f.s, f.address = s, l.Addr().String()
	return f
}

// run starts an agent and returns the losses it reports and how to stop it.
func (f *fixture) run(id identity, pin *x509.Certificate, sup Supervisor, change ...func(*Agent)) (<-chan error, func()) {
	f.t.Helper()
	a, err := NewAgent(f.address, id.tls, pin, sup)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, c := range change {
		c(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	lost, done := make(chan error, 100), make(chan struct{})
	go func() {
		defer close(done)
		a.Run(ctx, func(err error) {
			select {
			case lost <- err:
			default:
			}
		})
	}()
	stop := func() { cancel(); <-done }
	f.t.Cleanup(stop)
	return lost, stop
}

func (f *fixture) connection(host string) *tls.Conn {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	return f.s.hosts[host].conn
}

// connected waits until the host's connection differs from old and is not nil.
func (f *fixture) connected(host string, old *tls.Conn) *tls.Conn {
	f.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if c := f.connection(host); c != nil && c != old {
			return c
		}
	}
	f.t.Fatalf("%s did not connect", host)
	return nil
}

// raw is a peer that holds a pinned key but runs no agent.
func (f *fixture) raw(id identity, host string) *tls.Conn {
	f.t.Helper()
	old := f.connection(host)
	pool := x509.NewCertPool()
	pool.AddCert(f.controller.cert)
	conn, err := tls.Dial("tcp", f.address, &tls.Config{Certificates: []tls.Certificate{id.tls}, RootCAs: pool})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { conn.Close() })
	f.connected(host, old)
	return conn
}

// fakeSupervisor records what reaches a host.
type fakeSupervisor struct {
	mu     sync.Mutex
	host   string
	leases int
	err    error
}

func (s *fakeSupervisor) Status() (supervisor.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return supervisor.Status{Host: s.host, Boot: "boot-1", Slots: s.leases, Seq: map[int64]uint64{1: 7}}, s.err
}

func (s *fakeSupervisor) Accept(time.Time, []byte, []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leases++
	return s.err
}

func (s *fakeSupervisor) set(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *fakeSupervisor) accepted() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leases
}

func mustFail(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v, want %q", err, want)
	}
}

func short(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

func TestStatusIsReadAfreshAndSurvivesReconnects(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	_, err := f.s.Status(ctx, dispatch.Studio)
	mustFail(t, err, "not connected")
	_, err = f.s.Status(ctx, "elsewhere")
	mustFail(t, err, "unknown host")

	sup := &fakeSupervisor{host: dispatch.Studio}
	lost, stop := f.run(f.studio, f.controller.cert, sup)
	first := f.connected(dispatch.Studio, nil)
	for want := range 3 {
		st, err := f.s.Status(ctx, dispatch.Studio)
		if err != nil || st.Slots != want || st.Seq[1] != 7 {
			t.Fatal(st, err)
		}
		if err := f.s.Send(ctx, dispatch.Studio, []byte("lease"), []byte("sig")); err != nil {
			t.Fatal(err)
		}
	}

	sup.set(os.ErrClosed)
	_, err = f.s.Status(ctx, dispatch.Studio)
	mustFail(t, err, "has no status")
	sup.set(nil)

	// A dropped connection fails one request at most and is redialed.
	first.NetConn().Close()
	_, err = f.s.Status(ctx, dispatch.Studio)
	mustFail(t, err, dispatch.Studio)
	<-lost
	f.connected(dispatch.Studio, first)
	if _, err := f.s.Status(ctx, dispatch.Studio); err != nil {
		t.Fatal(err)
	}
	stop()
	_, err = f.s.Status(ctx, dispatch.Studio)
	mustFail(t, err, dispatch.Studio)
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = f.s.Status(ctx, dispatch.Studio)
	mustFail(t, err, "not connected")
}

func TestWrongPeersGetNothing(t *testing.T) {
	f := newFixture(t)
	issued := newIdentity(t, later(), &f.studio)
	sup := &fakeSupervisor{host: dispatch.Studio}
	for name, id := range map[string]identity{
		"an unknown key":                   newIdentity(t, later(), nil),
		"a certificate signed by a pinned": issued,
	} {
		lost, stop := f.run(id, f.controller.cert, sup)
		select {
		case <-lost:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s was not turned away", name)
		}
		stop()
		if f.connection(dispatch.Studio) != nil {
			t.Fatalf("accepted %s", name)
		}
	}

	// An impostor controller, and a real one without the agent's pin.
	other := newFixture(t)
	for name, pin := range map[string]*x509.Certificate{"an impostor": other.controller.cert, "a CA the pin signed": nil} {
		id := f.controller
		if pin == nil {
			pin, id = f.controller.cert, newIdentity(t, later(), &f.controller)
		}
		l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{id.tls}})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				c.(*tls.Conn).Handshake()
				c.Close()
			}
		}()
		was := f.address
		f.address = l.Addr().String()
		lost, stop := f.run(f.studio, pin, sup)
		f.address = was
		want := "unknown authority"
		if name == "a CA the pin signed" {
			want = "not pinned"
		}
		mustFail(t, <-lost, want)
		stop()
		l.Close()
	}
	if sup.accepted() != 0 {
		t.Fatal("a rejected peer delivered a lease")
	}

	// A real host cannot answer for the other one.
	f.run(f.casa, f.controller.cert, sup)
	f.connected(dispatch.Casa, nil)
	_, err := f.s.Status(context.Background(), dispatch.Casa)
	mustFail(t, err, "answered for another host")

	for name, change := range map[string]map[string]*x509.Certificate{
		"one key for two hosts": {dispatch.Studio: f.studio.cert, dispatch.Casa: f.studio.cert},
		"a host without a pin":  {dispatch.Studio: nil},
		"no hosts":              {},
	} {
		if _, err := NewServer(f.controller.tls, change); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestLiveConnectionsEndWhenACertificateExpires(t *testing.T) {
	var offset time.Duration
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return time.Now().Add(offset)
	}
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		offset = d
	}

	// The controller checks the host's certificate, and the host the controller's.
	for name, controllerSide := range map[string]bool{"host certificate": true, "controller certificate": false} {
		advance(0)
		f := newFixture(t, func(s *Server) {
			if controllerSide {
				s.now = clock
			}
		})
		sup := &fakeSupervisor{host: dispatch.Studio}
		lost, stop := f.run(f.studio, f.controller.cert, sup, func(a *Agent) {
			if !controllerSide {
				a.now = clock
			}
		})
		f.connected(dispatch.Studio, nil)
		if _, err := f.s.Status(context.Background(), dispatch.Studio); err != nil {
			t.Fatal(name, err)
		}
		advance(2 * time.Hour)
		if err := f.s.Send(context.Background(), dispatch.Studio, []byte("lease"), []byte("sig")); err == nil {
			t.Fatalf("%s: sent over an expired connection", name)
		}
		<-lost
		// The redial is refused at the handshake.
		mustFail(t, <-lost, "expired")
		if f.connection(dispatch.Studio) != nil || sup.accepted() != 0 {
			t.Fatalf("%s: reconnected or lease delivered", name)
		}
		stop()
	}
}

func TestOnlyAMatchingReplyCounts(t *testing.T) {
	for name, answer := range map[string]func(*tls.Conn, request){
		"a stale reply": func(c *tls.Conn, q request) { writeFrame(c, reply{ID: q.ID - 1}) },
		"a reply from a later request": func(c *tls.Conn, q request) {
			writeFrame(c, reply{ID: q.ID + 1})
		},
		"a command of its own": func(c *tls.Conn, q request) { writeFrame(c, map[string]any{"ID": q.ID, "Exec": "true"}) },
		"an oversized frame":   func(c *tls.Conn, _ request) { c.Write(binary.BigEndian.AppendUint32(nil, maxFrame+1)) },
		"a hang up":            func(c *tls.Conn, _ request) { c.Close() },
		"silence":              func(*tls.Conn, request) {},
	} {
		f := newFixture(t)
		conn := f.raw(f.studio, dispatch.Studio)
		go func() {
			var q request
			if readFrame(conn, &q) == nil {
				answer(conn, q)
			}
		}()
		if err := f.s.Send(short(t), dispatch.Studio, []byte("lease"), []byte("sig")); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if f.connection(dispatch.Studio) != nil {
			t.Errorf("%s: kept the connection", name)
		}
	}
}

func TestAnUnaskedReplyCannotAnswerTheNextRequest(t *testing.T) {
	f := newFixture(t)
	conn := f.raw(f.studio, dispatch.Studio)
	go func() {
		var q request
		if readFrame(conn, &q) != nil {
			return
		}
		st := &supervisor.Status{Host: dispatch.Studio, Slots: 3}
		writeFrame(conn, reply{ID: q.ID, Status: st})
		writeFrame(conn, reply{ID: q.ID, Status: st}) // replayed
	}()
	if _, err := f.s.Status(context.Background(), dispatch.Studio); err != nil {
		t.Fatal(err)
	}
	st, err := f.s.Status(short(t), dispatch.Studio)
	if err == nil {
		t.Fatalf("read a replayed status: %+v", st)
	}
}

func TestANewConnectionReplacesTheOldOne(t *testing.T) {
	f := newFixture(t)
	old := f.raw(f.studio, dispatch.Studio)
	f.raw(f.studio, dispatch.Studio)
	old.SetReadDeadline(time.Now().Add(5 * time.Second))
	var timedOut net.Error
	if _, err := old.Read(make([]byte, 1)); err == nil || errors.As(err, &timedOut) && timedOut.Timeout() {
		t.Fatal("earlier connection stayed open:", err)
	}
}

// pipeListener hands out in-memory connections, so a synctest bubble can tell
// when everything is blocked.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestHandshakesAreBoundedAndCloseEndsThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := newIdentity(t, later(), nil)
		s, err := NewServer(newIdentity(t, later(), nil).tls, map[string]*x509.Certificate{dispatch.Studio: host.cert})
		if err != nil {
			t.Fatal(err)
		}
		listen := func() (*pipeListener, <-chan error) {
			l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
			served := make(chan error, 1)
			go func() { served <- s.Serve(l) }()
			return l, served
		}
		// A listener that fails gives its slot back, and Serve can start again.
		l, served := listen()
		synctest.Wait()
		l.Close()
		if err := <-served; !errors.Is(err, net.ErrClosed) || len(s.slots) != 0 {
			t.Fatal(err, len(s.slots))
		}
		l, served = listen()

		// Strangers that connect and then say nothing.
		var accepted, hungUp atomic.Int32
		dial := func(n int) {
			for range n {
				client, server := net.Pipe()
				go func() {
					select {
					case l.conns <- server:
						accepted.Add(1)
					case <-l.closed:
						server.Close()
					}
				}()
				go func() {
					client.Read(make([]byte, 1))
					hungUp.Add(1)
				}()
			}
		}
		check := func(when string, wantAccepted, wantHungUp int32) {
			t.Helper()
			synctest.Wait()
			if a, h := accepted.Load(), hungUp.Load(); a != wantAccepted || h != wantHungUp {
				t.Fatalf("%s: %d accepted and %d hung up, want %d and %d", when, a, h, wantAccepted, wantHungUp)
			}
		}
		dial(maxHandshakes + 3)
		check("at the limit", maxHandshakes, 0)
		time.Sleep(timeout)
		check("after the handshake timeout", maxHandshakes+3, maxHandshakes)

		// Full again, with Serve waiting for a slot.
		dial(maxHandshakes)
		check("full again", 2*maxHandshakes, maxHandshakes)
		start := time.Now()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-served; !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
		if waited, left := time.Since(start), len(s.slots); waited != 0 || left != 0 {
			t.Fatalf("shutdown waited %v and left %d handshakes", waited, left)
		}
		check("closed", 2*maxHandshakes, 2*maxHandshakes+3)
		if err := s.Serve(l); !errors.Is(err, net.ErrClosed) {
			t.Fatal("served after Close:", err)
		}
	})
}

func TestAHostGetsInOnceStrangersLeave(t *testing.T) {
	f := newFixture(t)
	// Connections are accepted in the order they were made, so these go first.
	var strangers []net.Conn
	for range maxHandshakes {
		c, err := net.Dial("tcp", f.address)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		strangers = append(strangers, c)
	}
	f.run(f.studio, f.controller.cert, &fakeSupervisor{host: dispatch.Studio})
	time.Sleep(100 * time.Millisecond)
	if f.connection(dispatch.Studio) != nil {
		t.Fatal("admitted past the limit")
	}
	for _, c := range strangers {
		c.Close()
	}
	f.connected(dispatch.Studio, nil)
	if _, err := f.s.Status(context.Background(), dispatch.Studio); err != nil {
		t.Fatal(err)
	}
}

func TestBackoffDoublesToACapWithJitter(t *testing.T) {
	none := func(time.Duration) time.Duration { return 0 }
	most := func(n time.Duration) time.Duration { return n - 1 }
	for failures, want := range []time.Duration{1, 2, 4, 8, 15, 15, 15} {
		want *= time.Second
		if got := backoff(failures, none); got != want {
			t.Errorf("after %d failures: %v, want %v", failures, got, want)
		}
		if got := backoff(failures, most); got != want-want/2+1 {
			t.Errorf("after %d failures with full jitter: %v", failures, got)
		}
	}
	if got := backoff(1<<30, none); got != maxRetry {
		t.Error(got)
	}
	a, err := NewAgent("127.0.0.1:1", newIdentity(t, later(), nil).tls, newIdentity(t, later(), nil).cert, &fakeSupervisor{})
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if got := backoff(0, a.random); got <= retry/2 || got > retry {
			t.Fatal(got)
		}
	}
}

// The test plays the controller and releases every redial itself.
func TestRedialsBackOffAndStartOverAfterAnAnswer(t *testing.T) {
	controller, host := newIdentity(t, later(), nil), newIdentity(t, later(), nil)
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{controller.tls}, ClientAuth: tls.RequireAnyClientCert})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a, err := NewAgent(l.Addr().String(), host.tls, controller.cert, &fakeSupervisor{host: dispatch.Studio})
	if err != nil {
		t.Fatal(err)
	}
	waits, redial := make(chan time.Duration, 1), make(chan time.Time)
	a.after = func(d time.Duration) <-chan time.Time { waits <- d; return redial }
	a.random = func(time.Duration) time.Duration { return 0 }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, func(error) {}) }()

	accept := func() *tls.Conn {
		t.Helper()
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		conn := c.(*tls.Conn)
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		if err := conn.Handshake(); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	// lose ends one connection, after a request if ask, and returns the wait.
	lose := func(ask bool) time.Duration {
		t.Helper()
		conn := accept()
		if ask {
			var r reply
			if err := writeFrame(conn, request{ID: 1, Op: opStatus}); err != nil {
				t.Fatal(err)
			}
			if err := readFrame(conn, &r); err != nil || r.Status == nil {
				t.Fatal(r, err)
			}
		}
		conn.Close()
		select {
		case d := <-waits:
			return d
		case <-time.After(5 * time.Second):
			t.Fatal("no redial scheduled")
			return 0
		}
	}
	var got []time.Duration
	for i, ask := range []bool{false, false, false, false, false, false, true, false, false} {
		if i > 0 {
			redial <- time.Time{}
		}
		got = append(got, lose(ask)/time.Second)
	}
	if want := []time.Duration{1, 2, 4, 8, 15, 15, 1, 2, 4}; !slices.Equal(got, want) {
		t.Fatalf("waits %v, want %v", got, want)
	}

	// The last wait is never released.
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not interrupt the wait")
	}
}

func TestAnAgentAnswersOnlyTheTwoRequests(t *testing.T) {
	controller, host := newIdentity(t, later(), nil), newIdentity(t, later(), nil)
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{controller.tls}, ClientAuth: tls.RequireAnyClientCert})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	replies := make(chan error)
	go func() {
		for _, q := range []any{
			request{ID: 1, Op: "exec"},
			map[string]any{"ID": 1, "Op": opStatus, "Command": "true"},
			nil, // silence
		} {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if q != nil {
				writeFrame(c, q)
			} else {
				c.(*tls.Conn).Handshake()
			}
			var r reply
			replies <- readFrame(c, &r)
			c.Close()
		}
	}()
	sup := &fakeSupervisor{host: dispatch.Studio}
	a, err := NewAgent(l.Addr().String(), host.tls, controller.cert, sup)
	if err != nil {
		t.Fatal(err)
	}
	a.idle = 200 * time.Millisecond
	for _, want := range []string{"unsupported request", "unknown field", "timeout"} {
		lost := make(chan error, 1)
		bounded, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		go func() {
			answered, err := a.connect(bounded)
			if answered {
				err = errors.New("counted as answered")
			}
			lost <- err
		}()
		if err := <-replies; err == nil {
			t.Fatalf("%s: the agent answered", want)
		}
		mustFail(t, <-lost, want)
	}
	if sup.accepted() != 0 {
		t.Fatal("lease accepted")
	}
}

// fakeHost keeps synthetic guests in memory under a real supervisor.
type fakeHost struct {
	mu     sync.Mutex
	name   string
	guests map[string]supervisor.GuestState
}

func (h *fakeHost) Observe(context.Context) (supervisor.Observation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now().Add(-time.Second) // before the Tick that reads it
	o := supervisor.Observation{At: now, Watchdog: now, Boot: h.name + "-boot", AvailableMiB: 1 << 16, CPUs: 16,
		ServiceLatency: time.Millisecond, Complete: true}
	for _, name := range slices.Sorted(maps.Keys(h.guests)) {
		o.Guests = append(o.Guests, h.guests[name])
	}
	return o, nil
}

func (*fakeHost) Verify(context.Context, int64, int64) error { return nil }

func (h *fakeHost) Start(_ context.Context, g supervisor.Guest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.guests[g.Name] = supervisor.GuestState{Name: g.Name, Ready: true}
	return nil
}

func (*fakeHost) Withdraw(context.Context, string) (bool, error) { return false, nil }

func (h *fakeHost) Destroy(_ context.Context, name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.guests, name)
	return nil
}

// A queued job reaches one guest through the real dispatcher and supervisors,
// and the host refuses leases that expired, repeat or belong elsewhere.
func TestAQueuedJobStartsOneGuestOverTheTransport(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	dir := t.TempDir()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hosts, supervisors := map[string]*fakeHost{}, map[string]*supervisor.Supervisor{}
	for name, id := range map[string]identity{dispatch.Studio: f.studio, dispatch.Casa: f.casa} {
		cfg := supervisor.Config{
			Host: name, Owners: map[int64]supervisor.Owner{1: {Key: pub, Repos: []int64{10}}},
			Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 2304, CPUs: 1, OverheadMiB: 256}},
			Linux:    2, OSMarginMiB: 2048, ServiceLimit: 100 * time.Millisecond, ServiceRecover: 50 * time.Millisecond,
		}
		if name == dispatch.Casa {
			cfg.SharedMiB = 5120
		}
		path := filepath.Join(dir, name+".json")
		if err := supervisor.Init(path); err != nil {
			t.Fatal(err)
		}
		hosts[name] = &fakeHost{name: name, guests: map[string]supervisor.GuestState{}}
		s, err := supervisor.Open(cfg, path, hosts[name])
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.Tick(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		supervisors[name] = s
		_, stop := f.run(id, f.controller.cert, s)
		defer stop()
		f.connected(name, nil)
	}
	path := filepath.Join(dir, "dispatch.json")
	if err := dispatch.Init(path); err != nil {
		t.Fatal(err)
	}
	d, err := dispatch.Open(dispatch.Config{Writer: "controller", Needs: map[string]int{"linux": 2048},
		Owners: map[int64]dispatch.Owner{1: {Key: key, Repos: []int64{10}, Infrastructure: true}}}, path, f.s)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	job := supervisor.Job{Repo: 10, Run: 1, ID: 1, Attempt: 1, Profile: "linux"}
	demand := map[int64]dispatch.Demand{1: {Jobs: []supervisor.Job{job}}}
	// The first Tick offers nothing: each host must accept a lease first.
	if r, err := d.Tick(ctx, time.Now(), demand); err != nil || len(r.Alerts) != 0 || len(r.Offers) != 0 {
		t.Fatal(r, err)
	}
	r, err := d.Tick(ctx, time.Now(), demand)
	if err != nil || len(r.Alerts) != 0 || len(r.Offers) != 1 {
		t.Fatal(r, err)
	}
	guests := 0
	for name, s := range supervisors {
		if _, err := s.Tick(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		guests += len(hosts[name].guests)
	}
	if guests != 1 {
		t.Fatalf("%d guests for one job", guests)
	}
	st, err := f.s.Status(ctx, r.Offers[job.Key(1)])
	if err != nil || len(st.Guests) != 1 || st.Guests[0].Listening != job.Key(1) {
		t.Fatal(st, err)
	}

	lease := func(change func(*supervisor.Lease)) (raw, sig []byte) {
		l := supervisor.Lease{Owner: 1, Host: dispatch.Studio, Boot: "studio-boot", Writer: "controller", Seq: 100,
			Expires: time.Now().Add(supervisor.MaxLease), Limit: 1, JobMemoryMiB: 2048, Jobs: []supervisor.Job{job}}
		change(&l)
		raw, sig, err := supervisor.SignLease(key, l)
		if err != nil {
			t.Fatal(err)
		}
		return raw, sig
	}
	raw, sig := lease(func(*supervisor.Lease) {})
	if err := f.s.Send(ctx, dispatch.Studio, raw, sig); err != nil {
		t.Fatal(err)
	}
	mustFail(t, f.s.Send(ctx, dispatch.Studio, raw, sig), "replayed")
	mustFail(t, f.s.Send(ctx, dispatch.Casa, raw, sig), "wrong host")
	for want, change := range map[string]func(*supervisor.Lease){
		"expired":            func(l *supervisor.Lease) { l.Seq, l.Expires = 101, time.Now().Add(-time.Second) },
		"lifetime too long":  func(l *supervisor.Lease) { l.Seq, l.Expires = 101, time.Now().Add(time.Hour) },
		"stale boot session": func(l *supervisor.Lease) { l.Seq, l.Boot = 101, "earlier-boot" },
	} {
		raw, sig := lease(change)
		mustFail(t, f.s.Send(ctx, dispatch.Studio, raw, sig), want)
	}
	// A refusal is an answer, so the connection stays.
	if st, err := f.s.Status(ctx, dispatch.Studio); err != nil || st.Seq[1] != 100 {
		t.Fatal(st, err)
	}
}
