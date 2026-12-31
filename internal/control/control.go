// Package control carries the dispatcher's status reads and signed leases to the
// Studio and Casa supervisors over mutual TLS 1.3.
//
// Hosts dial out, so they open no port. The controller then asks over that
// connection, one request at a time, and there are only two requests: read the
// status, or accept a lease. Each end trusts exactly one pinned certificate per
// peer, so a renewed certificate needs its new pin on the other end and a
// restart there. The host's supervisor still checks every lease's signature,
// boot, expiry and sequence.
//
// The controller runs a fixed number of handshakes at once and leaves further
// connections waiting. That bounds what strangers can cost it, not how long they
// can delay a host, so listen on a private network only.
//
// The opt-in controller command runs the Server, with keys and pinned
// certificates from its own config. zerobill host loads a host's keys, but its
// run refuses, so no command runs an Agent, the host's end.
package control

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	// timeout bounds a dial, a handshake and each request. It stays well under
	// a lease's lifetime, so one silent host cannot use up the other's.
	timeout = 5 * time.Second
	// A host's redial wait doubles from retry to maxRetry, which is short
	// enough to be back soon after a controller restart.
	retry    = time.Second
	maxRetry = 15 * time.Second
	// maxHandshakes leaves two hosts room beside some strangers.
	maxHandshakes = 8
	// maxFrame holds the largest lease a supervisor accepts, base64 encoded.
	maxFrame = 128 << 10

	opStatus = "status"
	opLease  = "lease"
)

type request struct {
	ID    uint64
	Op    string
	Lease []byte
	Sig   []byte
}

type reply struct {
	ID     uint64
	Status *supervisor.Status
	Error  string
}

func writeFrame(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(raw) > maxFrame {
		return errors.New("control: frame too large")
	}
	_, err = w.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(raw))), raw...))
	return err
}

func readFrame(r io.Reader, v any) error {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n > maxFrame {
		return errors.New("control: frame too large")
	}
	raw := make([]byte, n)
	if _, err := io.ReadFull(r, raw); err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// tlsConfig presents own and accepts only a peer that pinned reports as known.
// The exact match matters: a pinned certificate that could sign others must not
// vouch for them.
func tlsConfig(own tls.Certificate, pool *x509.CertPool, now func() time.Time, pinned func(*x509.Certificate) bool) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{own},
		RootCAs:      pool,
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		Time:         now,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || !pinned(cs.PeerCertificates[0]) {
				return errors.New("control: peer is not pinned")
			}
			return nil
		},
	}
}

type peer struct {
	cert *x509.Certificate
	busy sync.Mutex // one request at a time; guards id
	id   uint64
	conn *tls.Conn // guarded by Server.mu
}

// Server is the controller's end and satisfies dispatch.Link. It is safe for
// concurrent use.
type Server struct {
	tls   *tls.Config
	now   func() time.Time
	hosts map[string]*peer
	// slots holds one entry for each connection not yet authenticated.
	slots chan struct{}
	ctx   context.Context // ends at Close
	stop  context.CancelFunc

	mu       sync.Mutex
	listener net.Listener
}

// NewServer pins one certificate to each host name.
func NewServer(own tls.Certificate, hosts map[string]*x509.Certificate) (*Server, error) {
	if len(own.Certificate) == 0 || own.PrivateKey == nil || len(hosts) == 0 {
		return nil, errors.New("control: controller certificate and pinned hosts required")
	}
	s := &Server{now: time.Now, hosts: map[string]*peer{}, slots: make(chan struct{}, maxHandshakes)}
	s.ctx, s.stop = context.WithCancel(context.Background())
	pool, keys := x509.NewCertPool(), map[string]bool{}
	for name, cert := range hosts {
		if name == "" || cert == nil || keys[string(cert.RawSubjectPublicKeyInfo)] {
			return nil, errors.New("control: every host needs a name and its own key")
		}
		keys[string(cert.RawSubjectPublicKeyInfo)] = true
		pool.AddCert(cert)
		s.hosts[name] = &peer{cert: cert}
	}
	s.tls = tlsConfig(own, pool, func() time.Time { return s.now() },
		func(c *x509.Certificate) bool { return s.identify(c) != nil })
	return s, nil
}

