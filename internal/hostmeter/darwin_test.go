package hostmeter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/linuxhost"
)

const (
	sysctlOut = "boot-mac\n68719476736\n10\n1\ntotal = 2048.00M  used = 0.00M  free = 2048.00M  (encrypted)\n"
	// 262144 free, 524288 file-backed less 262144 active, and 65536 purgeable
	// 16 KiB pages: 9 GiB.
	vmStatOut = `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                              262144.
Pages active:                            262144.
Pages inactive:                          900000.
Pages speculative:                        50000.
Pages wired down:                        300000.
"Translation faults":                1234567890.
Pages purgeable:                          65536.
File-backed pages:                       524288.
Anonymous pages:                        1400000.
`
	topOut = `Processes: 500 total
CPU usage: 90.00% user, 5.00% sys, 5.00% idle
Processes: 500 total
CPU usage: 12.00% user, 8.00% sys, 80.00% idle
`
	iostatOut = `              disk0               disk4
    KB/t  tps  MB/s     KB/t  tps  MB/s
   20.00   50  900.00   10.00    1  1.00
  100.00  200  20.00     0.00    0  5.00
`
	baseStopped = `{"name":"zerobill-base","status":"Stopped"}` + "\n"
	processes   = "/sbin/launchd\n/usr/bin/login\n"
	vzProcess   = "/System/Library/Frameworks/Virtualization.framework/Versions/A/XPCServices/com.apple.Virtualization.VirtualMachine.xpc/Contents/MacOS/com.apple.Virtualization.VirtualMachine\n"
)

// darwinFixture has lane1 stopped and lane2 absent, with no VM process.
func darwinFixture() *fakeHost {
	return &fakeHost{
		clock: time.Unix(1_000_000, 0),
		commands: map[string]string{
			"sysctl": sysctlOut, "vm_stat": vmStatOut, "top": topOut, "iostat": iostatOut, "ps": processes,
			"limactl": baseStopped + `{"name":"lane1","status":"Stopped"}` + "\n",
		},
		fail: map[string]error{},
	}
}

func darwinConfig(dir string) Config {
	return Config{OS: "darwin", Limactl: "/opt/lima/bin/limactl", LimaBase: "zerobill-base",
		Heartbeat: filepath.Join(dir, "heartbeat"), Horizon: 2 * time.Minute, DiskMBps: Limits{100, 400},
		Slots: []linuxhost.Slot{{Instance: lane1}, {Instance: lane2}}}
}

func TestDarwinSample(t *testing.T) {
	f := darwinFixture()
	m := newMeter(t, darwinConfig(t.TempDir()), f)
	s := warm(t, m, f)
	if s.Boot != "boot-mac" || s.AvailableMiB != 9*1024 || s.CPUs != 8 || s.SwapMiB != 0 || s.Pressure != 0 || s.Autostart {
		t.Fatalf("sample %+v", s)
	}
	for _, lane := range []string{lane1, lane2} {
		if held, listed := s.ResidentMiB[lane]; !listed || held != 0 {
			t.Fatalf("%s reads %d, %v; gaps %v", lane, held, listed, m.Gaps())
		}
	}
	for _, call := range f.calls {
		if fields := strings.Fields(call); fields[0] == "/opt/lima/bin/limactl" && fields[2] != "list" {
			t.Fatalf("the meter ran %q", call)
		}
	}

	f.advance(10 * time.Second)
	f.set(func() {
		f.commands["sysctl"] = strings.Replace(sysctlOut, "used = 0.00M", "used = 0.25M", 1)
		f.commands["iostat"] = strings.Replace(iostatOut, "20.00     0.00    0  5.00", "95.00     0.00    0  5.00", 1)
	})
	if s = collect(t, m); s.SwapMiB != 1 || s.Pressure != 1 {
		t.Fatalf("swap %d pressure %d, want 1 and elevated disk", s.SwapMiB, s.Pressure)
	}
	for level, want := range map[string]int{"2": 1, "4": 2} {
		f.advance(5 * time.Second)
		f.set(func() {
			f.commands["iostat"] = iostatOut
			f.commands["sysctl"] = strings.Replace(sysctlOut, "\n10\n1\n", "\n10\n"+level+"\n", 1)
		})
		if s = collect(t, m); s.Pressure != want {
			t.Fatalf("kernel level %s gives pressure %d", level, s.Pressure)
		}
	}
	f.advance(5 * time.Second)
	f.set(func() {
		f.commands["limactl"] = baseStopped + `{"name":"lane1","status":"Stopped","autoStartedIdentifier":"io.lima-vm.autostart.lane1"}`
	})
	if s = collect(t, m); !s.Autostart {
		t.Fatal("autostart was not reported")
	}
}

