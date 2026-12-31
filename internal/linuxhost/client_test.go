package linuxhost

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// controlled is a host whose one unit slot goes through a real control core on a
// real socket, one connection at a time or several, like Accept=yes. The host
// and the control share one fakeNative; only the control's commands carry
// --job-mode=fail.
type controlled struct {
	*rig
	c *control

	mu     sync.Mutex
	frames []string
	// answer, when set, takes a request instead of the control. "" loses the
	// reply. ok false hands the request to the control after all.
	answer func(frame string) (reply string, ok bool)
}

func newControlled(t *testing.T) *controlled {
	t.Helper()
	// Socket paths are short: t.TempDir can pass the length limit.
	dir, err := os.MkdirTemp("", "zb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "slot1.sock")
	s := &controlled{}
	s.rig = newRig(t, unitConfig, withdrawal, func(c *Config) { c.Slots[0].Control = socket })
	s.c = &control{unit: unit, path: filepath.Join(dir, "slot1.json"), bootID: filepath.Join(dir, "boot_id"),
		systemd: &systemd{path: systemct, run: s.native.run}}
	s.reboot("boot-1")
	if err := InitControl(s.c.path, unit); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			serving.Go(func() {
				defer conn.Close()
				raw, err := io.ReadAll(conn)
				if err != nil {
					return
				}
				s.mu.Lock()
				s.frames = append(s.frames, strings.TrimSuffix(string(raw), "\n"))
				answer := s.answer
				s.mu.Unlock()
				if answer != nil {
					if reply, ok := answer(string(raw)); ok {
						io.WriteString(conn, reply)
						return
					}
				}
				if err := s.c.serve(context.Background(), replay{conn, bytes.NewReader(raw)}); err != nil {
					t.Log(err)
				}
			})
		}
	})
	t.Cleanup(func() {
		listener.Close()
		s.host.Close()
		serving.Wait()
		// The host never falls back to starting or stopping the unit itself.
		for _, direct := range []string{"start --no-block " + unit, "stop --no-block " + unit} {
			if s.native.called(direct) != 0 {
				t.Errorf("the host ran %q", direct)
			}
		}
	})
	return s
}

// replay hands the control a request that was already read off its connection.
type replay struct {
	net.Conn
	frame io.Reader
}

func (r replay) Read(p []byte) (int, error) { return r.frame.Read(p) }

// deliver runs a request that arrives late, and returns the control's reply.
func (s *controlled) deliver(frame string) string {
	s.t.Helper()
	client, server := socketPair(s.t)
	client.CloseWrite()
	if err := s.c.serve(context.Background(), replay{server, strings.NewReader(frame)}); err != nil {
		s.t.Log(err)
	}
	reply, err := io.ReadAll(client)
	if err != nil {
		s.t.Fatal(err)
	}
	return strings.TrimSuffix(string(reply), "\n")
}

func (s *controlled) on(answer func(string) (string, bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

// instead answers every request of verb with reply.
func (s *controlled) instead(verb, reply string) {
	s.on(func(frame string) (string, bool) { return reply, strings.HasPrefix(frame, verb+" ") })
}

func (s *controlled) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.frames)
}