func (s *Server) identify(cert *x509.Certificate) *peer {
	for _, p := range s.hosts {
		if p.cert.Equal(cert) {
			return p
		}
	}
	return nil
}

// Serve accepts host connections on l until Close or a listener error, and
// returns once no handshake is left. A host's newest connection replaces its
// earlier one.
func (s *Server) Serve(l net.Listener) error {
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		return net.ErrClosed
	}
	s.listener = l
	s.mu.Unlock()
	var handshakes sync.WaitGroup
	defer handshakes.Wait()
	for {
		select {
		case s.slots <- struct{}{}:
		case <-s.ctx.Done():
			return net.ErrClosed
		}
		raw, err := l.Accept()
		if err != nil {
			<-s.slots
			return err
		}
		handshakes.Go(func() {
			defer func() { <-s.slots }()
			s.admit(tls.Server(raw, s.tls))
		})
	}
}

func (s *Server) admit(conn *tls.Conn) {
	ctx, cancel := context.WithTimeout(s.ctx, timeout)
	defer cancel()
	if err := conn.HandshakeContext(ctx); err != nil {
		conn.Close()
		return
	}
	p := s.identify(conn.ConnectionState().PeerCertificates[0])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		conn.NetConn().Close()
		return
	}
	if p.conn != nil {
		p.conn.NetConn().Close()
	}
	p.conn = conn
}

// Close stops serving and drops every host.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
	for _, p := range s.hosts {
		if p.conn != nil {
			p.conn.NetConn().Close()
			p.conn = nil
		}
	}
	if s.listener == nil {
		return nil
	}
	return s.listener.Close()
}

func (s *Server) drop(p *peer, conn *tls.Conn) {
	conn.NetConn().Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.conn == conn {
		p.conn = nil
	}
}

// call sends one request and reads its answer. Anything but a matching answer
// drops the connection, so a late one can never be read by a later request.
func (s *Server) call(ctx context.Context, host string, req request) (rep reply, err error) {
	p := s.hosts[host]
	if p == nil {
		return reply{}, fmt.Errorf("control: unknown host %q", host)
	}
	p.busy.Lock()
	defer p.busy.Unlock()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return reply{}, err
	}
	s.mu.Lock()
	conn := p.conn
	s.mu.Unlock()
	if conn == nil {
		return reply{}, fmt.Errorf("control: %s is not connected", host)
	}
	// The handshake checked the certificate once; the connection can outlive it.
	if s.now().After(p.cert.NotAfter) {
		s.drop(p, conn)
		return reply{}, fmt.Errorf("control: certificate of %s expired", host)
	}
	stop := context.AfterFunc(ctx, func() { conn.NetConn().Close() })
	defer func() {
		if !stop() || err != nil {
			s.drop(p, conn)
		}
	}()
	p.id++
	req.ID = p.id
	if err = writeFrame(conn, req); err == nil {
		err = readFrame(conn, &rep)
	}
	if err == nil && rep.ID != req.ID {
		err = errors.New("stale reply")
	}
	if err != nil {
		// A deadline closes the connection, which would otherwise be all it says.
		return reply{}, fmt.Errorf("control: %s: %w", host, cmp.Or(ctx.Err(), err))
	}
	return rep, nil
}

// Status asks the host for its state now. Nothing is cached.
func (s *Server) Status(ctx context.Context, host string) (supervisor.Status, error) {
	rep, err := s.call(ctx, host, request{Op: opStatus})
	switch {
	case err != nil:
		return supervisor.Status{}, err
	case rep.Error != "":
		return supervisor.Status{}, fmt.Errorf("control: %s has no status: %q", host, rep.Error)
	case rep.Status == nil || rep.Status.Host != host:
		return supervisor.Status{}, fmt.Errorf("control: the certificate of %s answered for another host", host)
	}
	return *rep.Status, nil
}