func TestReadMemory(t *testing.T) {
	for name, c := range map[string]struct {
		sysctl string
		want   Memory
		fails  bool
	}{
		"healthy":          {sysctl: "boot-mac\n68719476736\n1\ntotal = 1M  used = 0.25M\n", want: Memory{Boot: "boot-mac", AvailableMiB: 9 * 1024, SwapMiB: 1}},
		"critical":         {sysctl: "boot-mac\n68719476736\n4\ntotal = 1M  used = 0.00M\n", want: Memory{Boot: "boot-mac", AvailableMiB: 9 * 1024, Pressure: 2}},
		"unknown pressure": {sysctl: "boot-mac\n68719476736\n3\ntotal = 1M  used = 0.00M\n", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := darwinFixture()
			f.commands["sysctl"] = c.sysctl
			got, err := ReadMemory(context.Background(), f.readers())
			if got != c.want || (err != nil) != c.fails {
				t.Fatalf("%+v, %v", got, err)
			}
		})
	}
}

func TestDarwinMissingEvidenceIsAnError(t *testing.T) {
	for name, change := range map[string]func(*fakeHost){
		"sysctl fails":       func(f *fakeHost) { f.fail["sysctl"] = errors.New("denied") },
		"a sysctl is absent": func(f *fakeHost) { f.commands["sysctl"] = "boot-mac\n68719476736\n10\n1\n" },
		"unknown pressure":   func(f *fakeHost) { f.commands["sysctl"] = strings.Replace(sysctlOut, "\n10\n1\n", "\n10\n3\n", 1) },
		"no swap figure":     func(f *fakeHost) { f.commands["sysctl"] = strings.Replace(sysctlOut, "used", "unused", 1) },
		"no file-backed":     func(f *fakeHost) { f.commands["vm_stat"] = strings.Replace(vmStatOut, "File-backed", "Other", 1) },
		"no page size":       func(f *fakeHost) { f.commands["vm_stat"] = "Pages free: 1.\n" },
		"more available than physical memory": func(f *fakeHost) {
			f.commands["sysctl"] = strings.Replace(sysctlOut, "68719476736", "4294967296", 1)
		},
		"one top sample":     func(f *fakeHost) { f.commands["top"] = "CPU usage: 1% user, 1% sys, 98% idle\n" },
		"no iostat interval": func(f *fakeHost) { f.commands["iostat"] = "disk0\nKB/t tps MB/s\n1 1 1\n" },
		"iostat mismatch":    func(f *fakeHost) { f.commands["iostat"] = "disk0 disk1\nh\n1 1 1\n1 1 1\n" },
		"limactl fails":      func(f *fakeHost) { f.fail["limactl"] = errors.New("broken") },
		"limactl garbage":    func(f *fakeHost) { f.commands["limactl"] = "warning: x" },
		"listed twice":       func(f *fakeHost) { f.commands["limactl"] = baseStopped + baseStopped },
		"ps fails":           func(f *fakeHost) { f.fail["ps"] = errors.New("denied") },
		"ps lists nothing":   func(f *fakeHost) { f.commands["ps"] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := darwinFixture()
			change(f)
			m := newMeter(t, darwinConfig(t.TempDir()), f)
			for range 5 {
				err := m.Collect(context.Background())
				if err == nil || strings.Contains(err.Error(), "warming up") {
					t.Fatalf("error %v", err)
				}
				f.advance(10 * time.Second)
			}
		})
	}
}

// vmStatPages is vm_stat's answer for the counters the meter reads.
func vmStatPages(pageSize, free, active, speculative, purgeable, backed uint64) string {
	return fmt.Sprintf("Mach Virtual Memory Statistics: (page size of %d bytes)\n"+
		"Pages free: %d.\nPages active: %d.\nPages speculative: %d.\nPages purgeable: %d.\nFile-backed pages: %d.\n",
		pageSize, free, active, speculative, purgeable, backed)
}

