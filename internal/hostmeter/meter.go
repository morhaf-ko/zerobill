// Package hostmeter implements linuxhost.Meter from native measurements: procfs,
// PSI, cgroup v2 and systemd for unit slots on Linux, and sysctl, vm_stat, top,
// iostat, ps, limactl and, with conservative accounting, lsof for instance slots
// on macOS. It reads, runs listing commands and calls one latency probe. It
// changes nothing on the host.
//
// Of the commands, only zerobill host reaches this package: its watchdog beats
// here, and its run refuses before any measurement. docs/hostmeter.md lists what
// it cannot prove.
//
// A value that cannot be read is an error, a zero Watchdog or a slot left out of
// ResidentMiB. It is never reported as zero. A failed probe is not one of these:
// it says the protected service is unhealthy, so the sample stands and reports
// supervisor.Unanswered as its ServiceLatency.
package hostmeter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	// fresh bounds the age of a measurement, of a heartbeat and of the gap
	// between two collections of one history.
	fresh = 15 * time.Second
	// warmup is how much unbroken history a growth forecast needs.
	warmup = 30 * time.Second
	// window is how much history is kept, at most one point per second.
	window  = 5 * time.Minute
	timeout = 10 * time.Second
	maxRead = 1 << 20
	// idleNoise is CPU use, in cores, too small to keep a core from CI.
	idleNoise = 0.1
	probeGap  = "probe"
)

// Readers are the only ways the meter and the watchdog reach the host.
type Readers struct {
	Run      linuxhost.Run                     // linuxhost.Exec on a real host
	ReadFile func(path string) ([]byte, error) // ReadFile on a real Linux host
	Probe    func(context.Context) error       // one request to the protected service
	Now      func() time.Time                  // time.Now
}

// ReadFile reads at most 1 MiB and fails on anything longer.
func ReadFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxRead+1))
	if err == nil && len(raw) > maxRead {
		err = fmt.Errorf("%s is longer than %d bytes", path, maxRead)
	}
	return raw, err
}

// HTTPProbe is a Readers.Probe that needs a 2xx answer from url itself.
func HTTPProbe(url string) func(context.Context) error {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode > 299 {
			return fmt.Errorf("probe: %s", res.Status)
		}
		_, err = io.Copy(io.Discard, io.LimitReader(res.Body, maxRead))
		return err
	}
}

// Limits are the calibrated readings at which pressure is elevated or severe.
type Limits struct{ Elevated, Severe float64 }

// Config is the operator's calibration. Nothing in it has a default.
type Config struct {
	OS string // "linux" with unit slots, or "darwin" with instance slots
	// Slots, Systemctl, UserUnits, Limactl and LimaBase must match the
	// linuxhost.Config that uses this meter.
	Slots     []linuxhost.Slot
	Systemctl string
	UserUnits bool
	Limactl   string
	LimaBase  string
	Tart      *linuxhost.Tart

	Heartbeat string // the file the watchdog process writes

	// Horizon is one guest's boot plus drain time, over which measured growth
	// is projected. DeclaredGrowthMiB is the least growth to assume.
	Horizon           time.Duration
	DeclaredGrowthMiB int

	// ConservativeAccounting is for a supervisor with the same option. Running VZ
	// slots are then identified as IdentifyVZGuests does. Off by default. macOS only.
	ConservativeAccounting bool
	// Background VMs reserve their full size and never count as CI slots.
	Background           *BackgroundVM
	AdditionalBackground *BackgroundVM // separate Lima home, Tart only

	// MemoryStall and IOStall are Linux PSI "some avg10" percentages. DiskMBps
	// is total macOS disk throughput.
	MemoryStall, IOStall, DiskMBps Limits
}

