package hostmeter

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/linuxhost"
)

const (
	slot1  = "zerobill-slot1.service"
	slot2  = "zerobill-slot2.service"
	group1 = "/ci.slice/" + slot1
	lane1  = "lane1"
	lane2  = "lane2"
)

// fakeHost answers every reader from fixtures. Nothing touches this machine.
type fakeHost struct {
	mu       sync.Mutex
	clock    time.Time
	files    map[string]string
	commands map[string]string // by program name, plus the unit for systemctl
	fail     map[string]error  // by the same key
	probeErr error
	calls    []string
	onCall   func(string)
}

func (f *fakeHost) readers() Readers {
	return Readers{
		Run: func(_ context.Context, _ []byte, path string, args ...string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			key := filepath.Base(path)
			if key == "systemctl" {
				key += " " + args[len(args)-1]
			}
			f.calls = append(f.calls, path+" "+strings.Join(args, " "))
			if f.onCall != nil {
				f.onCall(key)
			}
			out, ok := f.commands[key]
			if !ok {
				return nil, fmt.Errorf("unexpected command %s", key)
			}
			return []byte(out), f.fail[key]
		},
		ReadFile: func(path string) ([]byte, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			out, ok := f.files[path]
			if !ok {
				return nil, fs.ErrNotExist
			}
			return []byte(out), nil
		},
		Probe: func(context.Context) error {
			f.advance(3 * time.Millisecond)
			return f.probeErr
		},
		Now: func() time.Time {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.clock
		},
	}
}

func (f *fakeHost) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock = f.clock.Add(d)
}

func (f *fakeHost) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func unitShow(unit, state, group string) string {
	return "Id=" + unit + "\nLoadState=loaded\nActiveState=" + state + "\nControlGroup=" + group +
		"\nJob=\nInvocationID=run-1\nUnitFileState=static\nRestart=no\n"
}

func meminfo(availableGiB, swapFreeKiB int) string {
	return fmt.Sprintf("MemTotal:       33554432 kB\nMemFree:         1000000 kB\nMemAvailable:   %d kB\nSwapTotal:       2097152 kB\nSwapFree:       %d kB\n",
		availableGiB<<20, swapFreeKiB)
}

// procStat has six cores. busy and idle are cumulative ticks.
func procStat(busy, idle int) string {
	out := fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0 0 0\n", busy, idle)
	for i := range 6 {
		out += fmt.Sprintf("cpu%d 1 0 0 1 0 0 0 0 0 0\n", i)
	}
	return out + "intr 1 2 3\n"
}

func psi(avg10 string) string {
	return "some avg10=" + avg10 + " avg60=0.00 avg300=0.00 total=0\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n"
}

// linuxFixture runs one job in slot1, using 1 GiB and no CPU yet.
func linuxFixture() *fakeHost {
	cg := cgroupRoot + group1
	return &fakeHost{
		clock: time.Unix(1_000_000, 0),
		files: map[string]string{
			bootID:                  "boot-1\n",
			"/proc/meminfo":         meminfo(17, 2097152),
			"/proc/stat":            procStat(1000, 9000),
			"/proc/pressure/memory": psi("0.00"),
			"/proc/pressure/io":     psi("0.00"),
			cg + "/memory.current":  "3221225472\n",
			cg + "/memory.stat":     "anon 1006632960\nfile 2147483648\nshmem 33554432\nslab_unreclaimable 16777216\nkernel_stack 8388608\npagetables 8388608\n",
			cg + "/cpu.stat":        "usage_usec 1000000\nuser_usec 900000\n",
		},
		commands: map[string]string{
			"systemctl " + slot1: unitShow(slot1, "active", group1),
			"systemctl " + slot2: unitShow(slot2, "inactive", ""),
		},
		fail: map[string]error{},
	}
}

func linuxConfig(dir string) Config {
	return Config{OS: "linux", Systemctl: "/usr/bin/systemctl", Heartbeat: filepath.Join(dir, "heartbeat"),
		Slots:   []linuxhost.Slot{{Unit: slot1}, {Unit: slot2}},
		Horizon: 2 * time.Minute, MemoryStall: Limits{5, 20}, IOStall: Limits{10, 40}}
}