func (s *controlled) reboot(id string) {
	s.t.Helper()
	if err := os.WriteFile(s.c.bootID, []byte(id+"\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *controlled) withdraw() {
	s.t.Helper()
	if busy, err := s.host.Withdraw(context.Background(), "zb-1"); busy || err != nil {
		s.t.Fatal(busy, err)
	}
}

// held requires that repeated calls keep the slot, its record and its
// registration file, and returns the last error.
func (s *controlled) held() (err error) {
	s.t.Helper()
	for range 4 {
		if err = s.destroy(); err == nil {
			s.t.Fatal("released", s.sent())
		}
	}
	if g := s.only(); g.Name != "zb-1" || s.credential() != secret {
		s.t.Fatalf("lost the slot: %+v, %q", g, s.credential())
	}
	return err
}

// emptied requires the slot to empty within the calls a clean release takes.
func (s *controlled) emptied() {
	s.t.Helper()
	var err error
	for range 6 {
		if err = s.destroy(); err == nil {
			if o := s.observe(); len(o.Guests) != 0 || s.credential() != "" {
				s.t.Fatal("left behind", o.Guests, s.credential())
			}
			return
		}
	}
	s.t.Fatal("not released", err, s.sent())
}

func TestControlledJobThroughTheSupervisor(t *testing.T) {
	for name, finish := range map[string]func(*controlled, *controller){
		"job runs and exits": func(s *controlled, c *controller) {
			s.assign(c.job)
			c.tick()
			s.auth.set(func(a *fakeAuthority) { a.runners = map[string]*Runner{} })
			c.ticks(2)
			if !slices.Equal(s.sent(), []string{"start zb-1"}) {
				s.t.Fatal("released a slot whose unit runs", s.sent())
			}
			s.exit()
			c.ticks(5)
		},
		"idle guest is drained": func(s *controlled, c *controller) {
			c.limit = 0
			c.ticks(7)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newControlled(t)
			c := newController(t, s.rig)
			c.ticks(2)
			if s.credential() != secret || !slices.Equal(s.sent(), []string{"start zb-1"}) {
				t.Fatalf("launch: %q, %v", s.credential(), s.sent())
			}
			finish(s, c)
			c.released()
			if sent := s.sent(); sent[len(sent)-1] != "release zb-1" || s.credential() != "" {
				t.Fatalf("sent %v, file %q", sent, s.credential())
			}
		})
	}
}

// Nothing but a whole "closed" line frees a slot, however idle its unit looks.
func TestOnlyClosedReleasesTheSlot(t *testing.T) {
	for name, reply := range map[string]string{
		"refused": "refused\n", "unknown": "unknown\n", "stopping": "stopping\n", "started": "started\n",
		"no reply": "", "torn": "closed", "repeated": "closed\nclosed\n", "padded": "closed \n",
		"too long": "closed\n" + strings.Repeat("x", 64),
	} {
		t.Run(name, func(t *testing.T) {
			s := newControlled(t)
			s.start()
			s.withdraw()
			s.exit()
			s.instead("release", reply)
			err := s.held()
			if errors.Is(err, supervisor.ErrPending) != (name == "stopping") {
				t.Fatal("alerting", err)
			}
			s.on(nil)
			s.emptied()
		})
	}
	t.Run("no socket", func(t *testing.T) {
		s := newControlled(t)
		s.start()
		s.withdraw()
		s.exit()
		socket := s.cfg.Slots[0].Control
		if err := os.Rename(socket, socket+".gone"); err != nil {
			t.Fatal(err)
		}
		if err := s.held(); errors.Is(err, supervisor.ErrPending) {
			t.Fatal("not alerted", err)
		}
		if err := os.Rename(socket+".gone", socket); err != nil {
			t.Fatal(err)
		}
		s.emptied()
	})
}

// A start that failed for whatever reason is still released before the slot and
// its registration file are used again.
func TestFailedStartIsReleased(t *testing.T) {
	for _, reply := range []string{"refused\n", "unknown\n", "closed\n", "started", ""} {
		t.Run(reply, func(t *testing.T) {
			s := newControlled(t)
			s.instead("start", reply)
			s.start()
			if g := s.only(); !g.Done || g.Ready {
				t.Fatalf("failed start %+v", g)
			}
			s.withdraw()
			// The launch's failure is not reported as the release's.
			if err := s.destroy(); !errors.Is(err, supervisor.ErrPending) {
				t.Fatal(err)
			}
			s.emptied()
			if !slices.Equal(s.sent(), []string{"start zb-1", "release zb-1"}) {
				t.Fatal(s.sent())
			}
		})
	}
}

// A start whose answer was lost arrives after the release, when the file already
// holds the next guest's registration, or before it.
func TestDelayedStart(t *testing.T) {
	lost := func(t *testing.T) *controlled {
		t.Helper()
		s := newControlled(t)
		s.instead("start", "")
		s.start()
		s.on(nil)
		s.withdraw()
		return s
	}
	t.Run("after the release", func(t *testing.T) {
		s := lost(t)
		s.emptied()
		if err := s.host.Start(context.Background(), guest("zb-2")); err != nil {
			t.Fatal(err)
		}
		s.host.work.Wait()
		for _, frame := range []string{"start zb-1\n", "release zb-1\n"} {
			// The release is stale: it must not stop the next generation.
			if got := s.deliver(frame); got != "refused" && got != "stopping" {
				t.Fatalf("%q: %s", frame, got)
			}
		}
		if s.native.called(" start ") != 1 || s.native.called(" stop ") != 0 {
			t.Fatal(s.native.calls)
		}
		if g := s.only(); g.Name != "zb-2" || !g.Ready || g.Done {
			t.Fatalf("next guest %+v", g)
		}
	})
	t.Run("before the release", func(t *testing.T) {
		s := lost(t)
		if got := s.deliver("start zb-1\n"); got != "started" {
			t.Fatal(got)
		}
		s.emptied()
		if s.native.called(" stop --no-block --job-mode=fail ") != 1 {
			t.Fatal("the late unit was not stopped by its control", s.native.calls)
		}
	})
}

// systemd never answered the control, so the slot is held until a reboot, through
// restarts of the host.
func TestUnansweredStartIsHeldUntilReboot(t *testing.T) {
	s := newControlled(t)
	s.native.fail[" start "] = errors.New("connection to systemd lost")
	s.start()
	s.native.set(func(f *fakeNative) { clear(f.fail) })
	s.withdraw()
	if err := s.held(); !errors.Is(err, supervisor.ErrPending) {
		t.Fatal(err)
	}
	s.restart()
	s.held()
	s.reboot("boot-2")
	s.restart()
	s.emptied()
}

// A restarted host asks again, and takes a measurement after the new answer
// rather than trusting when it first saw the exit.
func TestRestartAsksTheControlAgain(t *testing.T) {
	s := newControlled(t)
	s.start()
	s.withdraw()
	s.exit()
	s.destroy() // asks, and hears closed
	s.destroy() // records the exit
	s.restart()
	for range 2 {
		if err := s.destroy(); !errors.Is(err, supervisor.ErrPending) {
			t.Fatal(err)
		}
	}
	if err := s.destroy(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.sent(), []string{"start zb-1", "release zb-1", "release zb-1"}) {
		t.Fatal(s.sent())
	}
}

// within fails the test if call waits for a control.
func within(t *testing.T, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("waited for the control")
	}
}

