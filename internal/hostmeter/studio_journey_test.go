package hostmeter_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	macVM = "/System/Library/Frameworks/Virtualization.framework/Versions/A/XPCServices/" +
		"com.apple.Virtualization.VirtualMachine.xpc/Contents/MacOS/com.apple.Virtualization.VirtualMachine"
	limactl = "/opt/lima/bin/limactl"
)

// mac is a synthetic Mac with a Lima home on disk. Its VM processes are kept
// apart from its instances, as ps, lsof and limactl see them.
type mac struct {
	journey
	home      string
	instances map[string]string // status by name
	procs     map[int]string    // VM process to the instance whose disk it has open, "" for none
	pid       int               // the last one given out
	runners   map[string]bool   // registrations by name
	jobs      map[string]int64  // job ID a runner holds
	lsofs     int
	autostart map[string]string // autoStartedIdentifier by instance
	opening   func()            // runs once, as lsof reads the open disks
	measuring func()            // runs once, as the meter reads memory
}

func (m *mac) Register(_ context.Context, _, _ int64, name, _ string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runners[name] = true
	return []byte("synthetic-jit-config"), nil
}

func (m *mac) Runner(_ context.Context, _, _ int64, name string) (linuxhost.Runner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := linuxhost.Runner{CheckedAt: time.Now(), Registered: m.runners[name], Online: m.runners[name], Idle: true}
	if id := m.jobs[name]; id != 0 {
		r.Busy, r.Idle, r.Job = true, false, &supervisor.Job{Repo: 10, Run: 100, ID: id, Attempt: 1, Profile: "linux"}
	}
	return r, nil
}

// accept gives the guest's runner a job.
func (m *mac) accept(guest string, id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.jobs["studio-"+guest] = id
}

func (m *mac) Remove(_ context.Context, _, _ int64, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.runners, name)
	return nil
}

// boot gives a new VM process the instance's disk, or none. The caller holds m.mu.
func (m *mac) boot(instance string) {
	m.pid++
	m.procs[m.pid] = instance
}

// kill ends the VM process of an instance. The caller holds m.mu.
func (m *mac) kill(instance string) {
	maps.DeleteFunc(m.procs, func(_ int, name string) bool { return name == instance })
}

// shutDown is an instance that powered off, process and all.
func (m *mac) shutDown(instance string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.instances[instance] = "Stopped"
	m.kill(instance)
}

func (m *mac) run(_ context.Context, _ []byte, path string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch filepath.Base(path) {
	case "sysctl":
		return []byte("boot-1\n68719476736\n10\n1\ntotal = 0.00M  used = 0.00M  free = 0.00M\n"), nil
	case "vm_stat": // 16 GiB free
		if change := m.measuring; change != nil {
			m.measuring = nil
			change()
		}
		return []byte("Mach Virtual Memory Statistics: (page size of 16384 bytes)\nPages free: 1048576.\n" +
			"Pages active: 0.\nPages speculative: 0.\nPages purgeable: 0.\nFile-backed pages: 0.\n"), nil
	case "top":
		return []byte("CPU usage: 1% user, 1% sys, 98% idle\nCPU usage: 1% user, 1% sys, 98% idle\n"), nil
	case "iostat":
		return []byte("disk0\nKB/t tps MB/s\n1 1 1\n1 1 1\n"), nil
	case "ps":
		pid := func(n int) string {
			if slices.Contains(args, "pid=") {
				return strconv.Itoa(n) + " "
			}
			return ""
		}
		out := pid(1) + "/sbin/launchd\n"
		for _, n := range slices.Sorted(maps.Keys(m.procs)) {
			out += pid(n) + macVM + "\n"
		}
		return []byte(out), nil
	case "lsof":
		m.lsofs++
		out, err := m.lsof(args)
		if change := m.opening; change != nil {
			m.opening = nil
			change()
		}
		return out, err
	}
	name := args[len(args)-1]
	switch args[1] {
	case "list":
		var list []byte
		for _, name := range slices.Sorted(maps.Keys(m.instances)) {
			i := map[string]any{"name": name, "status": m.instances[name], "cpus": 2, "memory": 4 << 30,
				"config": map[string]any{"plain": true, "propagateProxyEnv": false,
					"networkOpts": map[string]any{"hostLoopback": false}, "hostResolver": map[string]any{"enabled": false},
					"ssh": map[string]any{"forwardAgent": false, "forwardX11": false, "loadDotSSHPubKeys": false}},
				"dir": filepath.Join(m.home, name), "vmType": "vz", "LimaHome": m.home,
				"autoStartedIdentifier": m.autostart[name]}
			if m.instances[name] == "Running" {
				i["hostAgentPID"], i["driverPID"] = 41, 41
			}
			raw, err := json.Marshal(i)
			if err != nil {
				return nil, err
			}
			list = append(append(list, raw...), '\n')
		}
		return list, nil
	case "clone":
		dir := filepath.Join(m.home, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			return nil, err
		}
		m.instances[name] = "Stopped"
		return nil, os.WriteFile(filepath.Join(dir, "disk"), []byte(name), 0o600)
	case "start":
		m.instances[name] = "Running"
		m.boot(name)
	case "delete":
		delete(m.instances, name)
		return nil, os.RemoveAll(filepath.Join(m.home, name))
	}
	return nil, nil
}

