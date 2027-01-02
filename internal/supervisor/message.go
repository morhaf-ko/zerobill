package supervisor

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"
)

// A controller needs both to know when a lease it sent can no longer start a
// guest.
const (
	MaxLease  = 30 * time.Second
	ClockSkew = 5 * time.Second
)

const (
	maxMessage = 64 << 10
	maxJobs    = 100
	maxHolders = 16
	maxHolder  = 64 // bytes in a holder's name

	// Each kind signs under its own prefix, so one can never pass as the other.
	leaseContext = "zerobill-lease\n"
	drainContext = "zerobill-drain\n"
)

// Job is one attempt of a workflow job within an owner's scope.
type Job struct {
	Repo    int64  `json:"repo"`
	Run     int64  `json:"run"`
	ID      int64  `json:"id"`
	Attempt int    `json:"attempt"`
	Profile string `json:"profile,omitempty"`
}

// Key names the attempt across owners, the same way on controller and host.
func (j Job) Key(owner int64) string {
	return fmt.Sprintf("%d/%d/%d/%d/%d", owner, j.Repo, j.Run, j.Attempt, j.ID)
}

// Lease is one controller's expiring admission limit and queued demand for one
// boot of one host. Demand is a request, never authority over local limits. Seq
// must rise across controller restarts and writers within a boot.
type Lease struct {
	Owner   int64     `json:"owner"`
	Host    string    `json:"host"`
	Boot    string    `json:"boot"`
	Writer  string    `json:"writer"`
	Seq     uint64    `json:"seq"`
	Expires time.Time `json:"expires"`
	Limit   int       `json:"limit"`
	// JobMemoryMiB is the memory every job this lease covers needs from its
	// guest. A lease without it is refused.
	JobMemoryMiB int   `json:"job_memory_mib"`
	Jobs         []Job `json:"jobs"` // oldest first
	// Withheld lists repositories where a listener could take work nobody
	// verified. Their unused listeners go on the next Tick, without idle grace,
	// and none starts. Assigned jobs finish.
	Withheld []int64 `json:"withheld,omitempty"`
	// until ends the accepted lease on the supervisor's own clock, which a wall
	// clock set back does not extend.
	until time.Time
}

// DrainRequest is how a local AI or render launcher takes the host, or hands it
// back with Resume.
type DrainRequest struct {
	Host    string    `json:"host"`
	Boot    string    `json:"boot"`
	Holder  string    `json:"holder"`
	Seq     uint64    `json:"seq"`
	Expires time.Time `json:"expires"`
	Resume  bool      `json:"resume"`
}

// SignLease encodes and signs a lease with an owner's controller key.
func SignLease(key ed25519.PrivateKey, l Lease) (raw, sig []byte, err error) {
	return sign(key, leaseContext, l)
}

// SignDrain encodes and signs a drain request with the local launcher key.
func SignDrain(key ed25519.PrivateKey, d DrainRequest) (raw, sig []byte, err error) {
	return sign(key, drainContext, d)
}

func sign(key ed25519.PrivateKey, context string, v any) ([]byte, []byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	return raw, ed25519.Sign(key, append([]byte(context), raw...)), nil
}

func verified(key ed25519.PublicKey, context string, raw, sig []byte) bool {
	return len(key) == ed25519.PublicKeySize && ed25519.Verify(key, append([]byte(context), raw...), sig)
}