// reading is one collection before history is applied.
type reading struct {
	boot                     string
	totalMiB, availableMiB   int
	swapMiB, pressure, cores int
	autostart                bool
	resident                 map[string]int
	gaps                     map[string]string // why a slot is left out of resident
	vmsAccounted             bool              // macOS only, as linuxhost.Sample
	unmeasured               map[string]bool   // macOS only, as linuxhost.Sample
	// VM processes before the readings and the verified background PIDs in declaration order.
	census     []int
	background [2]int

	// macOS reports how many cores are busy now. Linux reports counters.
	busyCores float64
	ticks     ticks
}

type ticks struct {
	busy, total uint64
	guests      map[string]usage // by unit name
}

type usage struct {
	invocation string
	usec       uint64
}

type point struct {
	at    time.Time
	other int // MiB in use outside proven guest residency
}

// Meter is safe for concurrent use. Sample returns what the last Collect found,
// so call Collect every five seconds, and right before each
// supervisor.Tick: the supervisor rejects an observation dated after its clock.
type Meter struct {
	cfg Config
	r   Readers
	pid int

	collecting sync.Mutex // held for a whole collection
	history    []point
	boot       string
	prev       ticks
	prevAt     time.Time // when prev was read
	background [2]int    // reading.background of the last collection

	mu                 sync.Mutex // guards what Sample and Gaps read
	sample             linuxhost.Sample
	verifiedBackground [2]int // PIDs in the last published sample
	err                error
	gaps               map[string]string
	// A failed probe is held until samples have reported it for fresh, so a
	// later good probe cannot hide it from the supervisor.
	probe     error
	probeSeen time.Time // date of the first sample Sample returned with it
}

var _ linuxhost.Meter = (*Meter)(nil)

// New refuses an incomplete calibration.
func New(cfg Config, r Readers) (*Meter, error) {
	fail := func(what string) (*Meter, error) { return nil, errors.New("hostmeter: " + what) }
	ordered := func(l Limits) bool { return l.Elevated > 0 && l.Severe > l.Elevated }
	switch {
	case r.Run == nil || r.Probe == nil || r.Now == nil:
		return fail("command runner, probe and clock required")
	case !filepath.IsAbs(cfg.Heartbeat):
		return fail("absolute heartbeat path required")
	case cfg.Horizon <= 0 || cfg.DeclaredGrowthMiB < 0:
		return fail("calibrated horizon required")
	case cfg.OS == "linux" && (r.ReadFile == nil || !filepath.IsAbs(cfg.Systemctl)):
		return fail("linux needs a file reader and an absolute systemctl path")
	case cfg.OS == "linux" && (!ordered(cfg.MemoryStall) || !ordered(cfg.IOStall)):
		return fail("linux needs calibrated memory and IO stall limits")
	case cfg.Tart != nil && (cfg.OS != "darwin" || !cfg.ConservativeAccounting || cfg.LimaBase != "" || !filepath.IsAbs(cfg.Limactl)):
		return fail("Tart needs conservative Darwin accounting, Lima inventory and no Lima base")
	case cfg.OS == "darwin" && cfg.Tart == nil && (!filepath.IsAbs(cfg.Limactl) || cfg.LimaBase == ""):
		return fail("darwin needs an absolute limactl path and the base instance")
	case cfg.OS == "darwin" && !ordered(cfg.DiskMBps):
		return fail("darwin needs calibrated disk throughput limits")
	case cfg.OS != "linux" && cfg.OS != "darwin":
		return fail("OS must be linux or darwin")
	case cfg.ConservativeAccounting && cfg.OS != "darwin":
		return fail("conservative accounting needs darwin and its instance slots")
	case len(cfg.Slots) == 0:
		return fail("slots required")
	}
	seen := map[string]bool{cfg.LimaBase: true}
	if cfg.Tart != nil {
		seen[cfg.Tart.Base] = true
	}
	for _, s := range cfg.Slots {
		name := s.Unit
		if cfg.OS == "darwin" {
			name = s.Instance
		}
		if name == "" || s.Unit != "" && s.Instance != "" || seen[name] ||
			strings.HasPrefix(name, "-") || strings.ContainsRune(name, '/') {
			return fail("every slot needs its own unit on linux or its own instance on darwin")
		}
		seen[name] = true
	}
	if b := cfg.AdditionalBackground; b != nil {
		first := cfg.Background
		if cfg.Tart == nil || first == nil || first.LimaHome == b.LimaHome {
			return fail("a second background VM needs Tart and a separate Lima home")
		}
		if first.Name == b.Name || first.Device == b.Device && first.Inode == b.Inode {
			return fail("background VMs need distinct names and disks")
		}
	}
	for _, b := range []*BackgroundVM{cfg.Background, cfg.AdditionalBackground} {
		if b == nil {
			continue
		}
		switch err := b.validate(); {
		case !cfg.ConservativeAccounting:
			return fail("a background VM needs conservative accounting")
		case err != nil:
			return fail(err.Error())
		case seen[b.Name]:
			return fail("the background VM cannot be a slot or the base")
		}
	}
	return &Meter{cfg: cfg, r: r, pid: os.Getpid()}, nil
}

