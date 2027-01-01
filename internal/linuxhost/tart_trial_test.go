//go:build darwin && arm64 && tarttrial

package linuxhost_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// The trial guest, and what admission assumes beside it. The overhead and the
// margin are assumed, not measured.
const (
	trialRAMMiB      = 4096
	trialCPUs        = 2
	trialOverheadMiB = 256
	trialMarginMiB   = 2048
)

// room denies a start unless memory pressure is normal and the guest, its
// overhead and the OS margin fit in what is available.
func room(m hostmeter.Memory) error {
	if need := trialRAMMiB + trialOverheadMiB + trialMarginMiB; m.Pressure != 0 || m.AvailableMiB < need {
		return fmt.Errorf("host preflight denied: pressure %d and %d MiB available, need pressure 0 and %d MiB", m.Pressure, m.AvailableMiB, need)
	}
	return nil
}

func readMemory(ctx context.Context) (hostmeter.Memory, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return hostmeter.ReadMemory(ctx, hostmeter.Readers{Run: linuxhost.Exec})
}

func preflight(ctx context.Context) (hostmeter.Memory, error) {
	m, err := readMemory(ctx)
	if err == nil {
		err = room(m)
	}
	return m, err
}

// TestTartPreflight only reads this Mac's memory. It needs no Tart and touches
// no VM.
func TestTartPreflight(t *testing.T) {
	// A sample of a busy host: kernel level 2, which is warning.
	if room(hostmeter.Memory{AvailableMiB: 1337, Pressure: 1}) == nil {
		t.Fatal("a busy host passed the preflight")
	}
	m, err := preflight(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d MiB available, pressure %d, %d MiB swap used", m.AvailableMiB, m.Pressure, m.SwapMiB)
}

// vmCensus ties every VM process on this Mac to a named Lima guest or to one of
// more, and fails otherwise.
type vmCensus func(ctx context.Context, more ...hostmeter.VZGuest) (map[string]int, error)

// trialSlot is a supervisor.Host with one slot for a disposable Tart clone. It
// controls its own clone only, never forces it off, and keeps it on any doubt.
// Without github it registers nothing: the test stands in for the assignment.
type trialSlot struct {
	tart, home string
	census     vmCensus
	baseline   map[string]int // the VM processes that are not the trial's
	vm         *trialVM       // nil while the slot is empty
	fault      error          // evidence that waiting cannot repair
	marker     string         // what a passed job leaves in the guest
	github     *trialGitHub   // nil for the dummy
}

type trialVM struct {
	guest                 supervisor.Guest
	name                  string
	disk                  os.FileInfo
	done                  chan error // tart run's result, once reaped
	exited                bool
	exit                  error
	owner                 int // the clone's VM process, once identified
	ready, handed, passed bool
}

// reaped reports that the tart run child has ended and been waited for.
func (vm *trialVM) reaped() bool {
	if !vm.exited {
		select {
		case vm.exit = <-vm.done:
			vm.exited = true
		default:
		}
	}
	return vm.exited
}

func (h *trialSlot) run(ctx context.Context, args ...string) ([]byte, error) {
	return linuxhost.Exec(ctx, nil, h.tart, args...)
}

func (h *trialSlot) check(ctx context.Context, name string, running bool) error {
	var info struct {
		OS, State   string
		CPU, Memory int
		Running     bool
	}
	state := "stopped"
	if running {
		state = "running"
	}
	data, err := h.run(ctx, "get", name, "--format", "json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &info); err != nil || info.OS != "linux" || info.State != state || info.Running != running || info.CPU != trialCPUs || info.Memory != trialRAMMiB {
		return fmt.Errorf("unexpected VM state for %s: %+v", name, info)
	}
	return nil
}

// inventory reports that the Tart home holds the base, the slot's clone and
// nothing else.
func (h *trialSlot) inventory() bool {
	want := []string{"proof"}
	if h.vm != nil {
		want = append(want, h.vm.name)
	}
	entries, err := os.ReadDir(filepath.Join(h.home, "vms"))
	return err == nil && slices.EqualFunc(entries, slices.Sorted(slices.Values(want)),
		func(e os.DirEntry, name string) bool { return e.Name() == name })
}

// identify requires the baseline processes and no VM beyond them, except one for
// the clone when it runs, whose PID stays what it was first found to be.
func (h *trialSlot) identify(ctx context.Context, running bool) error {
	var more []hostmeter.VZGuest
	if running {
		more = append(more, hostmeter.VZGuest{Instance: h.vm.name, Tart: true})
	}
	found, err := h.census(ctx, more...)
	if err != nil {
		return err
	}
	pid := 0
	if running {
		pid = found[h.vm.name]
		delete(found, h.vm.name)
	}
	if !maps.Equal(found, h.baseline) {
		return fmt.Errorf("baseline VM processes changed from %v to %v", h.baseline, found)
	}
	if running {
		if h.vm.owner != 0 && h.vm.owner != pid {
			h.fault = fmt.Errorf("the clone's VM process changed from %d to %d", h.vm.owner, pid)
			return h.fault
		}
		h.vm.owner = pid
	}
	return nil
}

// gone requires that the kernel knows no process of the clone's PID, which a
// filtered process list cannot show, and that the baseline is restored.
func (h *trialSlot) gone(ctx context.Context) error {
	if h.vm.owner == 0 {
		return errors.New("the clone's VM process was never identified")
	}
	if err := syscall.Kill(h.vm.owner, 0); !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("the clone's VM process %d is not proven gone: %v", h.vm.owner, err)
	}
	return h.identify(ctx, false)
}