func availableFrom(t *testing.T, vmStat string) (int, error) {
	t.Helper()
	f := darwinFixture()
	f.commands["vm_stat"] = vmStat
	return newMeter(t, darwinConfig(t.TempDir()), f).available(context.Background(), 64<<30)
}

func TestDarwinAvailableMemory(t *testing.T) {
	const gib = 65536 // 16 KiB pages
	for name, tc := range map[string]struct {
		vmStat string
		want   int // MiB
	}{
		"active file cache is left out":       {vmStatPages(16384, 4*gib, 3*gib, gib, gib, 8*gib), 10 * 1024},
		"more active pages than file-backed":  {vmStatPages(16384, 4*gib, 20*gib, gib, gib, 8*gib), 6 * 1024},
		"as many active as file-backed":       {vmStatPages(16384, 4*gib, 8*gib, gib, gib, 8*gib), 6 * 1024},
		"speculative is not added twice":      {vmStatPages(16384, 4*gib, 6*gib, gib, gib, 8*gib), 7 * 1024},
		"speculative above the difference":    {vmStatPages(16384, 4*gib, 7*gib+gib/2, gib, gib, 8*gib), 6 * 1024},
		"nothing active":                      {vmStatPages(16384, 4*gib, 0, gib, gib, 8*gib), 13 * 1024},
		"4 KiB pages":                         {vmStatPages(4096, 4*gib, 3*gib, gib, gib, 8*gib), 10 * 256},
		"all of physical memory":              {vmStatPages(16384, 64*gib, 0, 0, 0, 0), 64 * 1024},
		"part of a MiB is dropped":            {vmStatPages(16384, 65, 0, 0, 0, 0), 1},
		"nothing available is a real reading": {vmStatPages(16384, 0, 8*gib, 0, 0, gib), 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := availableFrom(t, tc.vmStat); err != nil || got != tc.want {
				t.Fatalf("%d MiB, %v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestDarwinRejectsImplausibleMemory(t *testing.T) {
	const physical = 64 << 30 / 16384
	whole := vmStatPages(16384, 1000, 2000, 300, 400, 5000)
	type rejection struct{ vmStat, want string }
	cases := map[string]rejection{
		"cut off inside the last count": {strings.TrimSuffix(whole, "0.\n"), `does not report "File-backed pages"`},
		"a negative count":              {strings.Replace(whole, "active: 2000", "active: -2000", 1), `does not report "Pages active"`},
		"a count twice":                 {whole + "Pages free: 1.\n", `"Pages free" twice`},
		"page size zero":                {vmStatPages(0, 1, 0, 0, 0, 0), "implausible page size"},
		"an odd page size":              {vmStatPages(8191, 1, 0, 0, 0, 0), "implausible page size"},
		"free above physical":           {vmStatPages(16384, physical+1, 0, 0, 0, 0), `more "Pages free"`},
		"active above physical":         {vmStatPages(16384, 1, physical+1, 0, 0, 0), `more "Pages active"`},
		"speculative above file-backed": {vmStatPages(16384, 1, 0, 2, 0, 1), "more speculative"},
		"sum above physical":            {vmStatPages(16384, physical, 0, 0, 1, 0), "more available pages"},
		"a count too large to add":      {vmStatPages(16384, 1<<64-1, 0, 0, 1, 0), `more "Pages free"`},
	}
	for _, name := range []string{"Pages free", "Pages active", "Pages speculative", "Pages purgeable", "File-backed pages"} {
		cases["no "+name] = rejection{strings.Replace(whole, name+":", "Other:", 1), `does not report "` + name + `"`}
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := availableFrom(t, tc.vmStat); got != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%d MiB, %v; want an error about %s", got, err, tc.want)
			}
		})
	}
}

func TestDarwinNeverClaimsVMMemory(t *testing.T) {
	running := `{"name":"lane1","status":"Running","hostAgentPID":41,"driverPID":41}` + "\n"
	lane2Running := `{"name":"lane2","status":"Running","hostAgentPID":43,"driverPID":43}` + "\n"
	for name, tc := range map[string]struct {
		limactl, ps string
		zero        []string // slots proven empty; the rest must be left out
	}{
		"running guest":          {baseStopped + running, processes + vzProcess, []string{lane2}},
		"two running":            {baseStopped + running + lane2Running, processes + vzProcess + vzProcess, nil},
		"stopped beside running": {baseStopped + running, processes + vzProcess, []string{lane2}},
		"leftover VM process":    {baseStopped, processes + vzProcess, nil},
		"leftover beside a VM":   {baseStopped + running, processes + vzProcess + vzProcess, nil},
		"leftover qemu":          {baseStopped, processes + "/opt/homebrew/bin/qemu-system-aarch64\n", nil},
		"a VM we cannot see":     {baseStopped + running, processes, nil},
		"leftover krunkit":       {baseStopped, processes + "krunkit\n", nil},
		"still shutting down":    {baseStopped + `{"name":"lane1","status":"Stopped","driverPID":41}`, processes, nil},
		"an instance starting":   {baseStopped + `{"name":"other","status":"Starting"}`, processes, nil},
		"empty Lima home":        {"", processes, nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := darwinFixture()
			f.commands["limactl"], f.commands["ps"] = tc.limactl, tc.ps
			m := newMeter(t, darwinConfig(t.TempDir()), f)
			s := warm(t, m, f)
			if len(s.ResidentMiB) != len(tc.zero) {
				t.Fatalf("resident %v, gaps %v, want zero for %v only", s.ResidentMiB, m.Gaps(), tc.zero)
			}
			for _, lane := range tc.zero {
				if held, listed := s.ResidentMiB[lane]; !listed || held != 0 {
					t.Fatalf("%s reads %d, %v", lane, held, listed)
				}
			}
			for _, lane := range []string{lane1, lane2} {
				if _, listed := s.ResidentMiB[lane]; !listed && m.Gaps()[lane] == "" {
					t.Fatalf("%s is left out without a reason", lane)
				}
			}
		})
	}
}