// Collect takes one measurement. After an error, Sample returns that error until
// a later collection succeeds, except after a failed probe: Collect returns it,
// and Sample returns the sample with supervisor.Unanswered, as it does after
// later good probes until the failure has been reported for 15 seconds.
func (m *Meter) Collect(ctx context.Context) error {
	m.collecting.Lock()
	defer m.collecting.Unlock()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sample, gaps, down, err := m.measure(ctx)
	if err != nil {
		err = fmt.Errorf("hostmeter: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case down != nil:
		down = fmt.Errorf("hostmeter: service latency: %w", down)
		m.probe, m.probeSeen = down, time.Time{}
	case err == nil && !m.probeSeen.IsZero():
		// A tick fresh or more after the one before admits nothing, so every
		// tick that could admit has seen the failure by now.
		if age := sample.At.Sub(m.probeSeen); age < 0 || age >= fresh {
			m.probe = nil
		}
	}
	if m.probe != nil {
		sample.ServiceLatency = supervisor.Unanswered
		if gaps == nil {
			gaps = map[string]string{}
		}
		gaps[probeGap] = m.probe.Error()
	}
	m.sample, m.gaps, m.err = sample, gaps, err
	m.verifiedBackground = m.background
	return errors.Join(err, down)
}

// now drops the monotonic reading, which stops while a Mac sleeps.
func (m *Meter) now() time.Time { return m.r.Now().Round(0) }

// measure returns a failed probe apart from err, which is evidence it could not
// read.
func (m *Meter) measure(ctx context.Context) (sample linuxhost.Sample, gaps map[string]string, down, err error) {
	var none linuxhost.Sample
	// The measurement is dated when it began, the oldest any part of it can be.
	at := m.now()
	read := m.linux
	if m.cfg.OS == "darwin" {
		read = m.darwin
	}
	got, err := read(ctx)
	if errors.Is(err, errTartCensusChanged) && ctx.Err() == nil {
		// A clone can boot or exit between censuses. Discard the partial
		// reading and retry once under the original collection deadline.
		got, err = read(ctx)
	}
	// Readings that used up the time are not the service's failure.
	if err == nil {
		err = ctx.Err()
	}
	// A declared VM whose process is not the one last verified is watched for a
	// whole healthy window again, so is one that could not be verified.
	if m.cfg.Background != nil {
		if err != nil {
			got.background = [2]int{}
		}
		if got.background[0] != 0 && got.background != m.background {
			m.history = nil
		}
		m.background = got.background
	}
	if err != nil {
		return none, nil, nil, err
	}
	began := m.r.Now()
	down = m.r.Probe(ctx)
	latency := m.r.Now().Sub(began)
	// A cancelled collection says nothing about the service.
	if errors.Is(ctx.Err(), context.Canceled) {
		return none, got.gaps, nil, ctx.Err()
	}
	if down == nil {
		down = ctx.Err() // answered after the time was up
	}
	if down == nil && latency <= 0 {
		return none, got.gaps, nil, errors.New("service latency was not measurable")
	}

	// A reboot, a sleep or a clock step ends the history.
	if n := len(m.history); n > 0 {
		if gap := at.Sub(m.history[n-1].at); got.boot != m.boot || gap <= 0 || gap >= fresh {
			m.history, m.prev = nil, ticks{}
		}
	}
	m.boot = got.boot
	prev, elapsed := m.prev, at.Sub(m.prevAt)
	m.prev, m.prevAt = got.ticks, at
	other := got.totalMiB - got.availableMiB
	for _, held := range got.resident {
		other -= held
	}
	// One point per clock second bounds the history.
	if n := len(m.history); n > 0 && at.Truncate(time.Second).Equal(m.history[n-1].at.Truncate(time.Second)) {
		m.history = m.history[:n-1]
	}
	m.history = append(m.history, point{at, other})
	for at.Sub(m.history[0].at) > window {
		m.history = m.history[1:]
	}
	span := at.Sub(m.history[0].at)
	if span < warmup {
		return none, got.gaps, down, fmt.Errorf("warming up: %s of %s of history", span.Round(time.Second), warmup)
	}

	lowest := other
	for _, p := range m.history {
		lowest = min(lowest, p.other)
	}
	growth := math.Ceil(float64(other-lowest) * max(1, float64(m.cfg.Horizon)/float64(span)))

	busy := got.busyCores
	if m.cfg.OS == "linux" {
		if busy, err = localCores(prev, got, elapsed); err != nil {
			return none, got.gaps, down, err
		}
	}
	growthMiB := max(m.cfg.DeclaredGrowthMiB, int(min(growth, float64(got.totalMiB))))
	cpus := max(0, got.cores-max(0, int(math.Ceil(busy-idleNoise))))
	// The background VM may grow to its whole size after a start. Readings
	// already show part of it, which is counted again rather than guessed.
	for _, b := range []*BackgroundVM{m.cfg.Background, m.cfg.AdditionalBackground} {
		if b == nil {
			continue
		}
		reserve := b.MemoryMiB + b.OverheadMiB
		growthMiB = min(growthMiB, math.MaxInt-reserve) + reserve
		cpus = max(0, max(0, cpus-b.CPUs)-b.OverheadCPUs)
	}
	return linuxhost.Sample{
		At: at, Boot: got.boot, AvailableMiB: got.availableMiB,
		GrowthMiB: growthMiB, CPUs: cpus, SwapMiB: got.swapMiB, Pressure: got.pressure,
		ServiceLatency: latency, Autostart: got.autostart, ResidentMiB: got.resident,
		VMsAccounted: got.vmsAccounted, Unmeasured: got.unmeasured,
	}, got.gaps, down, nil
}

// Sample returns the last measurement with the watchdog's current heartbeat,
// which is zero unless a live watchdog of this boot is proven.
func (m *Meter) Sample(context.Context) (linuxhost.Sample, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sample
	switch age := m.now().Sub(s.At); {
	case m.err != nil:
		return linuxhost.Sample{}, m.err
	case s.At.IsZero():
		return linuxhost.Sample{}, errors.New("hostmeter: nothing collected yet")
	case age < 0 || age >= fresh:
		return linuxhost.Sample{}, errors.New("hostmeter: the last collection is stale")
	}
	at, err := m.heartbeat(s.Boot)
	delete(m.gaps, watchdogGap)
	if err != nil {
		if m.gaps == nil {
			m.gaps = map[string]string{}
		}
		m.gaps[watchdogGap] = err.Error()
	}
	if m.probe != nil && m.probeSeen.IsZero() {
		m.probeSeen = s.At
	}
	s.Watchdog, s.ResidentMiB, s.Unmeasured = at, maps.Clone(s.ResidentMiB), maps.Clone(s.Unmeasured)
	return s, nil
}

// Gaps says why the last collection left a slot out, by slot name, why the
// watchdog is unproven, under "watchdog", and which probe failure the sample
// reports, under "probe".
func (m *Meter) Gaps() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.gaps)
}
