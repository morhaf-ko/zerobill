package hostmeter_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/hostmeter"
)

const background = "background"

// declare runs a VM beside the slots and pins it, with a lane's size.
func (s *studio) declare() {
	s.t.Helper()
	m := s.m
	disk := filepath.Join(m.home, background, "disk")
	if err := errors.Join(os.Mkdir(filepath.Dir(disk), 0o700), os.WriteFile(disk, []byte(background), 0o600)); err != nil {
		s.t.Fatal(err)
	}
	info, err := os.Lstat(disk)
	if err != nil {
		s.t.Fatal(err)
	}
	stat := info.Sys().(*syscall.Stat_t)
	m.instances[background], m.autostart[background] = "Running", "io.lima-vm.autostart."+background
	m.boot(background)
	s.background = &hostmeter.BackgroundVM{Name: background, LimaHome: m.home, Autostart: m.autostart[background],
		CPUs: 2, MemoryMiB: 4096, OverheadMiB: 512, OverheadCPUs: 1, Device: uint64(stat.Dev), Inode: stat.Ino}
}

// Beside the declared VM a guest is charged in full and never released, not even
// when no VM runs at all. The host agent disables its driver beside one. This
// driver is enabled, to show the accounting.
func TestStudioLendsBesideADeclaredBackgroundVM(t *testing.T) {
	s := newStudio(t)
	m := s.m
	s.declare()
	s.restart(true)
	if r := s.tick(); r.Reason != "baseline" {
		t.Fatalf("%+v", r)
	}
	// 16 GiB less the margin holds three guests of 4352 MiB, but only two once
	// the background VM's 4608 MiB are reserved.
	s.started("zb-1")
	s.started("zb-2")
	s.held("a third guest", "memory", 2)

	m.shutDown("lane1")
	for range 3 {
		s.held("an exit beside the background VM", "attribution", 2)
		time.Sleep(time.Millisecond)
	}
	m.shutDown("lane2")
	m.shutDown(background)
	for range 3 {
		s.held("no VM at all", "unaccounted", 2)
		time.Sleep(time.Millisecond)
	}
	if gap := s.meter.Gaps()["lane1"]; !strings.Contains(gap, "no slot is released") {
		t.Fatalf("gap %q", gap)
	}
}

func TestBackgroundVMVouchesOnlyWhenVerified(t *testing.T) {
	for name, tc := range map[string]struct {
		change    func(*studio)
		want      string // in the running slot's gap, empty when accounted
		autostart bool
	}{
		"as declared":     {func(*studio) {}, "", false},
		"a new process":   {func(s *studio) { s.m.kill(background); s.m.boot(background) }, "", false},
		"missing":         {func(s *studio) { delete(s.m.instances, background); s.m.kill(background) }, "not listed as running", false},
		"stopped":         {func(s *studio) { s.m.instances[background] = "Stopped"; s.m.kill(background) }, "not listed as running", false},
		"other CPUs":      {func(s *studio) { s.background.CPUs = 4 }, "declared size", false},
		"other memory":    {func(s *studio) { s.background.MemoryMiB = 8192 }, "declared size", false},
		"other home":      {func(s *studio) { s.background.LimaHome += "2" }, "declared Lima home", false},
		"other disk":      {func(s *studio) { s.background.Inode++ }, "declared disk", false},
		"other device":    {func(s *studio) { s.background.Device++ }, "declared disk", false},
		"other autostart": {func(s *studio) { s.m.autostart[background] = "io.lima-vm.autostart.other" }, "declared autostart", true},
		"no autostart":    {func(s *studio) { delete(s.m.autostart, background) }, "declared autostart", false},
		"a CI autostart":  {func(s *studio) { s.m.autostart["lane1"] = "io.lima-vm.autostart.lane1" }, "", true},
		"another VM":      {func(s *studio) { s.m.boot("") }, "VM processes for", false},
		"a process replaced during the check": {func(s *studio) {
			s.m.opening = func() { s.m.kill(background); s.m.boot(background) }
		}, "VM processes changed during the check", false},
		"a disk replaced during the check": {func(s *studio) {
			disk := filepath.Join(s.m.home, background, "disk")
			s.m.opening = func() {
				_ = os.Rename(disk, disk+".old")
				_ = os.WriteFile(disk, nil, 0o600)
			}
		}, "changed during the check", false},
		"its disk open in no process": {func(s *studio) { s.m.kill(background); s.m.boot("") }, "exit status 1", false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStudio(t)
			s.declare()
			if _, err := s.m.run(context.Background(), nil, limactl, "--tty=false", "clone", "lane1"); err != nil {
				t.Fatal(err)
			}
			s.m.instances["lane1"] = "Running"
			s.m.boot("lane1")
			tc.change(s)
			// A change during the check is for the sample below, not the warm-up.
			opening := s.m.opening
			s.m.opening = nil
			s.restart(true)
			s.m.opening = opening
			if err := s.meter.Collect(context.Background()); err != nil {
				t.Fatal(err)
			}
			got, err := s.meter.Sample(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			gap := s.meter.Gaps()["lane1"]
			if got.VMsAccounted != (tc.want == "") || got.Unmeasured["lane1"] != (tc.want == "") ||
				!strings.Contains(gap, tc.want) || got.Autostart != tc.autostart {
				t.Fatalf("accounted %v, unmeasured %v, autostart %v, gap %q", got.VMsAccounted, got.Unmeasured, got.Autostart, gap)
			}
			// Nine idle CPUs less the VM's and its overhead's, and its whole memory.
			b := s.background
			if got.GrowthMiB != b.MemoryMiB+b.OverheadMiB || got.CPUs != 9-b.CPUs-b.OverheadCPUs {
				t.Fatalf("growth %d MiB, %d CPUs", got.GrowthMiB, got.CPUs)
			}
		})
	}
}