// lsof answers for the asked processes, and fails like the real one unless every
// asked disk is open in one of them.
func (m *mac) lsof(args []string) ([]byte, error) {
	var out strings.Builder
	open := map[string]bool{}
	for _, field := range strings.Split(args[3], ",") {
		pid, err := strconv.Atoi(field)
		if err != nil {
			return nil, err
		}
		disk := filepath.Join(m.home, m.procs[pid], "disk")
		if m.procs[pid] == "" || !slices.Contains(args, disk) {
			continue
		}
		info, err := os.Lstat(disk)
		if err != nil {
			return nil, err
		}
		stat := info.Sys().(*syscall.Stat_t)
		fmt.Fprintf(&out, "p%d\nf5\nD0x%x\ni%d\n", pid, uint64(stat.Dev), stat.Ino)
		open[disk] = true
	}
	if len(open) != len(args)-slices.Index(args, "--")-1 {
		return []byte(out.String()), errors.New("lsof: exit status 1")
	}
	return []byte(out.String()), nil
}

// studio is one Mac and the state that outlives the host agent's restarts.
type studio struct {
	t                    *testing.T
	m                    *mac
	record, ledger, beat string
	watchdog             func()
	public               ed25519.PublicKey
	private              ed25519.PrivateKey
	seq                  uint64
	background           *hostmeter.BackgroundVM // nil unless declared

	// The process now running. booted once it has ticked, before which it takes
	// no lease.
	booted bool
	meter  *hostmeter.Meter
	host   *linuxhost.Host
	sup    *supervisor.Supervisor
}

var studioSlots = []linuxhost.Slot{
	{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Instance: "lane1"},
	{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Instance: "lane2"},
	{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Instance: "lane3"},
}

func newStudio(t *testing.T) *studio {
	t.Helper()
	// The identity check refuses a disk under a linked directory.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &studio{t: t, record: filepath.Join(dir, "slots.json"), ledger: filepath.Join(dir, "ledger.json"),
		beat: filepath.Join(dir, "heartbeat"), m: &mac{home: filepath.Join(dir, "lima"),
			instances: map[string]string{"zerobill-base": "Stopped"}, procs: map[int]string{}, pid: 100, runners: map[string]bool{}, jobs: map[string]int64{}, autostart: map[string]string{}}}
	if err := errors.Join(os.Mkdir(s.m.home, 0o700), linuxhost.Init(s.record), supervisor.Init(s.ledger)); err != nil {
		t.Fatal(err)
	}
	if s.public, s.private, err = ed25519.GenerateKey(nil); err != nil {
		t.Fatal(err)
	}
	s.watchdog = startWatchdog(t, s.beat)
	t.Cleanup(s.stop)
	return s
}

func (s *studio) stop() {
	if s.sup == nil {
		return
	}
	if err := errors.Join(s.sup.Close(), s.host.Close()); err != nil && !errors.Is(err, fs.ErrClosed) {
		s.t.Error(err)
	}
	s.sup = nil
}