// Counts cannot say which instance a VM process serves, so without an identified
// disk a running VM is never vouched for, however well they match. A stopped one,
// which leaves the Mac empty, is.
func TestDarwinVouchesForNoRunningVMByCounts(t *testing.T) {
	stopped := `{"name":"lane1","status":"Stopped"}` + "\n"
	running := `{"name":"lane1","status":"Running","hostAgentPID":41,"driverPID":41}` + "\n"
	for name, tc := range map[string]struct {
		limactl, ps string
		accounted   bool
	}{
		"no VM at all": {baseStopped + stopped, processes, true},
		// The same readings describe a healthy slot and one whose VM process
		// died while an unrelated VM started.
		"a running slot, or an unrelated VM in its crashed guest's place": {baseStopped + running, processes + vzProcess, false},
		"an unrelated VM":             {baseStopped + stopped, processes + vzProcess, false},
		"an unrelated instance":       {baseStopped + `{"name":"other","status":"Running","hostAgentPID":7,"driverPID":7}`, processes + vzProcess, false},
		"the base running":            {`{"name":"zerobill-base","status":"Running","hostAgentPID":7,"driverPID":7}`, processes + vzProcess, false},
		"running without its process": {baseStopped + running, processes, false},
		"a broken instance":           {baseStopped + `{"name":"lane1","status":"Broken"}`, processes, false},
		"no base instance":            {stopped, processes, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := darwinFixture()
			f.commands["limactl"], f.commands["ps"] = tc.limactl, tc.ps
			cfg := darwinConfig(t.TempDir())
			cfg.ConservativeAccounting = true
			s := warm(t, newMeter(t, cfg, f), f)
			if s.VMsAccounted != tc.accounted || len(s.Unmeasured) != 0 {
				t.Fatalf("accounted %v, unmeasured %v", s.VMsAccounted, s.Unmeasured)
			}
		})
	}
}

