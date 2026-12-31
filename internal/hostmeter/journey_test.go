package hostmeter_test

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	unit  = "zerobill-slot1.service"
	group = "/ci.slice/" + unit
)

// journey is one systemd host and GitHub, shared by the adapter and the meter.
type journey struct {
	mu         sync.Mutex
	clock      time.Time
	active     bool
	registered bool
	ticks      int
}

func (j *journey) run(_ context.Context, _ []byte, _ string, args ...string) ([]byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch args[0] {
	case "start":
		j.active = true
	case "stop":
		j.active = false
	case "show":
		state, cg := "inactive", ""
		if j.active {
			state, cg = "active", group
		}
		return []byte("Id=" + unit + "\nLoadState=loaded\nActiveState=" + state + "\nControlGroup=" + cg +
			"\nInvocationID=run-1\nUnitFileState=static\nRestart=no\nNeedDaemonReload=no\nSendSIGKILL=no\n" +
			"Slice=-.slice\nMemoryHigh=infinity\nMemoryMax=4294967296\nCPUQuotaPerSecUSec=2s\n"), nil
	}
	return nil, nil
}

func (j *journey) read(path string) ([]byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	files := map[string]string{
		"/proc/sys/kernel/random/boot_id": "boot-1\n",
		"/proc/meminfo":                   "MemTotal: 33554432 kB\nMemAvailable: 17825792 kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n",
		"/proc/pressure/memory":           "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
		"/proc/pressure/io":               "some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
	}
	if j.active {
		dir := "/sys/fs/cgroup" + group
		files[dir+"/memory.current"] = "1073741824"
		files[dir+"/memory.stat"] = "anon 536870912\nshmem 0\nslab_unreclaimable 0\nkernel_stack 0\npagetables 0\n"
		files[dir+"/cpu.stat"] = "usage_usec 0\n"
	}
	if path == "/proc/stat" {
		j.ticks += 1000
		return []byte("cpu  0 0 0 " + strconv.Itoa(j.ticks) + " 0 0 0 0\n" + strings.Repeat("cpu0 0\n", 6)), nil
	}
	out, ok := files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return []byte(out), nil
}

func (j *journey) Scope(context.Context, int64, int64) (linuxhost.Scope, error) {
	return linuxhost.Scope{Owner: 1, Private: true, Trusted: true, CheckedAt: time.Now()}, nil
}

func (j *journey) Register(context.Context, int64, int64, string, string) ([]byte, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.registered = true
	return []byte("synthetic-jit-config"), nil
}

func (j *journey) Runner(context.Context, int64, int64, string) (linuxhost.Runner, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return linuxhost.Runner{CheckedAt: time.Now(), Registered: j.registered, Online: j.registered, Idle: true}, nil
}

func (j *journey) Remove(context.Context, int64, int64, string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.registered = false
	return nil
}

func (j *journey) Exclude(_ context.Context, slot, runner string) (linuxhost.Exclusion, error) {
	return linuxhost.Exclusion{Slot: slot, Runner: runner, CheckedAt: time.Now(), ListenerExcluded: true, NoWorker: true}, nil
}

func (j *journey) Restore(context.Context, string, string) error { return nil }