// original requires the clone's disk to be the regular file, with one link, that
// was there when the clone was made.
func (h *trialSlot) original() error {
	disk := filepath.Join(h.home, "vms", h.vm.name, "disk.img")
	info, err := os.Lstat(disk)
	if err != nil {
		return err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || !info.Mode().IsRegular() || stat.Nlink != 1 ||
		h.vm.disk != nil && !os.SameFile(h.vm.disk, info) {
		return fmt.Errorf("%s is not the clone's own disk", disk)
	}
	h.vm.disk = info
	return nil
}

// Observe reads memory afresh every time. The clone's own memory is never read,
// so none of it is ever added back.
func (h *trialSlot) Observe(ctx context.Context) (supervisor.Observation, error) {
	// Before the sample is dated, so a slow answer cannot make it stale.
	if h.github != nil && h.vm != nil && h.vm.handed {
		if err := h.github.poll(ctx); err != nil {
			h.fault = err
		}
	}
	at := time.Now()
	m, err := readMemory(ctx)
	if err != nil {
		return supervisor.Observation{}, err
	}
	o := supervisor.Observation{
		At: at, Boot: m.Boot, AvailableMiB: m.AvailableMiB, SwapMiB: m.SwapMiB, Pressure: m.Pressure,
		// Not measured: one guest's CPUs are declared free, and there is no
		// protected service and no independent watchdog.
		CPUs: trialCPUs, ServiceLatency: time.Millisecond, Watchdog: at,
		Complete: h.inventory(),
	}
	vm := h.vm
	if vm == nil {
		o.VMsAccounted = h.identify(ctx, false) == nil
		return o, nil
	}
	state := supervisor.GuestState{Name: vm.guest.Name, ResidentMiB: -1}
	if vm.reaped() {
		o.VMsAccounted, state.Done = h.gone(ctx) == nil, true
		if vm.exit != nil || !vm.passed {
			h.fault = fmt.Errorf("guest %s exited without evidence: %v", vm.name, vm.exit)
		}
	} else {
		o.VMsAccounted = h.identify(ctx, true) == nil
		state.Unmeasured = o.VMsAccounted
		if o.VMsAccounted && !vm.ready {
			h.probe(ctx)
		}
		if vm.handed && !vm.passed {
			probe, stop := context.WithTimeout(ctx, 2*time.Second)
			data, err := h.run(probe, "exec", vm.name, "/bin/sh", "-ec", "test -f /tmp/handoff-passed && test ! -L /tmp/handoff-passed && test \"$(stat -c %U:%a /tmp/handoff-passed)\" = runner:644 && cat /tmp/handoff-passed")
			stop()
			vm.passed = err == nil && string(data) == h.marker
		}
	}
	state.Ready = vm.ready
	if vm.handed {
		job := vm.guest.Want
		state.Job = &job
	}
	if h.github != nil { // only GitHub says who listens and what was assigned
		state.Ready, state.Job = h.github.online, h.github.job
	}
	o.Guests = []supervisor.GuestState{state}
	return o, nil
}

// probe marks the identified clone ready once its guest waits for input.
func (h *trialSlot) probe(ctx context.Context) {
	probe, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	if _, err := h.run(probe, "exec", h.vm.name, "systemctl", "is-active", "--quiet", "zerobill-runner.path"); err != nil {
		return
	}
	err := errors.Join(h.check(ctx, h.vm.name, true), h.original())
	if err == nil {
		_, err = h.run(ctx, "exec", h.vm.name, "/bin/sh", "-ec", "! command -v sudo && test \"$(id -nG)\" = admin && test ! -e /tmp/handoff-passed && test ! -L /tmp/handoff-passed && test ! -e /run/zerobill/jitconfig && test ! -e /run/zerobill/.staging")
	}
	if err != nil {
		h.fault = err
		return
	}
	h.vm.ready = true
}

// verified requires the running clone and the home to be as readiness found
// them, which may be a while ago.
func (h *trialSlot) verified(ctx context.Context) error {
	if h.vm.reaped() {
		return fmt.Errorf("clone %s has stopped", h.vm.name)
	}
	if err := errors.Join(h.check(ctx, h.vm.name, true), h.original(), h.identify(ctx, true)); err != nil {
		return err
	}
	if !h.inventory() {
		return errors.New("the Tart home holds more than the base and the clone")
	}
	return nil
}

// give passes input to the guest's helper on standard input, so it appears in no
// argument list, and Exec keeps the helper's output out of errors.
func (h *trialSlot) give(ctx context.Context, input []byte) error {
	_, err := linuxhost.Exec(ctx, input, h.tart, "exec", "-i", h.vm.name, "/usr/local/libexec/zerobill-handoff")
	h.vm.handed = err == nil
	return err
}

// assign stands in for GitHub giving the listening guest its job.
func (h *trialSlot) assign(ctx context.Context) error {
	if err := h.verified(ctx); err != nil {
		return err
	}
	return h.give(ctx, []byte("dummy"))
}

// Verify knows the one synthetic repository, or asks GitHub about the real one.
func (h *trialSlot) Verify(ctx context.Context, owner, repo int64) error {
	if h.github != nil {
		return h.github.verify(ctx, owner, repo)
	}
	if owner != 1 || repo != 1 {
		return errors.New("not the trial repository")
	}
	return nil
}

// Start clones the base and boots it, with a fresh preflight before each.
func (h *trialSlot) Start(ctx context.Context, g supervisor.Guest) error {
	if h.vm != nil {
		return errors.New("the slot is taken")
	}
	if h.github != nil && h.github.registered {
		return errors.New("one registration per trial, so no second guest")
	}
	if _, err := preflight(ctx); err != nil {
		return err
	}
	if !h.inventory() {
		return errors.New("the Tart home holds more than the base")
	}
	if err := errors.Join(h.check(ctx, "proof", false), h.identify(ctx, false)); err != nil {
		return err
	}
	name := fmt.Sprintf("zb-trial-%d-%s", os.Getpid(), g.Name)
	if _, err := h.run(ctx, "clone", "proof", name); err != nil {
		return err
	}
	h.vm = &trialVM{guest: g, name: name, done: make(chan error, 1)}
	if err := errors.Join(h.check(ctx, name, false), h.original()); err != nil {
		return err
	}
	// tart run owns the VM for its lifetime. Never let a readiness timeout
	// force-kill it or silently retry without the host-side filter.
	cmd := exec.Command(h.tart, "run", name, "--no-graphics", "--no-audio", "--no-clipboard", "--net-softnet",
		"--net-softnet-block=@host,@peers,0.0.0.0/8,10.0.0.0/8,100.64.0.0/10,127.0.0.0/8,169.254.0.0/16,172.16.0.0/12,192.168.0.0/16,224.0.0.0/4,240.0.0.0/4,out proto tcp port 53,out proto udp port 53,in 0.0.0.0/0",
		"--net-softnet-allow=out proto tcp 1.1.1.1/32 port 53,out proto udp 1.1.1.1/32 port 53,out proto tcp 9.9.9.9/32 port 53,out proto udp 9.9.9.9/32 port 53")
	cmd.Stderr = os.Stderr
	// The host may have changed while cloning. A denial keeps the stopped clone.
	if _, err := preflight(ctx); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := h.vm.done
	go func() { done <- cmd.Wait() }()
	return nil
}

// Withdraw removes no listener: a guest without input has none, and the trial
// cannot take a registered one back.
func (h *trialSlot) Withdraw(_ context.Context, name string) (bool, error) {
	switch {
	case h.vm == nil:
		return false, nil
	case name != h.vm.guest.Name:
		return false, fmt.Errorf("guest %s is not the trial's", name)
	}
	busy := h.vm.handed && !h.vm.reaped()
	if busy && h.github != nil && h.github.job == nil {
		return false, errors.New("the listener cannot be withdrawn, so the guest is kept")
	}
	return busy, nil
}

// Destroy deletes the clone once it has powered itself off and is proven gone.
func (h *trialSlot) Destroy(ctx context.Context, name string) error {
	vm := h.vm
	switch {
	case vm == nil: // Start failed before there was a clone
		return nil
	case name != vm.guest.Name:
		return fmt.Errorf("guest %s is not the trial's", name)
	case !vm.reaped():
		return fmt.Errorf("%w: the guest has not powered off", supervisor.ErrPending)
	case vm.exit != nil || !vm.passed:
		return fmt.Errorf("inspect clone %s: it has no evidence of a passed job", vm.name)
	}
	if h.github != nil {
		if err := h.github.settled(ctx); err != nil {
			if !errors.Is(err, supervisor.ErrPending) {
				h.fault = err
			}
			return err
		}
	}
	if err := h.check(ctx, vm.name, false); err != nil {
		return err
	}
	// Its VM process may outlive tart run for a moment.
	if err := h.gone(ctx); err != nil {
		return fmt.Errorf("%w: %w", supervisor.ErrPending, err)
	}
	if err := h.original(); err != nil {
		return err
	}
	if _, err := h.run(ctx, "delete", vm.name); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(h.home, "vms", vm.name)); !os.IsNotExist(err) {
		return fmt.Errorf("cannot verify deletion of %s: %v", vm.name, err)
	}
	h.vm = nil
	return nil
}