// No call of the supervisor waits for a control that does not answer, and Close
// cancels the request.
func TestSilentControlBlocksNothing(t *testing.T) {
	for _, verb := range []string{"start", "release"} {
		t.Run(verb, func(t *testing.T) {
			s := newControlled(t)
			asked, answer := make(chan struct{}), make(chan struct{})
			s.on(func(frame string) (string, bool) {
				if !strings.HasPrefix(frame, verb+" ") {
					return "", false
				}
				asked <- struct{}{}
				<-answer
				return "", true
			})
			defer close(answer)
			if err := s.host.Start(context.Background(), guest("zb-1")); err != nil {
				t.Fatal(err)
			}
			if verb == "release" {
				s.host.work.Wait()
				s.withdraw()
				if err := s.host.Destroy(context.Background(), "zb-1"); !errors.Is(err, supervisor.ErrPending) {
					t.Fatal(err)
				}
			}
			<-asked
			within(t, func() {
				s.observe()
				for range 2 {
					if err := s.host.Destroy(context.Background(), "zb-1"); err == nil {
						t.Error("released without an answer")
					}
				}
				if err := s.host.Close(); err != nil {
					t.Error(err)
				}
			})
			s.open()
			if g := s.only(); g.Name != "zb-1" || s.credential() != secret {
				t.Fatalf("cancelling lost the slot: %+v", g)
			}
		})
	}
}

// The host gave up on a start the control is still running. Its release is
// refused until the control is done, then stops what started.
func TestReleaseMeetsARunningStart(t *testing.T) {
	s := newControlled(t)
	s.native.hold, s.native.held, s.native.release = " start ", make(chan struct{}), make(chan struct{})
	if err := s.host.Start(context.Background(), guest("zb-1")); err != nil {
		t.Fatal(err)
	}
	<-s.native.held
	s.restart()
	s.withdraw()
	if err := s.held(); errors.Is(err, supervisor.ErrPending) || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
	close(s.native.release)
	// The control holds its lock until it has replied.
	deadline := time.Now().Add(10 * time.Second)
	for s.native.called(" stop ") == 0 && time.Now().Before(deadline) {
		s.destroy()
	}
	s.emptied()
	if s.native.called(" stop ") != 1 {
		t.Fatal(s.native.calls)
	}
}