// Conservative accounting vouches for running VMs only when every one is a
// healthy slot holding its own disk, and the instances stay put meanwhile.
func TestDarwinIdentifiesRunningSlots(t *testing.T) {
	type host struct {
		*vzFixture
		instances []map[string]any // base, lane1, lane2
	}
	list := func(instances []map[string]any) (out string) {
		for _, i := range instances {
			raw, err := json.Marshal(i)
			if err != nil {
				t.Fatal(err)
			}
			out += string(raw) + "\n"
		}
		return out
	}
	const notHealthy = "not a healthy running slot"
	for name, tc := range map[string]struct {
		change  func(*host)
		refused string // empty when both lanes are identified
	}{
		"two healthy slots":  {func(*host) {}, ""},
		"a slot booting":     {func(h *host) { h.instances[2]["driverPID"] = 0 }, notHealthy},
		"a broken slot":      {func(h *host) { h.instances[2]["status"] = "Broken" }, notHealthy},
		"a running stranger": {func(h *host) { h.instances[2]["name"] = "other" }, notHealthy},
		"the base running": {func(h *host) {
			h.instances[0]["status"], h.instances[0]["hostAgentPID"] = "Running", 7
		}, "base instance is not listed as stopped"},
		"two Lima homes": {func(h *host) { h.instances[2]["LimaHome"] = "/elsewhere" }, "more than one Lima home"},
		"an unnamed home": {func(h *host) {
			for _, i := range h.instances {
				delete(i, "LimaHome")
			}
		}, "clean absolute path"},
		"a moved instance": {func(h *host) { h.instances[2]["dir"] = "/elsewhere/lane2" }, "not in the Lima home"},
		"not VZ":           {func(h *host) { h.instances[2]["vmType"] = "qemu" }, "not vz"},
		"an unrelated VM":  {func(h *host) { h.f.commands["ps"] = vzCensus(101, 202, 303) }, "3 VM processes for 2 running guests"},
		"lsof fails":       {func(h *host) { h.f.fail["lsof"] = errors.New("exit status 1") }, "exit status 1"},
		"a list that changes": {func(h *host) {
			pid := 99
			h.during(func() {
				pid++
				h.instances[2]["hostAgentPID"] = pid
				h.f.commands["limactl"] = list(h.instances)
			})
		}, "the instances changed"},
	} {
		t.Run(name, func(t *testing.T) {
			h := &host{vzFixture: newVZFixture(t)}
			base := darwinFixture()
			for program, out := range h.f.commands {
				base.commands[program] = out
			}
			h.f = base
			for i, instance := range []string{"zerobill-base", lane1, lane2} {
				state := map[string]any{"name": instance, "status": "Running", "hostAgentPID": 40 + i, "driverPID": 40 + i,
					"dir": filepath.Join(h.home, instance), "vmType": "vz", "LimaHome": h.home}
				if i == 0 {
					state["status"], state["hostAgentPID"], state["driverPID"] = "Stopped", 0, 0
				}
				h.instances = append(h.instances, state)
			}
			h.f.commands["ps"] = vzCensus(202, 101)
			h.f.commands["lsof"] = h.open(101, lane2) + h.open(202, lane1)
			tc.change(h)
			h.f.commands["limactl"] = list(h.instances)
			cfg := darwinConfig(t.TempDir())
			cfg.ConservativeAccounting = true
			m := newMeter(t, cfg, h.f)
			s := warm(t, m, h.f)
			want := map[string]bool{lane1: true, lane2: true}
			if tc.refused != "" {
				want = map[string]bool{}
			}
			if s.VMsAccounted != (tc.refused == "") || !maps.Equal(s.Unmeasured, want) || len(s.ResidentMiB) != 0 {
				t.Fatalf("accounted %v, unmeasured %v, resident %v, gaps %v", s.VMsAccounted, s.Unmeasured, s.ResidentMiB, m.Gaps())
			}
			if tc.refused != "" && !strings.Contains(m.Gaps()[lane1], tc.refused) {
				t.Fatalf("gaps %v, want %q", m.Gaps(), tc.refused)
			}
		})
	}
}

// The default still releases a stopped slot beside a running VM by the counts.
func TestDarwinConservativeAccountingReleasesByNoCount(t *testing.T) {
	limactl := baseStopped + `{"name":"lane1","status":"Running","hostAgentPID":41,"driverPID":41}`
	for conservative, released := range map[bool]bool{false: true, true: false} {
		f := darwinFixture()
		f.commands["limactl"], f.commands["ps"] = limactl, processes+vzProcess
		cfg := darwinConfig(t.TempDir())
		cfg.ConservativeAccounting = conservative
		m := newMeter(t, cfg, f)
		s := warm(t, m, f)
		if _, listed := s.ResidentMiB[lane2]; listed != released {
			t.Fatalf("conservative %v: resident %v, gaps %v", conservative, s.ResidentMiB, m.Gaps())
		}
		// With no VM process left, both read zero either way.
		f.advance(5 * time.Second)
		f.set(func() {
			f.commands["limactl"], f.commands["ps"] = baseStopped+`{"name":"lane1","status":"Stopped"}`, processes
		})
		if s = collect(t, m); len(s.ResidentMiB) != 2 || s.ResidentMiB[lane1] != 0 || s.ResidentMiB[lane2] != 0 {
			t.Fatalf("conservative %v: resident %v", conservative, s.ResidentMiB)
		}
	}
}

