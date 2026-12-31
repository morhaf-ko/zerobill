package registration

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// sdkHost is one listening guest on the real Linux host and registrar, with
// withdrawal on in both and the pinned SDK against a fake service.
type sdkHost struct {
	t           *testing.T
	f           *fake
	a           *actions
	r           *Registrar
	h           *linuxhost.Host
	u           *oneUnit
	record, dir string
}

func newSDKHost(t *testing.T) *sdkHost {
	f := newFake(t, "acme", 1, 10)
	s := &sdkHost{t: t, f: f, a: newActions(t, f), u: &oneUnit{}, record: newRecord(t), dir: t.TempDir()}
	if err := linuxhost.Init(filepath.Join(s.dir, "slots.json")); err != nil {
		t.Fatal(err)
	}
	s.open()
	guest := supervisor.Guest{Name: "zb-1", Owner: 1, Profile: "standard", RAMMiB: 4608, CPUs: 2, Want: supervisor.Job{Repo: 10}}
	if err := s.h.Start(t.Context(), guest); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a listener", func() bool { return s.observe().Ready })
	return s
}

func (s *sdkHost) open() {
	s.t.Helper()
	s.r = openWithdrawing(s.t, s.record, s.f, s.a)
	h, err := linuxhost.Open(linuxhost.Config{Enabled: true, Withdrawal: true, Host: "studio", Repos: map[int64][]int64{1: {10}},
		Slots:     []linuxhost.Slot{{Profile: "standard", MemoryMiB: 4096, CPUs: 2, Unit: "zb.service"}},
		Systemctl: "/usr/bin/systemctl", CredentialDir: filepath.Join(s.dir, "jit")},
		filepath.Join(s.dir, "slots.json"), s.r, s.u, nil, s.u.run)
	if err != nil {
		s.t.Fatal(err)
	}
	s.h = h
	s.t.Cleanup(func() { h.Close() })
}

func (s *sdkHost) restart() {
	s.t.Helper()
	if err := errors.Join(s.h.Close(), s.r.Close()); err != nil {
		s.t.Fatal(err)
	}
	s.open()
}

func (s *sdkHost) observe() supervisor.GuestState {
	s.t.Helper()
	o, err := s.h.Observe(s.t.Context())
	if err != nil || len(o.Guests) != 1 {
		s.t.Fatalf("observe %+v, %v", o.Guests, err)
	}
	return o.Guests[0]
}

func (s *sdkHost) unit(change func(*oneUnit)) {
	s.u.mu.Lock()
	defer s.u.mu.Unlock()
	change(s.u)
}

// stops reports how often the unit was asked to stop and whether it runs.
func (s *sdkHost) stops() (n int, active bool) {
	s.unit(func(u *oneUnit) { n, active = u.stops, u.active })
	return n, active
}

// kept requires that the guest cannot be stopped or released.
func (s *sdkHost) kept() {
	s.t.Helper()
	busy, err := s.h.Withdraw(s.t.Context(), "zb-1")
	if err == nil && !busy {
		s.t.Fatal("withdrawn")
	}
	for range 3 {
		if err := s.h.Destroy(s.t.Context(), "zb-1"); err == nil {
			s.t.Fatal("destroyed")
		}
	}
	if n, active := s.stops(); n != 0 || !active {
		s.t.Fatalf("stopped %d times, active %v", n, active)
	}
	s.observe()
}

func (s *sdkHost) released() {
	s.t.Helper()
	eventually(s.t, "an empty slot", func() bool { return s.h.Destroy(s.t.Context(), "zb-1") == nil })
	if o, err := s.h.Observe(s.t.Context()); err != nil || len(o.Guests) != 0 {
		s.t.Fatalf("leftovers %+v, %v", o.Guests, err)
	}
}

func (s *sdkHost) withdraw() {
	s.t.Helper()
	if busy, err := s.h.Withdraw(s.t.Context(), "zb-1"); err != nil || busy {
		s.t.Fatalf("withdraw: %v, %v", busy, err)
	}
}