func TestAssignedJobIsNeverReleased(t *testing.T) {
	job := supervisor.Job{Repo: 10, Run: 100, ID: 9, Attempt: 1}
	s := newControlled(t)
	s.start()
	s.assign(job)
	if assigned, err := s.host.Withdraw(context.Background(), "zb-1"); !assigned || err != nil {
		t.Fatal(assigned, err)
	}
	if err := s.destroy(); err == nil {
		t.Fatal("destroyed a guest with a job")
	}
	s.auth.set(func(a *fakeAuthority) { a.runners["casa-zb-1"] = &Runner{Registered: true} })
	s.withdraw()
	// A job GitHub names late still comes before the release.
	s.assign(job)
	s.held()
	if !slices.Equal(s.sent(), []string{"start zb-1"}) {
		t.Fatal(s.sent())
	}
}

// Something else started the unit after the control closed it.
func TestUnitRunningAfterClosedIsHeld(t *testing.T) {
	s := newControlled(t)
	s.start()
	s.withdraw()
	s.exit()
	s.destroy()
	s.native.set(func(f *fakeNative) { f.units[unit]["ActiveState"] = "active" })
	if err := s.destroy(); err == nil || !strings.Contains(err.Error(), "operator must check") {
		t.Fatal(err)
	}
	s.held()
	if s.native.called(" stop ") != 0 {
		t.Fatal(s.native.calls)
	}
	s.exit()
	s.emptied()
}

func TestControlSlotBindings(t *testing.T) {
	second := func(c *Config, socket string) {
		s := c.Slots[0]
		s.Unit, s.Control = "zerobill-slot2.service", socket
		c.Slots = append(c.Slots, s)
	}
	for name, change := range map[string]func(*Config){
		"relative socket":    func(c *Config) { c.Slots[0].Control = "slot1.sock" },
		"user units":         func(c *Config) { c.UserUnits = true },
		"fenced":             func(c *Config) { c.Withdrawal = false },
		"instance slot":      func(c *Config) { *c = limaTestConfig("/srv"); c.Withdrawal, c.Slots[0].Control = true, "/run/s" },
		"one socket for two": func(c *Config) { second(c, "/run/zerobill/./slot1.sock") },
	} {
		cfg := unitConfig("/srv")
		cfg.Withdrawal, cfg.Slots[0].Control = true, "/run/zerobill/slot1.sock"
		change(&cfg)
		var fence Fence
		if !cfg.Withdrawal {
			fence = &fakeFence{}
		}
		if _, err := Open(cfg, filepath.Join(t.TempDir(), "slots.json"), &fakeAuthority{}, &fakeMeter{}, fence, (&fakeNative{}).run); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A held guest keeps the way it was started: without its control the host
	// would stop the unit itself and reuse a slot whose start was never sealed.
	for name, change := range map[string][2]string{
		"control removed": {"/run/zerobill/slot1.sock", ""},
		"control added":   {"", "/run/zerobill/slot1.sock"},
		"control moved":   {"/run/zerobill/slot1.sock", "/run/zerobill/other.sock"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, unitConfig, withdrawal, func(c *Config) { c.Slots[0].Control = change[0] })
			r.start()
			if err := r.host.Close(); err != nil {
				t.Fatal(err)
			}
			cfg := r.cfg
			cfg.Slots = slices.Clone(cfg.Slots)
			cfg.Slots[0].Control = change[1]
			if _, err := Open(cfg, r.path, r.auth, r.meter, nil, r.native.run); err == nil || !strings.Contains(err.Error(), "drain") {
				t.Fatal(err)
			}
		})
	}

	// A name the control would refuse could never be released.
	s := newControlled(t)
	for _, name := range []string{"zb-0", "zb-01", "zb-18446744073709551616"} {
		if err := s.host.Start(context.Background(), guest(name)); err == nil {
			t.Error("took a slot for", name)
		}
	}
	if o := s.observe(); len(o.Guests) != 0 || len(s.sent()) != 0 {
		t.Fatal(o.Guests, s.sent())
	}
}