// restart is the host agent starting with conservative_accounting set or not.
func (s *studio) restart(conservative bool) {
	s.t.Helper()
	s.stop()
	s.booted = false
	// The meter needs 30 seconds of history, which a clock of its own gives it.
	m := s.m
	m.mu.Lock()
	m.clock = time.Now().Add(-40 * time.Second)
	m.mu.Unlock()
	live := false
	var err error
	s.meter, err = hostmeter.New(hostmeter.Config{OS: "darwin", Slots: studioSlots, Limactl: limactl,
		LimaBase: "zerobill-base", Heartbeat: s.beat, Horizon: 2 * time.Minute, DiskMBps: hostmeter.Limits{Elevated: 100, Severe: 400},
		ConservativeAccounting: conservative, Background: s.background}, hostmeter.Readers{Run: m.run, Now: func() time.Time {
		m.mu.Lock()
		defer m.mu.Unlock()
		if live {
			return time.Now()
		}
		return m.clock
	}, Probe: func(context.Context) error {
		time.Sleep(time.Millisecond)
		m.mu.Lock()
		m.clock = m.clock.Add(time.Millisecond)
		m.mu.Unlock()
		return nil
	}})
	if err != nil {
		s.t.Fatal(err)
	}
	for range 4 {
		_ = s.meter.Collect(context.Background())
		m.mu.Lock()
		m.clock = m.clock.Add(10 * time.Second)
		m.mu.Unlock()
	}
	m.mu.Lock()
	live = true
	m.mu.Unlock()
	s.host, err = linuxhost.Open(linuxhost.Config{Enabled: true, Host: "studio", Repos: map[int64][]int64{1: {10}},
		Slots: studioSlots, Limactl: limactl, LimaBase: "zerobill-base",
		AutostartDirs: []string{filepath.Join(filepath.Dir(s.m.home), "LaunchAgents")}}, s.record, m, s.meter, m, m.run)
	if err != nil {
		s.t.Fatal(err)
	}
	s.sup, err = supervisor.Open(supervisor.Config{Host: "studio", Owners: map[int64]supervisor.Owner{1: {Key: s.public, Repos: []int64{10}}},
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}}, Linux: 3,
		OSMarginMiB: 1024, ServiceLimit: time.Second, ServiceRecover: time.Second,
		ConservativeAccounting: conservative}, s.ledger, s.host)
	if err != nil {
		s.t.Fatal(err)
	}
}

// tick renews a lease for three queued jobs, measures and ticks.
func (s *studio) tick() supervisor.Report {
	s.t.Helper()
	s.seq++
	var jobs []supervisor.Job
	for id := range int64(3) {
		jobs = append(jobs, supervisor.Job{Repo: 10, Run: 100, ID: id + 1, Attempt: 1, Profile: "linux"})
	}
	raw, sig, err := supervisor.SignLease(s.private, supervisor.Lease{Owner: 1, Host: "studio", Boot: "boot-1", Writer: "w",
		Seq: s.seq, Expires: time.Now().Add(20 * time.Second), Limit: 3, JobMemoryMiB: 512, Jobs: jobs})
	if err != nil {
		s.t.Fatal(err)
	}
	if s.booted {
		if err := s.sup.Accept(time.Now(), raw, sig); err != nil {
			s.t.Fatal(err)
		}
	}
	s.watchdog()
	if err := s.meter.Collect(context.Background()); err != nil {
		s.t.Fatal(err)
	}
	r, err := s.sup.Tick(context.Background(), time.Now())
	if err != nil {
		s.t.Fatal(err)
	}
	s.booted = true
	return r
}

// started ticks once, expects that guest and waits for its listener.
func (s *studio) started(guest string) {
	s.t.Helper()
	if r := s.tick(); r.Started != guest {
		s.t.Fatalf("want %s started: %+v; gaps %v", guest, r, s.meter.Gaps())
	}
	wait(s.t, "the launch of "+guest, func() bool {
		o, err := s.host.Observe(context.Background())
		return err == nil && slices.ContainsFunc(o.Guests, func(g supervisor.GuestState) bool { return g.Name == guest && g.Ready })
	})
}