// decode rejects unknown fields, so a message cannot carry a command this
// version would silently ignore.
func decode(raw []byte, v any) error {
	if len(raw) > maxMessage {
		return errors.New("message too large")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func (s *Supervisor) addressed(now time.Time, host, boot string, expires time.Time) error {
	switch {
	case host != s.cfg.Host:
		return errors.New("wrong host")
	case s.boot == "" || boot != s.boot:
		return errors.New("stale boot session")
	case !now.Before(expires):
		return errors.New("expired")
	case expires.Sub(now) > MaxLease+ClockSkew:
		return errors.New("lifetime too long")
	}
	return nil
}

// Accept authenticates a lease and makes it the owner's current authority. It
// rejects replays, competing writers, anything outside the owner's scope and
// jobs whose profile here guarantees less memory than the lease requires.
func (s *Supervisor) Accept(now time.Time, raw, sig []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return os.ErrClosed
	}
	var l Lease
	if err := decode(raw, &l); err != nil {
		return fmt.Errorf("lease: %w", err)
	}
	owner, ok := s.cfg.Owners[l.Owner]
	if !ok || !verified(owner.Key, leaseContext, raw, sig) {
		return errors.New("lease: not authenticated")
	}
	if err := s.addressed(now, l.Host, l.Boot, l.Expires); err != nil {
		return fmt.Errorf("lease: %w", err)
	}
	if l.Writer == "" || l.Limit < 0 || l.JobMemoryMiB <= 0 || len(l.Jobs) > maxJobs {
		return errors.New("lease: malformed")
	}
	for _, j := range l.Jobs {
		if _, known := s.cfg.Profiles[j.Profile]; !known || !slices.Contains(owner.Repos, j.Repo) || j.Run <= 0 || j.ID <= 0 || j.Attempt <= 0 {
			return errors.New("lease: job outside scope")
		}
		if !s.guarantees(j.Profile, l.JobMemoryMiB) {
			return fmt.Errorf("lease: profile %s guarantees less than %d MiB", j.Profile, l.JobMemoryMiB)
		}
	}
	prev, seen := s.state.Writers[l.Owner]
	switch {
	case seen && l.Seq <= prev.Seq:
		return errors.New("lease: replayed")
	case seen && prev.Name != l.Writer && s.held(now, l.Owner, prev):
		return errors.New("lease: competing writer")
	}
	s.state.Writers[l.Owner] = writer{Name: l.Writer, Seq: l.Seq, Expires: l.Expires}
	if err := s.save(); err != nil {
		if seen {
			s.state.Writers[l.Owner] = prev
		} else {
			delete(s.state.Writers, l.Owner)
		}
		return err
	}
	l.until = s.clock().Add(l.Expires.Sub(now))
	s.leases[l.Owner] = l
	return nil
}

// held reports that prev, another writer's record, may still carry authority. A
// record expiring further off than any lease can is from before the clock was
// set back, so only the supervisor's own clock can tell. A lease this process
// accepted runs out at its until. One accepted earlier had at most the longest
// lifetime left when this process opened the ledger.
func (s *Supervisor) held(now time.Time, owner int64, prev writer) bool {
	if left := prev.Expires.Sub(now); left <= MaxLease+ClockSkew {
		return left > 0
	}
	until := s.opened.Add(MaxLease + ClockSkew)
	if l, ok := s.leases[owner]; ok {
		until = l.until
	}
	return s.clock().Before(until)
}

// Drain applies a launcher's request. A drain closes admission at once; Released
// reports when the memory is back. It stays closed until that holder resumes or
// the host reboots.
func (s *Supervisor) Drain(now time.Time, raw, sig []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return os.ErrClosed
	}
	var d DrainRequest
	if err := decode(raw, &d); err != nil {
		return fmt.Errorf("drain: %w", err)
	}
	if !verified(s.cfg.Launcher, drainContext, raw, sig) {
		return errors.New("drain: not authenticated")
	}
	if err := s.addressed(now, d.Host, d.Boot, d.Expires); err != nil {
		return fmt.Errorf("drain: %w", err)
	}
	if d.Holder == "" || len(d.Holder) > maxHolder || d.Seq <= s.state.DrainSeq {
		return errors.New("drain: malformed or replayed")
	}
	if !d.Resume && len(s.state.Holders) >= maxHolders && !slices.Contains(s.state.Holders, d.Holder) {
		return errors.New("drain: too many holders")
	}
	before, seq := slices.Clone(s.state.Holders), s.state.DrainSeq
	s.state.DrainSeq = d.Seq
	s.state.Holders = slices.DeleteFunc(s.state.Holders, func(h string) bool { return h == d.Holder })
	if !d.Resume {
		s.state.Holders = append(s.state.Holders, d.Holder)
		// Only an inventory sampled after this can prove the host is free.
		s.mark(now)
		s.samples, s.sampled = 0, time.Time{}
		select {
		case s.drained <- struct{}{}:
		default: // one is already waiting
		}
	}
	err := s.save()
	// An unsaved drain still applies; an unsaved resume must not.
	if err != nil && d.Resume {
		s.state.Holders, s.state.DrainSeq = before, seq
		_ = s.save() // the resume may be on disk, so write the drain back now
	}
	return err
}

// Released is the receipt a launcher waits for before loading a model: its drain
// is on disk, and an inventory sampled after the latest drain, and still fresh,
// shows no guest left. It does not say how much memory is free. A restart starts
// the sample count again. The inventory's age is read from both the caller's time
// and the supervisor's clock, so neither an old now nor a clock set back keeps it
// fresh.
func (s *Supervisor) Released(now time.Time, holder string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return false
	}
	return slices.Contains(s.state.Holders, holder) && len(s.state.Guests) == 0 && s.samples >= receiptSamples &&
		s.emptyAt.After(s.state.Cutoff) && now.Sub(s.emptyAt) >= 0 && now.Sub(s.emptyAt) < sampleFresh &&
		s.since(s.inventoried) < sampleFresh &&
		s.save() == nil // writes only if an earlier write failed
}

// Drained signals that a drain was applied since the last receive.
func (s *Supervisor) Drained() <-chan struct{} { return s.drained }

// AwaitsSamples reports that a drain of a host with no guest committed or listed
// still lacks distinct samples for its receipt, so the next one is worth taking
// early. It changes nothing about what a receipt needs.
func (s *Supervisor) AwaitsSamples() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lock != nil && len(s.state.Holders) > 0 && len(s.state.Guests) == 0 && s.strays == 0 && s.samples < receiptSamples
}

// DrainState is what a launcher needs to address its next request and to tell
// whether its drain still holds.
type DrainState struct {
	Boot string // empty until the first valid sample
	Seq  uint64 // the newest drain request applied in this boot
	Held bool
}

// DrainState reads the ledger for one holder. It changes nothing.
func (s *Supervisor) DrainState(holder string) (DrainState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return DrainState{}, os.ErrClosed
	}
	return DrainState{Boot: s.boot, Seq: s.state.DrainSeq, Held: slices.Contains(s.state.Holders, holder)}, nil
}
