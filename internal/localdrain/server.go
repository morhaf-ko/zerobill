// Package localdrain lets a local AI or render launcher take a host from CI and
// hand it back, over a Unix socket. It opens no network port.
//
// The launcher signs each request with its own key. The supervisor holds only
// the public half, checks host, boot, expiry and sequence, and decides. The
// socket sits in a directory only the supervisor's user can enter, which is also
// why the launcher can believe the answers. Nothing here stops, cancels or
// signals a job.
//
// zerobill drain is the launcher's end on the command line. No command serves the
// socket yet.
package localdrain

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	// maxMessage bounds a request's headers, its body and a reply.
	maxMessage = 4 << 10
	// timeout bounds one request at either end. Waiting for running jobs takes
	// many requests and is bounded by the caller's context.
	timeout = 5 * time.Second
)

// message carries one request made by supervisor.SignDrain.
type message struct {
	Request, Signature []byte
}

type state struct {
	Boot           string
	Seq            uint64
	Held, Released bool
}

// Supervisor is all of a host that a launcher can reach.
type Supervisor interface {
	Drain(now time.Time, raw, sig []byte) error
	DrainState(holder string) (supervisor.DrainState, error)
	Released(now time.Time, holder string) bool
}

// private checks that only this user can put a socket in dir or reach one there.
func private(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("localdrain: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0o077 != 0 || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("localdrain: %s must be a directory of this user with mode 0700", dir)
	}
	return nil
}

// Server is the supervisor's end.
type Server struct {
	http     http.Server
	listener net.Listener
	lock     *os.File
}

// Listen claims the socket at path, whose directory must already be private. It
// replaces a socket left by a crash and refuses one another server holds.
func Listen(path string, s Supervisor) (*Server, error) {
	if err := private(filepath.Dir(path)); err != nil {
		return nil, err
	}
	lock, err := atomicfile.Lock(path)
	if err != nil {
		return nil, fmt.Errorf("localdrain: %w", err)
	}
	// The lock shows no server owns the socket, so one still there is left over.
	// Anything else at path stays, and net.Listen fails on it.
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		if err := os.Remove(path); err != nil {
			lock.Close()
			return nil, fmt.Errorf("localdrain: %w", err)
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("localdrain: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		lock.Close()
		return nil, fmt.Errorf("localdrain: %w", err)
	}
	srv := &Server{listener: l, lock: lock, http: http.Server{Handler: handler(s),
		ReadHeaderTimeout: timeout, ReadTimeout: timeout, WriteTimeout: timeout, MaxHeaderBytes: maxMessage}}
	srv.http.SetKeepAlivesEnabled(false)
	return srv, nil
}

// Serve answers requests until Close, then returns http.ErrServerClosed.
func (s *Server) Serve() error { return s.http.Serve(s.listener) }

// Close removes the socket. Drains stay as the supervisor recorded them.
func (s *Server) Close() error {
	err := s.http.Close()
	s.listener.Close() // Close misses a listener Serve never took
	s.lock.Close()
	return err
}

func handler(s Supervisor) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		holder := r.URL.Query().Get("holder")
		st, err := s.DrainState(holder)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(state{Boot: st.Boot, Seq: st.Seq, Held: st.Held, Released: s.Released(time.Now(), holder)})
	})
	mux.HandleFunc("POST /drain", func(w http.ResponseWriter, r *http.Request) {
		var m message
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessage))
		if err == nil {
			err = json.Unmarshal(raw, &m)
		}
		if err != nil {
			http.Error(w, "malformed or oversized message", http.StatusBadRequest)
			return
		}
		if err := s.Drain(time.Now(), m.Request, m.Signature); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}