// charged counts the guests the supervisor still charges.
func (s *studio) charged() int {
	s.t.Helper()
	st, err := s.sup.Status()
	if err != nil {
		s.t.Fatal(err)
	}
	return len(st.Guests)
}

func (s *studio) held(when, reason string, guests int) {
	s.t.Helper()
	if r := s.tick(); r.Started != "" || r.Reason != reason {
		s.t.Fatalf("%s: %+v; gaps %v", when, r, s.meter.Gaps())
	}
	if got := s.charged(); got != guests {
		s.t.Fatalf("%s: %d guests charged, want %d", when, got, guests)
	}
}

// TestStudioStartsThreeGuestsOneAtATimeAndReleasesNoneEarly opts in to
// conservative accounting and follows it through the real meter, Linux adapter
// and supervisor. Each further start needs every running VM tied to its slot,
// and no identification releases a slot.
func TestStudioStartsThreeGuestsOneAtATimeAndReleasesNoneEarly(t *testing.T) {
	s := newStudio(t)
	m := s.m
	s.restart(true)
	if r := s.tick(); r.Reason != "baseline" {
		t.Fatalf("%+v", r)
	}
	s.started("zb-1")
	s.started("zb-2")

	// lane1's VM process dies as an unrelated one starts. limactl still shows a
	// healthy lane1 and the counts still match, but nothing has its disk open.
	m.mu.Lock()
	m.kill("lane1")
	m.boot("")
	m.mu.Unlock()
	s.held("a substituted VM", "unaccounted", 2)
	m.mu.Lock()
	m.kill("")
	m.boot("lane1")
	m.boot("")
	m.mu.Unlock()
	s.held("an unrelated VM beside the slots", "unaccounted", 2)
	m.mu.Lock()
	m.kill("")
	m.mu.Unlock()

	s.started("zb-3")
	s.held("three guests", "no demand", 3)

	// A finished guest stays charged while any VM runs, identified or not.
	m.shutDown("lane1")
	for range 3 {
		s.held("one exit", "attribution", 3)
		time.Sleep(time.Millisecond)
	}
	m.shutDown("lane2")
	m.shutDown("lane3")
	m.mu.Lock()
	m.boot("")
	m.mu.Unlock()
	for range 3 {
		s.held("an unrelated VM after every exit", "unaccounted", 3)
		time.Sleep(time.Millisecond)
	}
	m.mu.Lock()
	m.kill("")
	m.mu.Unlock()
	wait(t, "the releases and the next start", func() bool { return s.tick().Started == "zb-4" })
	if got := s.charged(); got != 1 {
		t.Fatalf("%d guests charged", got)
	}
}

// Without the option no disk is read and one running guest holds the rest.
// Turning it off again does the same beside guests it let in, and leaves their
// accepted jobs running.
func TestStudioIdentifiesOnlyWhenOptedInAndRollsBack(t *testing.T) {
	s := newStudio(t)
	lsofs := func() int {
		s.m.mu.Lock()
		defer s.m.mu.Unlock()
		return s.m.lsofs
	}
	s.restart(false)
	s.tick()
	s.started("zb-1")
	s.m.accept("zb-1", 1)
	s.held("by default", "attribution", 1)
	if n := lsofs(); n != 0 {
		t.Fatalf("lsof ran %d times by default", n)
	}

	s.restart(true)
	if r := s.tick(); r.Reason != "baseline" {
		t.Fatalf("%+v", r)
	}
	s.started("zb-2")
	s.m.accept("zb-2", 2)
	if lsofs() == 0 {
		t.Fatal("opted in without identifying a VM")
	}

	s.restart(false)
	before := lsofs()
	for range 2 {
		s.held("rolled back", "attribution", 2)
	}
	if n := lsofs(); n != before {
		t.Fatalf("lsof ran %d times after rollback", n-before)
	}
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if s.m.instances["lane1"] != "Running" || s.m.instances["lane2"] != "Running" || len(s.m.runners) != 2 {
		t.Fatalf("rollback touched accepted jobs: %v, runners %v", s.m.instances, s.m.runners)
	}
}