// A declared VM that is replaced, or unverified for one collection, has its
// use watched for a whole window again.
func TestBackgroundVMChangeWarmsUpAgain(t *testing.T) {
	replace := func(m *mac) { m.kill(background); m.boot(background) }
	for name, tc := range map[string]struct{ disturb, restore func(*mac) }{
		"replaced between collections":   {replace, func(*mac) {}},
		"replaced while the meter reads": {func(m *mac) { m.measuring = func() { replace(m) } }, func(*mac) {}},
		"unverified once": {func(m *mac) { delete(m.autostart, background) },
			func(m *mac) { m.autostart[background] = "io.lima-vm.autostart." + background }},
		"unreadable once": {func(m *mac) { m.instances[""] = "Stopped" }, func(m *mac) { delete(m.instances, "") }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStudio(t)
			s.declare()
			m := s.m
			m.clock = time.Unix(1_000_000, 0)
			meter, err := hostmeter.New(hostmeter.Config{OS: "darwin", Slots: studioSlots, Limactl: limactl,
				LimaBase: "zerobill-base", Heartbeat: s.beat, Horizon: 2 * time.Minute, DiskMBps: hostmeter.Limits{Elevated: 100, Severe: 400},
				ConservativeAccounting: true, Background: s.background}, hostmeter.Readers{Run: m.run,
				Now: func() time.Time { m.mu.Lock(); defer m.mu.Unlock(); return m.clock },
				Probe: func(context.Context) error {
					m.mu.Lock()
					defer m.mu.Unlock()
					m.clock = m.clock.Add(time.Millisecond)
					return nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			// after collects 5 seconds on, and reports whether the sample vouches
			// for every VM.
			after := func(change func(*mac)) (bool, error) {
				m.mu.Lock()
				m.clock = m.clock.Add(5 * time.Second)
				change(m)
				m.mu.Unlock()
				_ = meter.Collect(context.Background())
				got, err := meter.Sample(context.Background())
				return got.VMsAccounted, err
			}
			warm := func() {
				t.Helper()
				for range 6 {
					_, _ = after(func(*mac) {})
				}
				if ok, err := after(func(*mac) {}); !ok || err != nil {
					t.Fatalf("not warmed up: %v, %v", ok, err)
				}
			}
			warm()
			if ok, err := after(tc.disturb); ok && err == nil {
				t.Fatal("the disturbed collection vouched")
			}
			if _, err := after(tc.restore); err == nil || !strings.Contains(err.Error(), "warming up") {
				t.Fatalf("after the change: %v", err)
			}
			warm()
		})
	}
}

func TestBackgroundVMDeclarationIsRefused(t *testing.T) {
	for name, change := range map[string]func(*hostmeter.Config){
		"without conservative accounting": func(c *hostmeter.Config) { c.ConservativeAccounting = false },
		"a slot's name":                   func(c *hostmeter.Config) { c.Background.Name = "lane1" },
		"the base's name":                 func(c *hostmeter.Config) { c.Background.Name = "zerobill-base" },
		"a path for a name":               func(c *hostmeter.Config) { c.Background.Name = "a/b" },
		"a relative home":                 func(c *hostmeter.Config) { c.Background.LimaHome = "lima" },
		"no autostart identifier":         func(c *hostmeter.Config) { c.Background.Autostart = "" },
		"no disk identity":                func(c *hostmeter.Config) { c.Background.Inode = 0 },
		"no overhead":                     func(c *hostmeter.Config) { c.Background.OverheadMiB = 0 },
		"a size that would overflow":      func(c *hostmeter.Config) { c.Background.MemoryMiB = int(^uint(0) >> 1) },
		"a CPU overhead that would overflow": func(c *hostmeter.Config) {
			c.Background.OverheadCPUs = int(^uint(0) >> 1)
		},
	} {
		cfg := hostmeter.Config{OS: "darwin", Slots: studioSlots, Limactl: limactl, LimaBase: "zerobill-base",
			Heartbeat: "/state/heartbeat", Horizon: time.Minute, DiskMBps: hostmeter.Limits{Elevated: 1, Severe: 2},
			ConservativeAccounting: true, Background: &hostmeter.BackgroundVM{Name: background, LimaHome: "/lima",
				Autostart: "id", CPUs: 1, MemoryMiB: 1, OverheadMiB: 1, Device: 1, Inode: 1}}
		change(&cfg)
		r := hostmeter.Readers{Run: (&mac{}).run, Now: time.Now, Probe: func(context.Context) error { return nil }}
		if _, err := hostmeter.New(cfg, r); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