// Send delivers one signed lease. An error means nobody knows whether the host
// accepted it, unless the host said it refused.
func (s *Server) Send(ctx context.Context, host string, raw, sig []byte) error {
	rep, err := s.call(ctx, host, request{Op: opLease, Lease: raw, Sig: sig})
	if err != nil {
		return err
	}
	if rep.Error != "" {
		return fmt.Errorf("control: %s refused the lease: %q", host, rep.Error)
	}
	return nil
}

// Supervisor is all of a host that the controller can reach.
type Supervisor interface {
	Status() (supervisor.Status, error)
	Accept(now time.Time, raw, sig []byte) error
}

// Agent is a host's end.
type Agent struct {
	address    string
	controller *x509.Certificate
	supervisor Supervisor
	tls        *tls.Config
	now        func() time.Time
	// idle ends a connection nothing was asked over. Any lease has expired by
	// then, so a controller that vanished silently costs nothing more.
	idle   time.Duration
	after  func(time.Duration) <-chan time.Time
	random func(time.Duration) time.Duration // below its argument
}

// NewAgent pins the controller's certificate. The address's host name must be
// one the certificate names.
func NewAgent(address string, own tls.Certificate, controller *x509.Certificate, s Supervisor) (*Agent, error) {
	if address == "" || len(own.Certificate) == 0 || own.PrivateKey == nil || controller == nil || s == nil {
		return nil, errors.New("control: address, both certificates and a supervisor required")
	}
	a := &Agent{address: address, controller: controller, supervisor: s, now: time.Now, idle: supervisor.MaxLease,
		after: time.After, random: rand.N[time.Duration]}
	pool := x509.NewCertPool()
	pool.AddCert(controller)
	a.tls = tlsConfig(own, pool, func() time.Time { return a.now() }, controller.Equal)
	return a, nil
}

// backoff is the wait after that many connections in a row answered nothing.
// Jitter takes up to half off, so hosts do not redial in step.
func backoff(failures int, random func(time.Duration) time.Duration) time.Duration {
	d := min(retry<<min(failures, 4), maxRetry)
	return d - random(d/2)
}

// Run keeps a connection to the controller and answers it until ctx ends,
// reporting why each connection was lost. The redial wait grows while
// connections fail and starts over once one has answered a request.
func (a *Agent) Run(ctx context.Context, lost func(error)) error {
	failures := 0
	for {
		answered, err := a.connect(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lost(err)
		if answered {
			failures = 0
		}
		wait := backoff(failures, a.random)
		failures++
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-a.after(wait):
		}
	}
}

// connect serves one connection until it fails. answered reports that at least
// one reply was sent over it; a dial alone proves nothing, since a controller
// that rejects the certificate says so only afterwards.
func (a *Agent) connect(ctx context.Context) (answered bool, err error) {
	dialing, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dialed, err := (&tls.Dialer{Config: a.tls}).DialContext(dialing, "tcp", a.address)
	if err != nil {
		return false, err
	}
	conn := dialed.(*tls.Conn)
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.NetConn().Close() })
	defer stop()
	for {
		if err := conn.SetDeadline(time.Now().Add(a.idle)); err != nil {
			return answered, err
		}
		var req request
		if err := readFrame(conn, &req); err != nil {
			return answered, err
		}
		if a.now().After(a.controller.NotAfter) {
			return answered, errors.New("control: controller certificate expired")
		}
		rep := reply{ID: req.ID}
		var err error
		switch req.Op {
		case opStatus:
			var st supervisor.Status
			st, err = a.supervisor.Status()
			st.Now = a.now() // the clock Accept is given
			rep.Status = &st
		case opLease:
			err = a.supervisor.Accept(a.now(), req.Lease, req.Sig)
		default:
			return answered, fmt.Errorf("control: unsupported request %q", req.Op)
		}
		if err != nil {
			rep.Status, rep.Error = nil, err.Error()
		}
		if err := writeFrame(conn, rep); err != nil {
			return answered, err
		}
		answered = true
	}
}