func newMeter(t *testing.T, cfg Config, f *fakeHost) *Meter {
	t.Helper()
	m, err := New(cfg, f.readers())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// warm collects until the history is long enough, and returns the sample.
func warm(t *testing.T, m *Meter, f *fakeHost) linuxhost.Sample {
	t.Helper()
	for range 3 {
		if err := m.Collect(context.Background()); err == nil || !strings.Contains(err.Error(), "warming up") {
			t.Fatalf("want warm-up, got %v", err)
		}
		if _, err := m.Sample(context.Background()); err == nil {
			t.Fatal("a sample came out during warm-up")
		}
		advanceTicks(f)
	}
	return collect(t, m)
}

// advanceTicks passes ten seconds in which a sixth of the six cores were busy.
func advanceTicks(f *fakeHost) {
	f.advance(10 * time.Second)
	f.set(func() {
		if f.files == nil {
			return
		}
		var busy, idle int
		fmt.Sscanf(f.files["/proc/stat"], "cpu %d 0 0 %d", &busy, &idle)
		f.files["/proc/stat"] = procStat(busy+1000, idle+5000)
	})
}

func collect(t *testing.T, m *Meter) linuxhost.Sample {
	t.Helper()
	if err := m.Collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	s, err := m.Sample(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLinuxSample(t *testing.T) {
	f := linuxFixture()
	m := newMeter(t, linuxConfig(t.TempDir()), f)
	s := warm(t, m, f)
	// 1 GiB of anonymous, shared and unreclaimable kernel memory. The 2 GiB of
	// cache in the group is not held.
	if s.Boot != "boot-1" || s.AvailableMiB != 17*1024 || s.ResidentMiB[slot1] != 1024 || s.GrowthMiB != 0 ||
		s.SwapMiB != 0 || s.Pressure != 0 || s.ServiceLatency != 3*time.Millisecond || s.Autostart {
		t.Fatalf("sample %+v", s)
	}
	if held, listed := s.ResidentMiB[slot2]; !listed || held != 0 {
		t.Fatalf("the inactive unit reads %d, %v", held, listed)
	}
	// One of six cores was busy and the slot used none of it.
	if s.CPUs != 5 {
		t.Fatalf("CPUs %d, want 5", s.CPUs)
	}
	if !s.At.Before(f.readers().Now()) || !s.Watchdog.IsZero() || m.Gaps()[watchdogGap] == "" {
		t.Fatalf("at %v, watchdog %v, gaps %v", s.At, s.Watchdog, m.Gaps())
	}

	// The same core's worth of use by the slot's job is not local work.
	advanceTicks(f)
	f.set(func() { f.files[cgroupRoot+group1+"/cpu.stat"] = "usage_usec 11000000\n" })
	if s = collect(t, m); s.CPUs != 6 {
		t.Fatalf("CPUs %d with the busy core attributed to the slot", s.CPUs)
	}
	// A new run of the unit has counters of its own, so nothing is deducted.
	advanceTicks(f)
	f.set(func() {
		f.commands["systemctl "+slot1] = strings.Replace(unitShow(slot1, "active", group1), "run-1", "run-2", 1)
		f.files[cgroupRoot+group1+"/cpu.stat"] = "usage_usec 90000000\n"
	})
	if s = collect(t, m); s.CPUs != 5 {
		t.Fatalf("CPUs %d after the unit restarted", s.CPUs)
	}

	advanceTicks(f)
	f.set(func() {
		f.files["/proc/meminfo"] = meminfo(17, 2097151) // 1 KiB swapped
		f.files["/proc/pressure/io"] = psi("12.50")
	})
	if s = collect(t, m); s.SwapMiB != 1 || s.Pressure != 1 {
		t.Fatalf("swap %d pressure %d", s.SwapMiB, s.Pressure)
	}
	advanceTicks(f)
	f.set(func() { f.files["/proc/pressure/memory"] = psi("20.00") })
	if s = collect(t, m); s.Pressure != 2 {
		t.Fatalf("pressure %d, want severe", s.Pressure)
	}
}

// A guest booting in a slot that was empty must not count as local work too.
func TestFirstRunOfAnEmptyUnitIsNotLocalWork(t *testing.T) {
	for name, tt := range map[string]struct {
		before string // slot1 one collection earlier, without a control group
		cpus   int
	}{
		"proven empty": {"inactive", 2},
		"unknown":      {"activating", 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := linuxFixture()
			f.commands["systemctl "+slot1] = unitShow(slot1, tt.before, "")
			m := newMeter(t, linuxConfig(t.TempDir()), f)
			warm(t, m, f)
			f.advance(10 * time.Second)
			f.set(func() {
				// Four CPUs: 1.5 busy locally and 2 by the guest for ten seconds.
				var busy, idle int
				fmt.Sscanf(f.files["/proc/stat"], "cpu %d 0 0 %d", &busy, &idle)
				stat := fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0 0 0\n", busy+3500, idle+500)
				for i := range 4 {
					stat += fmt.Sprintf("cpu%d 1 0 0 1 0 0 0 0 0 0\n", i)
				}
				f.files["/proc/stat"] = stat
				f.files[cgroupRoot+group1+"/cpu.stat"] = "usage_usec 20000000\n"
				f.commands["systemctl "+slot1] = unitShow(slot1, "active", group1)
			})
			if s := collect(t, m); s.CPUs != tt.cpus {
				t.Fatalf("CPUs %d, want %d", s.CPUs, tt.cpus)
			}
		})
	}
}

func TestGrowth(t *testing.T) {
	f := linuxFixture()
	cfg := linuxConfig(t.TempDir())
	cfg.DeclaredGrowthMiB = 100
	m := newMeter(t, cfg, f)
	if s := warm(t, m, f); s.GrowthMiB != 100 {
		t.Fatalf("growth %d, want the declared floor", s.GrowthMiB)
	}
	advanceTicks(f)
	f.set(func() { f.files["/proc/meminfo"] = meminfo(16, 2097152) })
	// 1 GiB appeared within 40 seconds of history, projected over two minutes.
	if s := collect(t, m); s.GrowthMiB != 3*1024 {
		t.Fatalf("growth %d, want 3072", s.GrowthMiB)
	}
	// The same rise inside a slot is the guest's own, not local growth.
	f, m = linuxFixture(), nil
	m = newMeter(t, linuxConfig(t.TempDir()), f)
	warm(t, m, f)
	advanceTicks(f)
	f.set(func() {
		f.files["/proc/meminfo"] = meminfo(16, 2097152)
		f.files[cgroupRoot+group1+"/memory.current"] = "4294967296"
		f.files[cgroupRoot+group1+"/memory.stat"] = "anon 2080374784\nshmem 33554432\nslab_unreclaimable 16777216\nkernel_stack 8388608\npagetables 8388608\n"
	})
	if s := collect(t, m); s.GrowthMiB != 0 || s.ResidentMiB[slot1] != 2048 {
		t.Fatalf("growth %d, resident %d", s.GrowthMiB, s.ResidentMiB[slot1])
	}
}

func TestLinuxMissingEvidenceIsAnError(t *testing.T) {
	for name, breakIt := range map[string]func(*fakeHost){
		"no boot id":           func(f *fakeHost) { delete(f.files, bootID) },
		"empty boot id":        func(f *fakeHost) { f.files[bootID] = "\n" },
		"no MemAvailable":      func(f *fakeHost) { f.files["/proc/meminfo"] = "MemTotal: 1 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n" },
		"no swap figures":      func(f *fakeHost) { f.files["/proc/meminfo"] = "MemTotal: 9 kB\nMemAvailable: 1 kB\n" },
		"no memory PSI":        func(f *fakeHost) { delete(f.files, "/proc/pressure/memory") },
		"IO PSI without some":  func(f *fakeHost) { f.files["/proc/pressure/io"] = "full avg10=0.00\n" },
		"no CPU lines":         func(f *fakeHost) { f.files["/proc/stat"] = "intr 1\n" },
		"counters stand still": func(f *fakeHost) { f.files["/proc/stat"] = procStat(1000, 9000) },
	} {
		t.Run(name, func(t *testing.T) {
			f := linuxFixture()
			m := newMeter(t, linuxConfig(t.TempDir()), f)
			warm(t, m, f)
			advanceTicks(f)
			f.set(func() { breakIt(f) })
			if err := m.Collect(context.Background()); err == nil {
				t.Fatal("collected anyway")
			}
			// The earlier measurement is not served in its place.
			if s, err := m.Sample(context.Background()); err == nil {
				t.Fatalf("sample %+v", s)
			}
		})
	}
}

// Only the probe's own failure says the service is unhealthy.
func TestOnlyTheProbeBlamesTheService(t *testing.T) {
	f := linuxFixture()
	m := newMeter(t, linuxConfig(t.TempDir()), f)
	warm(t, m, f)
	probe := m.r.Probe

	// The readings used up the time, so the probe never ran. Neither this nor
	// the next collection adds to the history, so only a second passes.
	f.advance(time.Second)
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	m.r.Probe = func(context.Context) error { t.Error("probed without time left"); return nil }
	if err := m.Collect(expired); err == nil || m.Gaps()[probeGap] != "" {
		t.Fatalf("error %v, gaps %v", err, m.Gaps())
	}
	// The collection was cancelled while the probe ran.
	f.advance(time.Second)
	cancelled, stop := context.WithCancel(context.Background())
	m.r.Probe = func(ctx context.Context) error { stop(); return ctx.Err() }
	if err := m.Collect(cancelled); !errors.Is(err, context.Canceled) || m.Gaps()[probeGap] != "" {
		t.Fatalf("error %v, gaps %v", err, m.Gaps())
	}
	m.r.Probe = probe
	advanceTicks(f)
	if s := collect(t, m); s.ServiceLatency != 3*time.Millisecond {
		t.Fatalf("latency %s after a collection that proved nothing", s.ServiceLatency)
	}

	// An answer that comes after the time is up is a failure all the same.
	advanceTicks(f)
	short, done := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer done()
	m.r.Probe = func(ctx context.Context) error { <-ctx.Done(); return nil }
	if err := m.Collect(short); !errors.Is(err, context.DeadlineExceeded) || m.Gaps()[probeGap] == "" {
		t.Fatalf("error %v, gaps %v", err, m.Gaps())
	}
}

func TestUnattributedUnitIsLeftOut(t *testing.T) {
	cg := cgroupRoot + group1
	for name, change := range map[string]func(*fakeHost){
		"command fails": func(f *fakeHost) { f.fail["systemctl "+slot1] = errors.New("no bus") },
		"not installed": func(f *fakeHost) {
			f.commands["systemctl "+slot1] = "Id=" + slot1 + "\nLoadState=not-found\nActiveState=inactive\n"
		},
		"an alias":             func(f *fakeHost) { f.commands["systemctl "+slot1] = unitShow("other.service", "inactive", "") },
		"active without group": func(f *fakeHost) { f.commands["systemctl "+slot1] = unitShow(slot1, "active", "") },
		"a job is queued": func(f *fakeHost) {
			f.commands["systemctl "+slot1] = strings.Replace(unitShow(slot1, "inactive", ""), "Job=", "Job=42", 1)
		},
		"another unit's group": func(f *fakeHost) {
			f.commands["systemctl "+slot1] = unitShow(slot1, "active", "/ci.slice/other.service")
		},
		"a relative group": func(f *fakeHost) {
			f.commands["systemctl "+slot1] = unitShow(slot1, "active", "/ci.slice/../"+slot1)
		},
		"no memory.current": func(f *fakeHost) { delete(f.files, cg+"/memory.current") },
		"no anon figure":    func(f *fakeHost) { f.files[cg+"/memory.stat"] = "shmem 0\n" },
		"no CPU figure":     func(f *fakeHost) { delete(f.files, cg+"/cpu.stat") },
		"restarted while read": func(f *fakeHost) {
			shows := 0
			f.onCall = func(key string) {
				if key == "systemctl "+slot1 {
					shows++
					run := fmt.Sprintf("run-%d", shows)
					f.commands[key] = strings.Replace(unitShow(slot1, "active", group1), "run-1", run, 1)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := linuxFixture()
			change(f)
			m := newMeter(t, linuxConfig(t.TempDir()), f)
			s := warm(t, m, f)
			if held, listed := s.ResidentMiB[slot1]; listed {
				t.Fatalf("slot reads %d MiB", held)
			}
			if _, listed := s.ResidentMiB[slot2]; !listed || m.Gaps()[slot1] == "" {
				t.Fatalf("resident %v, gaps %v", s.ResidentMiB, m.Gaps())
			}
		})
	}
}

func TestHeldMemoryNeverRoundsToZero(t *testing.T) {
	cg := cgroupRoot + group1
	f := linuxFixture()
	f.files[cg+"/memory.current"] = "4096"
	f.files[cg+"/memory.stat"] = "anon 0\nshmem 0\nslab_unreclaimable 4096\nkernel_stack 0\npagetables 0\n"
	m := newMeter(t, linuxConfig(t.TempDir()), f)
	if s := warm(t, m, f); s.ResidentMiB[slot1] != 1 {
		t.Fatalf("resident %d for a group that still holds memory", s.ResidentMiB[slot1])
	}
}

func TestAutostartIsReported(t *testing.T) {
	for _, property := range []string{"Restart=always", "UnitFileState=enabled", "TriggeredBy=ci.timer"} {
		f := linuxFixture()
		f.commands["systemctl "+slot2] = unitShow(slot2, "inactive", "") + property + "\n"
		m := newMeter(t, linuxConfig(t.TempDir()), f)
		if s := warm(t, m, f); !s.Autostart {
			t.Fatalf("%s was not reported", property)
		}
	}
}

func TestHistoryEndsAtRebootSleepAndClockSteps(t *testing.T) {
	for name, change := range map[string]func(*fakeHost){
		"reboot": func(f *fakeHost) { f.files[bootID] = "boot-2"; f.clock = f.clock.Add(10 * time.Second) },
		"sleep":  func(f *fakeHost) { f.clock = f.clock.Add(time.Hour) },
		"step":   func(f *fakeHost) { f.clock = f.clock.Add(-time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			f := linuxFixture()
			m := newMeter(t, linuxConfig(t.TempDir()), f)
			warm(t, m, f)
			f.set(func() { change(f) })
			if err := m.Collect(context.Background()); err == nil || !strings.Contains(err.Error(), "warming up") {
				t.Fatalf("want a new warm-up, got %v", err)
			}
		})
	}
}

func TestOldSampleIsRefused(t *testing.T) {
	f := linuxFixture()
	m := newMeter(t, linuxConfig(t.TempDir()), f)
	warm(t, m, f)
	f.advance(fresh)
	if s, err := m.Sample(context.Background()); err == nil {
		t.Fatalf("sample %+v", s)
	}
}

func TestHistoryStaysBounded(t *testing.T) {
	f := linuxFixture()
	m := newMeter(t, linuxConfig(t.TempDir()), f)
	warm(t, m, f)
	for range 2000 {
		f.advance(200 * time.Millisecond)
		f.set(func() { f.files["/proc/stat"] = procStat(1_000_000+len(f.calls), 9_000_000+len(f.calls)*5) })
		collect(t, m)
	}
	if limit := int(window/time.Second) + 2; len(m.history) > limit {
		t.Fatalf("%d points kept, want at most %d", len(m.history), limit)
	}
}

func TestWatchdog(t *testing.T) {
	ctx := context.Background()
	f := linuxFixture()
	cfg := linuxConfig(t.TempDir())
	m := newMeter(t, cfg, f)
	warm(t, m, f)
	w, err := OpenWatchdog(cfg.Heartbeat, "linux", f.readers())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	if _, err := OpenWatchdog(cfg.Heartbeat, "linux", f.readers()); err == nil {
		t.Fatal("two watchdogs took one heartbeat")
	}
	w.pid = os.Getpid() + 1
	sample := func() linuxhost.Sample {
		t.Helper()
		s, err := m.Sample(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	beatNow := func() {
		t.Helper()
		if err := w.Beat(ctx); err != nil {
			t.Fatal(err)
		}
	}
	unproven := func(why string) {
		t.Helper()
		if s := sample(); !s.Watchdog.IsZero() || m.Gaps()[watchdogGap] == "" {
			t.Fatalf("%s: watchdog %v", why, s.Watchdog)
		}
	}
	unproven("no beat yet")
	beatNow()
	if s := sample(); !s.Watchdog.Equal(f.readers().Now()) || m.Gaps()[watchdogGap] != "" {
		t.Fatalf("watchdog %v, gaps %v", s.Watchdog, m.Gaps())
	}

	w.pid = os.Getpid()
	beatNow()
	unproven("the meter's own process")
	w.pid = os.Getpid() + 1

	f.set(func() { f.files[bootID] = "boot-0" })
	beatNow()
	unproven("another boot")
	f.set(func() { f.files[bootID] = "boot-1" })

	beatNow()
	f.advance(time.Minute)
	collectErr := m.Collect(ctx) // a new history, which the next three complete
	for range 3 {
		advanceTicks(f)
		collectErr = m.Collect(ctx)
	}
	if collectErr != nil {
		t.Fatal(collectErr)
	}
	unproven("an old beat")

	beatNow()
	f.advance(-10 * time.Second) // the beat is now ahead of the clock
	if at, err := m.heartbeat("boot-1"); err == nil {
		t.Fatalf("accepted a beat from the future: %v", at)
	}
	f.advance(10 * time.Second)

	if err := os.Chmod(cfg.Heartbeat, 0o666); err != nil {
		t.Fatal(err)
	}
	unproven("writable by anyone")
	beatNow() // replaces the file, private again
	if sample().Watchdog.IsZero() {
		t.Fatal("a fresh private beat was refused")
	}

	// A dead watchdog leaves its last beat behind.
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	unproven("no process holds it")
	if err := w.Beat(ctx); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("beat after close: %v", err)
	}
}

func TestHTTPProbe(t *testing.T) {
	status := http.StatusNoContent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	ctx := context.Background()
	if err := HTTPProbe(server.URL)(ctx); err != nil {
		t.Fatal(err)
	}
	if err := HTTPProbe(server.URL + "/moved")(ctx); err == nil {
		t.Fatal("followed a redirect")
	}
	status = http.StatusServiceUnavailable
	if err := HTTPProbe(server.URL)(ctx); err == nil {
		t.Fatal("accepted an unhealthy service")
	}
}

func TestReadFileIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(path, make([]byte, maxRead+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(path); err == nil {
		t.Fatal("read an oversized file")
	}
}

func TestNewNeedsCalibration(t *testing.T) {
	r := linuxFixture().readers()
	for name, change := range map[string]func(*Config){
		"no OS":             func(c *Config) { c.OS = "" },
		"no slots":          func(c *Config) { c.Slots = nil },
		"duplicate slot":    func(c *Config) { c.Slots = []linuxhost.Slot{{Unit: slot1}, {Unit: slot1}} },
		"an option as unit": func(c *Config) { c.Slots = []linuxhost.Slot{{Unit: "--all"}} },
		"instance on linux": func(c *Config) { c.Slots = []linuxhost.Slot{{Instance: lane1}} },
		"no horizon":        func(c *Config) { c.Horizon = 0 },
		"no memory limits":  func(c *Config) { c.MemoryStall = Limits{} },
		"inverted IO":       func(c *Config) { c.IOStall = Limits{40, 10} },
		"relative path":     func(c *Config) { c.Systemctl = "systemctl" },
		"relative beat":     func(c *Config) { c.Heartbeat = "beat" },
		"darwin uncalibrated": func(c *Config) {
			*c = darwinConfig("/tmp")
			c.DiskMBps = Limits{}
		},
		"darwin without base": func(c *Config) {
			*c = darwinConfig("/tmp")
			c.LimaBase = ""
		},
	} {
		cfg := linuxConfig(t.TempDir())
		change(&cfg)
		if _, err := New(cfg, r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	r.Probe = nil
	if _, err := New(linuxConfig(t.TempDir()), r); err == nil {
		t.Error("accepted without a probe")
	}
}