// trial drives one supervisor as its controller and its local launcher.
type trial struct {
	t               *testing.T
	s               *supervisor.Supervisor
	slot            *trialSlot
	owner, launcher ed25519.PrivateKey
	ownerID         int64
	sequence        uint64
}

func newTrial(t *testing.T, slot *trialSlot, ownerID, repoID int64) *trial {
	t.Helper()
	public, owner, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	launcherPublic, launcher, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ledger.json")
	if err := supervisor.Init(path); err != nil {
		t.Fatal(err)
	}
	s, err := supervisor.Open(supervisor.Config{
		Host:     "studio",
		Owners:   map[int64]supervisor.Owner{ownerID: {Key: public, Repos: []int64{repoID}}},
		Launcher: launcherPublic,
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: trialRAMMiB, CPUs: trialCPUs, OverheadMiB: trialOverheadMiB}},
		Linux:    1, OSMarginMiB: trialMarginMiB,
		ServiceLimit: time.Second, ServiceRecover: time.Second,
		ConservativeAccounting: true,
	}, path, slot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &trial{t: t, s: s, slot: slot, owner: owner, launcher: launcher, ownerID: ownerID}
}

func (r *trial) status() supervisor.Status {
	r.t.Helper()
	status, err := r.s.Status()
	if err != nil {
		r.t.Fatal(err)
	}
	return status
}