func TestDarwinWatchdog(t *testing.T) {
	f := darwinFixture()
	cfg := darwinConfig(t.TempDir())
	m := newMeter(t, cfg, f)
	warm(t, m, f)
	w, err := OpenWatchdog(cfg.Heartbeat, "darwin", f.readers())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.pid++
	f.set(func() { f.commands["sysctl"] = "boot-mac\n" })
	if err := w.Beat(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s, err := m.Sample(context.Background()); err != nil || s.Watchdog.IsZero() {
		t.Fatalf("watchdog %v: %v", s.Watchdog, err)
	}
	f.set(func() { f.commands["sysctl"] = "\n" })
	if err := w.Beat(context.Background()); err == nil {
		t.Fatal("beat without a boot identity")
	}
}

func TestTartChargeUntilExit(t *testing.T) {
	v := newVZFixture(t)
	t.Setenv("TART_HOME", v.tart)
	v.must(os.Mkdir(filepath.Join(v.tart, "vms", "clean"), 0700))
	cfg := darwinConfig(t.TempDir())
	cfg.ConservativeAccounting, cfg.LimaBase = true, ""
	cfg.Tart = &linuxhost.Tart{Home: v.tart, Base: "clean", Path: "/opt/bin/tart"}
	cfg.Slots = []linuxhost.Slot{{Instance: clone, CPUs: 2, MemoryMiB: 4096}}
	f := darwinFixture()
	f.commands["ps"], f.commands["lsof"] = vzCensus(303), v.openPath(303, v.tartDisk())
	readers := f.readers()
	run := readers.Run
	running, bootsDuringSample := true, false
	readers.Run = func(ctx context.Context, in []byte, path string, args ...string) ([]byte, error) {
		if path == ps && bootsDuringSample {
			bootsDuringSample = false
			return []byte(vzCensus()), nil
		}
		if path != cfg.Tart.Path {
			return run(ctx, in, path, args...)
		}
		state := "stopped"
		if args[1] == clone && running {
			state = "running"
		}
		return []byte(fmt.Sprintf(`{"OS":"linux","State":"%s","CPU":2,"Memory":4096,"Running":%t}`, state, state == "running")), nil
	}
	m, err := New(cfg, readers)
	v.must(err)
	ctx := context.Background()
	got, err := m.darwin(ctx)
	v.must(err)
	if _, zero := got.resident[clone]; zero || !got.vmsAccounted || !got.unmeasured[clone] {
		t.Fatalf("expected full charge: %+v", got)
	}
	running = false
	if _, err = m.darwin(ctx); err == nil {
		t.Fatal("released while kernel still lists VM")
	}
	f.commands["ps"] = vzCensus()
	got, err = m.darwin(ctx)
	v.must(err)
	if held, ok := got.resident[clone]; !ok || held != 0 {
		t.Fatal("missing exit evidence")
	}
	// The initial process census predates the clone, but a second full
	// measurement can verify the new inventory without opening admission
	// on a partial sample.
	warm(t, m, f)
	running, bootsDuringSample = true, true
	f.commands["ps"] = vzCensus(303)
	advanceTicks(f)
	v.must(m.Collect(ctx))
	sample, err := m.Sample(ctx)
	v.must(err)
	if !sample.VMsAccounted || !sample.Unmeasured[clone] {
		t.Fatal("resampled inventory must keep the new clone fully charged")
	}

}

// One clone exits while the other still runs: only the exited one reads zero, and
// not before its VM process is gone.
func TestTartReleasesOnlyTheExitedCloneOfTwo(t *testing.T) {
	const second = "tart-clone-2"
	v := newVZFixture(t)
	t.Setenv("TART_HOME", v.tart)
	disk := filepath.Join(v.tart, "vms", second, "disk.img")
	v.must(os.Mkdir(filepath.Join(v.tart, "vms", "clean"), 0700))
	v.must(os.Mkdir(filepath.Dir(disk), 0700))
	v.must(os.WriteFile(disk, []byte(second), 0600))
	cfg := darwinConfig(t.TempDir())
	cfg.ConservativeAccounting, cfg.LimaBase = true, ""
	cfg.Tart = &linuxhost.Tart{Home: v.tart, Base: "clean", Path: "/opt/bin/tart"}
	cfg.Slots = []linuxhost.Slot{{Instance: clone, CPUs: 2, MemoryMiB: 4096}, {Instance: second, CPUs: 2, MemoryMiB: 4096}}
	f := darwinFixture()
	f.commands["ps"], f.commands["lsof"] = vzCensus(303, 404), v.openPath(303, v.tartDisk())+v.openPath(404, disk)
	running := map[string]bool{clone: true, second: true}
	readers := f.readers()
	run := readers.Run
	readers.Run = func(ctx context.Context, in []byte, path string, args ...string) ([]byte, error) {
		if path != cfg.Tart.Path {
			return run(ctx, in, path, args...)
		}
		state := "stopped"
		if running[args[1]] {
			state = "running"
		}
		return []byte(fmt.Sprintf(`{"OS":"linux","State":"%s","CPU":2,"Memory":4096,"Running":%t}`, state, running[args[1]])), nil
	}
	m, err := New(cfg, readers)
	v.must(err)
	read := func() (reading, error) { return m.darwin(context.Background()) }
	got, err := read()
	v.must(err)
	if len(got.resident) != 0 || !got.unmeasured[clone] || !got.unmeasured[second] {
		t.Fatalf("both running: %+v", got)
	}
	running[clone] = false
	f.commands["lsof"] = v.openPath(404, disk)
	if got, err = read(); err == nil {
		t.Fatalf("released while the exited clone's process is listed: %+v", got)
	}
	f.commands["ps"] = vzCensus(404)
	got, err = read()
	v.must(err)
	held, zero := got.resident[clone]
	if _, other := got.resident[second]; !zero || held != 0 || other || !got.unmeasured[second] || !got.vmsAccounted {
		t.Fatalf("one exited: %+v", got)
	}
}

func TestTartReservesBothLimaHomes(t *testing.T) {
	v, other := newVZFixture(t), newVZFixture(t)
	t.Setenv("TART_HOME", v.tart)
	v.must(os.Mkdir(filepath.Join(v.tart, "vms", "clean"), 0700))
	cfg := darwinConfig(t.TempDir())
	cfg.ConservativeAccounting, cfg.LimaBase = true, ""
	cfg.Tart = &linuxhost.Tart{Home: v.tart, Base: "clean", Path: "/opt/bin/tart"}
	cfg.Slots = []linuxhost.Slot{{Instance: clone, CPUs: 2, MemoryMiB: 4096}}
	f := darwinFixture()
	pin := func(vm *vzFixture, name, auto string) *BackgroundVM {
		id, err := vzDisk(os.Lstat, vm.disk(name))
		v.must(err)
		return &BackgroundVM{Name: name, LimaHome: vm.home, Autostart: auto, Device: id.device, Inode: id.inode, CPUs: 2, MemoryMiB: 4096, OverheadMiB: 512, OverheadCPUs: 1}
	}
	primary, second := pin(v, lane1, "auto"), pin(other, "apple1", "")
	second.NoAutostart = true
	cfg.Background, cfg.AdditionalBackground = primary, second
	listing := func(b *BackgroundVM) string {
		data, err := json.Marshal(instance{Name: b.Name, LimaHome: b.LimaHome, Dir: filepath.Join(b.LimaHome, b.Name), VMType: "vz", Status: "Running", HostAgentPID: 1, DriverPID: 2, CPUs: b.CPUs, Memory: int64(b.MemoryMiB) << 20, AutoStartedIdentifier: b.Autostart})
		v.must(err)
		return string(data)
	}
	f.commands["ps"] = vzCensus(101, 202)
	f.commands["lsof"] = v.open(101, primary.Name) + other.open(202, second.Name)
	f.commands["tart"] = `{"OS":"linux","State":"stopped","CPU":2,"Memory":4096,"Running":false}`
	readers := f.readers()
	run := readers.Run
	secondListing := listing(second)
	readers.Run = func(ctx context.Context, in []byte, path string, args ...string) ([]byte, error) {
		if path != "/usr/bin/env" {
			return run(ctx, in, path, args...)
		}
		if !slices.Equal(args[1:], []string{cfg.Limactl, "--tty=false", "list", "--format=json"}) {
			t.Fatalf("unexpected command %v", args)
		}
		switch args[0] {
		case "LIMA_HOME=" + primary.LimaHome:
			return []byte(listing(primary)), nil
		case "LIMA_HOME=" + second.LimaHome:
			return []byte(secondListing), nil
		default:
			t.Fatalf("unexpected home %s", args[0])
			return nil, nil
		}
	}
	m, err := New(cfg, readers)
	v.must(err)
	got := warm(t, m, f)
	if !got.VMsAccounted || got.GrowthMiB != 9216 || got.CPUs != 2 {
		t.Fatalf("background budget: %+v", got)
	}

	if _, err := m.TartOwners(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	f.commands["ps"] = vzCensus(101, 303)
	f.commands["lsof"] = v.open(101, primary.Name) + other.open(303, second.Name)
	if _, err := m.TartOwners(context.Background(), true); err == nil {
		t.Fatal("handoff accepted a restarted VM before a fresh sample")
	}
	if _, err := m.TartOwners(context.Background(), false); err != nil {
		t.Fatalf("cleanup blocked by warm-up: %v", err)
	}
	advanceTicks(f)
	if err := m.Collect(context.Background()); err == nil || !strings.Contains(err.Error(), "warming up") {
		t.Fatalf("new process did not reset warm-up: %v", err)
	}
	for name, change := range map[string]func(*BackgroundVM){
		"missing expectation":     func(b *BackgroundVM) { b.NoAutostart = false },
		"conflicting expectation": func(b *BackgroundVM) { b.Autostart = "auto" },
		"duplicate disk":          func(b *BackgroundVM) { b.Device, b.Inode = primary.Device, primary.Inode },
		"duplicate name":          func(b *BackgroundVM) { b.Name = primary.Name },
		"slot name":               func(b *BackgroundVM) { b.Name = clone },
	} {
		b := *second
		change(&b)
		bad := cfg
		bad.AdditionalBackground = &b
		if _, err := New(bad, f.readers()); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for name, change := range map[string]func(*BackgroundVM){
		"wrong home": func(b *BackgroundVM) { b.LimaHome = v.home },
		"resized":    func(b *BackgroundVM) { b.MemoryMiB++ },
		"autostart":  func(b *BackgroundVM) { b.Autostart = "unexpected" },
		"missing":    func(b *BackgroundVM) { b.Name = "other" },
	} {
		b := *second
		change(&b)
		secondListing = listing(&b)
		if _, err := m.TartOwners(context.Background(), false); err == nil {
			t.Errorf("cleanup allowed %s", name)
		}
	}

	// The second home's VM blocks admission too, not only cleanup.
	f.commands["ps"] = vzCensus(101, 202)
	f.commands["lsof"] = v.open(101, primary.Name) + other.open(202, second.Name)
	for name, change := range map[string]func(listed, pinned *BackgroundVM){
		"unchanged":    func(*BackgroundVM, *BackgroundVM) {},
		"wrong home":   func(l, _ *BackgroundVM) { l.LimaHome = v.home },
		"resized":      func(l, _ *BackgroundVM) { l.MemoryMiB++ },
		"autostart":    func(l, _ *BackgroundVM) { l.Autostart = "unexpected" },
		"missing":      func(l, _ *BackgroundVM) { l.Name = "other" },
		"other disk":   func(_, p *BackgroundVM) { p.Inode++ },
		"other device": func(_, p *BackgroundVM) { p.Device++ },
	} {
		t.Run(name, func(t *testing.T) {
			listed, pinned := *second, *second
			secondListing = listing(second)
			bad := cfg
			bad.AdditionalBackground = &pinned
			m, err := New(bad, readers)
			v.must(err)
			warm(t, m, f)
			change(&listed, &pinned)
			secondListing = listing(&listed)
			advanceTicks(f)
			_ = m.Collect(context.Background())
			got, err := m.Sample(context.Background())
			admits := err == nil && got.VMsAccounted && !got.Autostart
			if admits != (name == "unchanged") {
				t.Fatalf("admits %v: %+v, %v", admits, got, err)
			}
		})
	}
}