// TestQueuedJobStartsAndItsMemoryIsReleased follows one queued job through the
// real supervisor and Linux adapter, which keep the real clock, on this meter.
func TestQueuedJobStartsAndItsMemoryIsReleased(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	j := &journey{clock: time.Now().Add(-40 * time.Second)}
	live := false // once set, the meter's clock is the real one
	now := func() time.Time {
		j.mu.Lock()
		defer j.mu.Unlock()
		if live {
			return time.Now()
		}
		return j.clock
	}
	r := hostmeter.Readers{Run: j.run, ReadFile: j.read, Now: now,
		Probe: func(context.Context) error {
			time.Sleep(time.Millisecond)
			j.mu.Lock()
			j.clock = j.clock.Add(time.Millisecond)
			j.mu.Unlock()
			return nil
		}}
	slot := linuxhost.Slot{Profile: "linux", MemoryMiB: 4096, CPUs: 2, Unit: unit}
	beat := filepath.Join(dir, "heartbeat")
	meter, err := hostmeter.New(hostmeter.Config{OS: "linux", Slots: []linuxhost.Slot{slot}, Systemctl: "/usr/bin/systemctl",
		Heartbeat: beat, Horizon: 2 * time.Minute, MemoryStall: hostmeter.Limits{Elevated: 5, Severe: 20},
		IOStall: hostmeter.Limits{Elevated: 10, Severe: 40}}, r)
	if err != nil {
		t.Fatal(err)
	}
	for range 4 {
		_ = meter.Collect(ctx)
		j.mu.Lock()
		j.clock = j.clock.Add(10 * time.Second)
		j.mu.Unlock()
	}
	live = true

	watchdog := startWatchdog(t, beat)
	collect := func() {
		t.Helper()
		watchdog()
		if err := meter.Collect(ctx); err != nil {
			t.Fatal(err)
		}
	}

	slots := filepath.Join(dir, "slots.json")
	if err := linuxhost.Init(slots); err != nil {
		t.Fatal(err)
	}
	host, err := linuxhost.Open(linuxhost.Config{Enabled: true, Host: "casa", Repos: map[int64][]int64{1: {10}},
		Slots: []linuxhost.Slot{slot}, Systemctl: "/usr/bin/systemctl", CredentialDir: filepath.Join(dir, "credentials")},
		slots, j, meter, j, j.run)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ledger := filepath.Join(dir, "ledger.json")
	if err := supervisor.Init(ledger); err != nil {
		t.Fatal(err)
	}
	sup, err := supervisor.Open(supervisor.Config{Host: "casa", Owners: map[int64]supervisor.Owner{1: {Key: public, Repos: []int64{10}}},
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}}, Linux: 1,
		OSMarginMiB: 1024, ServiceLimit: time.Second, ServiceRecover: time.Second}, ledger, host)
	if err != nil {
		t.Fatal(err)
	}
	defer sup.Close()

	collect()
	if report, err := sup.Tick(ctx, time.Now()); err != nil || report.Reason != "baseline" {
		t.Fatalf("first tick %+v: %v", report, err)
	}
	job := supervisor.Job{Repo: 10, Run: 100, ID: 1, Attempt: 1, Profile: "linux"}
	raw, sig, err := supervisor.SignLease(private, supervisor.Lease{Owner: 1, Host: "casa", Boot: "boot-1", Writer: "w", Seq: 1,
		Expires: time.Now().Add(20 * time.Second), Limit: 1, JobMemoryMiB: 512, Jobs: []supervisor.Job{job}})
	if err != nil {
		t.Fatal(err)
	}
	if err := sup.Accept(time.Now(), raw, sig); err != nil {
		t.Fatal(err)
	}
	collect()
	report, err := sup.Tick(ctx, time.Now())
	if err != nil || report.Started != "zb-1" {
		t.Fatalf("tick %+v: %v; gaps %v", report, err, meter.Gaps())
	}
	wait(t, "the launch", func() bool {
		o, err := host.Observe(ctx)
		return err == nil && len(o.Guests) == 1 && o.Guests[0].Ready
	})
	collect()
	o, err := host.Observe(ctx)
	if err != nil || o.Guests[0].ResidentMiB != 512 || o.Watchdog.IsZero() {
		t.Fatalf("observation %+v: %v", o, err)
	}

	// The unit exits. The slot empties only on a measurement taken after that.
	j.mu.Lock()
	j.active = false
	j.mu.Unlock()
	if _, err := host.Withdraw(ctx, "zb-1"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := host.Destroy(ctx, "zb-1"); err == nil {
			t.Fatal("released on a measurement from before the exit")
		}
	}
	time.Sleep(time.Millisecond)
	collect()
	if err := host.Destroy(ctx, "zb-1"); err != nil {
		t.Fatal(err)
	}
}

const watchdogEnv = "ZEROBILL_TEST_HEARTBEAT"

// TestWatchdogProcess is the watchdog's own process, re-executed from the test
// binary. It beats once per line on standard input.
func TestWatchdogProcess(t *testing.T) {
	path := os.Getenv(watchdogEnv)
	if path == "" {
		return
	}
	w, err := hostmeter.OpenWatchdog(path, "linux", hostmeter.Readers{Now: time.Now,
		ReadFile: func(string) ([]byte, error) { return []byte("boot-1\n"), nil }})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		if err := w.Beat(context.Background()); err != nil {
			t.Fatal(err)
		}
		fmt.Println("beat")
	}
}

// startWatchdog returns a call that makes the other process beat.
func startWatchdog(t *testing.T, path string) func() {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWatchdogProcess$")
	cmd.Env = append(os.Environ(), watchdogEnv+"="+path)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("watchdog process: %v", err)
		}
	})
	lines := bufio.NewScanner(out)
	return func() {
		t.Helper()
		if _, err := fmt.Fprintln(in); err != nil {
			t.Fatal(err)
		}
		if !lines.Scan() || lines.Text() != "beat" {
			t.Fatalf("watchdog process answered %q", lines.Text())
		}
	}
}

func wait(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}