// offer signs and accepts a lease for the queued jobs, once the boot is known.
func (r *trial) offer(jobs ...supervisor.Job) {
	r.t.Helper()
	boot := r.status().Boot
	if boot == "" {
		return
	}
	r.sequence++
	raw, sig, err := supervisor.SignLease(r.owner, supervisor.Lease{Owner: r.ownerID, Host: "studio", Boot: boot, Writer: "trial",
		Seq: r.sequence, Expires: time.Now().Add(supervisor.MaxLease), Limit: 1, JobMemoryMiB: trialRAMMiB, Jobs: jobs})
	if err == nil {
		err = r.s.Accept(time.Now(), raw, sig)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// until ticks, each time under a fresh signed lease for the queued jobs, until
// done accepts a report.
func (r *trial) until(ctx context.Context, what string, done func(supervisor.Report) bool, jobs ...supervisor.Job) {
	r.t.Helper()
	for {
		if len(jobs) > 0 {
			r.offer(jobs...)
		}
		report, err := r.s.Tick(ctx, time.Now())
		if err != nil {
			r.t.Fatal(err)
		}
		for _, alert := range report.Alerts {
			r.t.Log(alert)
		}
		if r.slot.fault != nil {
			r.t.Fatal(r.slot.fault)
		}
		if report.Reason == "start" {
			r.t.Fatal("the guest did not start")
		}
		if done(report) {
			return
		}
		select {
		case <-ctx.Done():
			r.t.Fatalf("no %s; the supervisor last held for %q", what, report.Reason)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (r *trial) drain(resume bool) {
	r.t.Helper()
	r.sequence++
	raw, sig, err := supervisor.SignDrain(r.launcher, supervisor.DrainRequest{Host: "studio", Boot: r.status().Boot,
		Holder: "ai", Seq: r.sequence, Expires: time.Now().Add(supervisor.MaxLease), Resume: resume})
	if err == nil {
		err = r.s.Drain(time.Now(), raw, sig)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// openSlot checks the dedicated home, the host and the VMs already running, and
// returns an empty slot with the memory read before anything started.
func openSlot(t *testing.T) (*trialSlot, hostmeter.Memory) {
	t.Helper()
	home := os.Getenv("TART_HOME")
	// The identity check refuses links, so refuse them before any guest starts.
	if real, err := filepath.EvalSymlinks(home); err != nil || real != home || !filepath.IsAbs(home) {
		t.Fatal("set a dedicated TART_HOME, resolved and without links")
	}
	t.Setenv("TART_NO_AUTO_PRUNE", "1")
	path, err := exec.LookPath("tart")
	if err != nil {
		t.Fatal(err)
	}
	user, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// The operator names every Lima guest that runs. The trial only reads them.
	limaHome := filepath.Join(user, ".lima")
	var lima []hostmeter.VZGuest
	for _, name := range strings.Fields(os.Getenv("ZEROBILL_TART_TRIAL_LIMA")) {
		lima = append(lima, hostmeter.VZGuest{Instance: name, Dir: filepath.Join(limaHome, name), VMType: "vz"})
	}
	slot := &trialSlot{tart: path, home: home, marker: "passed\n", census: func(ctx context.Context, more ...hostmeter.VZGuest) (map[string]int, error) {
		return hostmeter.IdentifyVZGuests(ctx, hostmeter.Readers{Run: linuxhost.Exec, Now: time.Now}, os.Lstat,
			limaHome, home, append(slices.Clip(lima), more...))
	}}
	before, err := preflight(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if slot.baseline, err = slot.census(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slot.inventory() {
		t.Fatal("the Tart home must hold the proof base and no other VM")
	}
	return slot, before
}

// TestTartHandoff runs two jobs, one after the other, through one supervised
// slot, each drained while it runs. Demand and assignment are synthetic, the
// guest is real. See docs/testing.md.
func TestTartHandoff(t *testing.T) {
	if os.Getenv("ZEROBILL_TART_TRIAL") != "dummy" {
		t.Fatal("set ZEROBILL_TART_TRIAL=dummy")
	}
	slot, before := openSlot(t)
	r := newTrial(t, slot, 1, 1)
	job := func(id int64) supervisor.Job {
		return supervisor.Job{Repo: 1, Run: 1, ID: id, Attempt: 1, Profile: "linux"}
	}
	r.until(t.Context(), "first sample", func(supervisor.Report) bool { return true })
	for i := int64(1); i <= 2; i++ {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		defer cancel()
		if i > 1 {
			if _, err := preflight(ctx); err != nil {
				t.Fatalf("not resuming, the drain stays held: %v", err)
			}
			r.drain(true)
		}
		key := job(i).Key(1)
		held := func(match func(supervisor.Commitment) bool) bool {
			guests := r.status().Guests
			return len(guests) == 1 && match(guests[0])
		}
		r.until(ctx, "listening guest", func(supervisor.Report) bool {
			return held(func(c supervisor.Commitment) bool { return c.Live && c.Listening == key }) && slot.vm != nil && slot.vm.ready
		}, job(i))
		name := slot.vm.name
		t.Logf("clone %s ready after %s; inspect it on failure", name, time.Since(start).Round(time.Millisecond))
		if err := slot.assign(ctx); err != nil {
			t.Fatal(err)
		}
		r.until(ctx, "running job", func(supervisor.Report) bool {
			return held(func(c supervisor.Commitment) bool { return c.Running == key })
		}, job(i))
		r.drain(false)
		if r.s.Released(time.Now(), "ai") {
			t.Fatal("a receipt while the job runs")
		}
		// The drain holds the next job back, and no receipt comes before the clone
		// is verified gone and deleted.
		r.until(ctx, "release receipt", func(report supervisor.Report) bool {
			if report.Started != "" {
				t.Fatalf("guest %s started under a drain", report.Started)
			}
			released := r.s.Released(time.Now(), "ai")
			if released && slot.vm != nil {
				t.Fatalf("a receipt while clone %s is kept", slot.vm.name)
			}
			return released
		}, job(i+1))
		if status := r.status(); len(status.Guests) != 0 || status.Strays != 0 || status.Unverified || !slot.inventory() {
			t.Fatalf("the slot is not empty: %+v", status)
		}
		if err := slot.identify(ctx, false); err != nil {
			t.Fatal(err)
		}
		after, err := readMemory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("job %d passed, %s deleted and receipt given after %s; %d MiB available, %d before the trial",
			i, name, time.Since(start).Round(time.Millisecond), after.AvailableMiB, before.AvailableMiB)
	}
}