func TestIdleGuestIsReleasedOnlyWithItsMemory(t *testing.T) {
	s := newSDKHost(t)
	s.unit(func(u *oneUnit) { u.held = 512 })
	s.withdraw()
	eventually(t, "held memory", func() bool {
		err := s.h.Destroy(t.Context(), "zb-1")
		n, active := s.stops()
		return errors.Is(err, supervisor.ErrPending) && n == 1 && !active
	})
	for range 20 {
		if err := s.h.Destroy(t.Context(), "zb-1"); err == nil {
			t.Fatal("released a slot that still holds memory")
		}
	}
	s.unit(func(u *oneUnit) { u.held = 0 })
	s.released()
	if s.a.count("remove") != 1 || len(s.f.deleted) != 0 {
		t.Fatalf("SDK %v, REST %v", s.a.calls, s.f.deleted)
	}
}

func TestGuestAssignedBeforeStartIsKept(t *testing.T) {
	s := newSDKHost(t)
	s.f.set(func(*fake) { s.a.reply["remove"] = exception(400, "JobStillRunningException") })
	if busy, err := s.h.Withdraw(t.Context(), "zb-1"); err != nil || !busy {
		t.Fatalf("withdraw: %v, %v", busy, err)
	}
	s.kept()
	s.restart()
	s.kept()
}

func TestJobShownAfterRemovalKeepsTheGuest(t *testing.T) {
	s := newSDKHost(t)
	s.f.set(func(f *fake) { s.a.after = func() { f.assign(101, name) } })
	if busy, err := s.h.Withdraw(t.Context(), "zb-1"); err != nil || !busy {
		t.Fatalf("withdraw: %v, %v", busy, err)
	}
	s.kept()
}

func TestLostReplyKeepsTheGuestUntilItExits(t *testing.T) {
	s := newSDKHost(t)
	s.f.set(func(*fake) { s.a.lost = true })
	s.kept()
	s.restart()
	s.kept()
	if s.a.count("remove") != 1 {
		t.Fatalf("removed again: %v", s.a.calls)
	}
	// A runner whose registration is gone leaves by itself, which needs no proof.
	s.unit(func(u *oneUnit) { u.active = false })
	s.withdraw()
	s.released()
	if n, _ := s.stops(); n != 0 {
		t.Fatalf("stopped %d times", n)
	}
	// The released slot and a restart leave the repository held.
	s.restart()
	if _, err := s.r.Scope(t.Context(), 1, 10); err == nil || !strings.Contains(err.Error(), "is held") {
		t.Fatalf("scope after a lost reply: %v", err)
	}
	if _, err := s.r.Register(t.Context(), 1, 10, "studio-zb-2", "standard"); err == nil {
		t.Fatal("registered in a held repository")
	}
}

// The service confirmed the removal and the process died before the host saved
// it: the registrar's record answers, without a second removal.
func TestCrashAfterConfirmation(t *testing.T) {
	s := newSDKHost(t)
	if err := s.r.Withdraw(t.Context(), 1, 10, name); err != nil {
		t.Fatal(err)
	}
	s.restart()
	s.withdraw()
	s.released()
	if n, _ := s.stops(); n != 1 || s.a.count("remove") != 1 {
		t.Fatalf("%d stops, %v", n, s.a.calls)
	}
}

func TestBusyWorkSurvivesARestartAfterWithdrawal(t *testing.T) {
	s := newSDKHost(t)
	s.withdraw()
	s.restart()
	// GitHub refuses such a removal; if a job shows anyway, nothing stops it.
	s.f.set(func(f *fake) { f.assign(101, name) })
	if err := s.h.Destroy(t.Context(), "zb-1"); err == nil {
		t.Fatal("destroyed")
	}
	if n, active := s.stops(); n != 0 || !active {
		t.Fatalf("stopped %d times, active %v", n, active)
	}
}
