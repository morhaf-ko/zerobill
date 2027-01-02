// Package supervisor admits one-job CI guests on one host from both owners'
// signed demand, under one local CPU and memory budget.
//
// It drives the host only through the Host interface. Package linuxhost
// implements it for Linux guests; no Apple driver ships. The opt-in controller
// and drain commands use this package's lease, status and drain types. zerobill
// host links this package and linuxhost through package hostagent, and opens a
// Supervisor only for a config that sets start_guests. A driver must prove what this package can only assume: guest
// isolation from credentials, the LAN and the host, one-job registration scoped
// to a single repository, real memory return and an independent watchdog.
// A host whose guests share one memory ceiling, as Casa's containers do, sets
// SharedMiB. Cross-host claims are not handled here: package dispatch offers
// each attempt to one host at a time.
//
// Admission holds while a listed guest's resident memory is unknown.
// Config.ConservativeAccounting, off by default, lends around a running Linux
// guest whose memory cannot be read: nothing is added back to the available
// memory and its charge stays whole. It releases nothing.
//
// Any fresh sample may show a guest. A guest's absence releases nothing, and an
// empty host gives no drain receipt, unless the sample was taken after the last
// start, shutdown and drain. With ConservativeAccounting the sample must also
// account for every VM. A receipt does not trust timestamps for the drain: it
// waits for the third distinct sample read since then, which Host's sampling
// rules place after it even when the clock has been set back.
//
// Each job attempt gets three guests. One counts from before the host is asked to
// start it, so neither new leases nor restarts reset the count. It is given back
// when a job takes the guest, when the host's own policy withdraws a guest it has
// seen listening, or when a local drain takes a guest that is still booting. That
// last case needs a Start that returned without error and, on the same Tick, a
// fresh sample that lists the guest, not exited and within the boot limit. Every
// other end of a start counts. A spent attempt stays blocked until GitHub reruns
// the job or the operator calls Retry. An owner with sixteen unused attempts on record gets no new ones.
package supervisor

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

const (
	sampleFresh    = 15 * time.Second
	recoveryWindow = 3 * time.Minute
	idleGrace      = 60 * time.Second
	bootLimit      = 5 * time.Minute
	// pendingLimit is how long a withdrawal or shutdown may report ErrPending
	// before it is alerted as quarantined.
	pendingLimit = 5 * time.Minute
	// receiptSamples is the distinct samples a drain receipt needs. The first may
	// have been finished before the drain and the second begun before it; only the
	// third is sure to have begun after it.
	receiptSamples = 3
	maxServed      = 256
	maxTries       = 3
	maxTracked     = 16
	maxLinux       = 3
	maxMacOS       = 1
)

// Guest phases. A guest keeps its full charge in every one of them.
const (
	starting  = "starting"  // reserved, not yet listening
	idle      = "idle"      // listening for its one job
	assigned  = "assigned"  // running it; never stopped
	draining  = "draining"  // listener may still take a job
	withdrawn = "withdrawn" // listener gone, guest still to destroy
	destroyed = "destroyed" // shutdown accepted, waiting to leave inventory
)

// Unanswered is the ServiceLatency of a protected service that did not answer.
// It is pressure under any configured limit.
const Unanswered = time.Duration(math.MaxInt64)

// ErrPending marks a Withdraw or Destroy that is only still under way. The
// guest keeps its charge and is asked about again, without an alert until
// pendingLimit has passed.
var ErrPending = errors.New("supervisor: still in progress")

// Profile is a fixed, locally approved guest size. Overhead is the measured VM
// cost on top of the guest; a profile without it cannot start.
type Profile struct {
	MacOS                     bool
	RAMMiB, CPUs              int
	OverheadMiB, OverheadCPUs int
}

// Owner is one GitHub account's controller key and verified repository IDs.
type Owner struct {
	Key   ed25519.PublicKey
	Repos []int64
}

// Config holds the host's own limits. They win over any lease. Missing
// calibration admits nothing.
type Config struct {
	Host     string
	Owners   map[int64]Owner
	Launcher ed25519.PublicKey
	Profiles map[string]Profile
	// Linux and MacOS cap concurrent guests, at most three and one. Zero
	// disables that system.
	Linux, MacOS int
	// SharedMiB is one memory ceiling over all guests, zero if the host has
	// none. Every Linux profile must fit it with all Linux slots full.
	SharedMiB                    int
	OSMarginMiB                  int
	ServiceLimit, ServiceRecover time.Duration
	// ConservativeAccounting lets Studio start another guest while a Linux
	// guest the host reports as Unmeasured runs. It also holds starts unless the
	// host accounts for every VM and no commitment is on its way out. Off by
	// default. It takes Observation.AvailableMiB to be a lower bound that
	// already excludes whatever such a guest holds. While a VM is unaccounted it
	// releases no charge and gives no drain receipt either.
	ConservativeAccounting bool
}

// Observation is one sample of the host.
type Observation struct {
	// At is when sampling began, on the clock Tick's time is read from. It may be
	// before the Tick.
	At           time.Time
	Boot         string
	AvailableMiB int // free for new use, before the OS margin
	GrowthMiB    int // the larger of measured and declared local growth
	CPUs         int // CPUs local work leaves to CI, counting those guests use
	SwapMiB      int
	Pressure     int // 0 normal, 1 elevated, 2 or more severe
	// ServiceLatency is the measured latency of the local service being
	// protected, or Unanswered.
	ServiceLatency time.Duration
	Watchdog       time.Time // last heartbeat of the independent watchdog
	Autostart      bool      // something else can start CI guests
	Complete       bool      // Guests lists every guest in the managed namespace
	// VMsAccounted says that every VM running on the host was positively tied
	// to a managed guest. Only Config.ConservativeAccounting reads it.
	VMsAccounted bool
	Guests       []GuestState
}

// GuestState is one managed guest. It stays listed until its VM has exited and
// returned its memory.
type GuestState struct {
	Name        string
	ResidentMiB int // negative when it cannot be attributed
	// Unmeasured, with a ResidentMiB of -1, says more: the guest's VM is known
	// to run healthily, and its resident memory is the one thing that cannot be
	// read. It is never set for an invalid reading.
	Unmeasured bool
	Ready      bool // listening for a job
	Job        *Job // what GitHub actually assigned
	Done       bool // the job ended or the runner exited
}

// Guest is one commitment. It deliberately carries no credential.
type Guest struct {
	Name    string // also the namespace of the guest's own disk and cache
	Owner   int64
	Profile string
	MacOS   bool
	Want    Job  // the queued attempt it was started for
	Actual  *Job // the attempt it was given
	Phase   string
	Since   time.Time
	// Started records that Start returned without error. Without it, a drain
	// does not give a booting guest's start back.
	Started bool `json:",omitzero"`
	// Pending is when the current withdrawal or shutdown first reported
	// ErrPending.
	Pending time.Time `json:",omitzero"`
	RAMMiB  int       // full charge including overhead, fixed at reservation
	CPUs    int
}

func (g *Guest) live() bool       { return g.Phase == starting || g.Phase == idle || g.Phase == assigned }
func (g *Guest) unassigned() bool { return g.Phase == starting || g.Phase == idle }

// Host drives guests. Calls return promptly; progress shows in Observe.
// Withdraw and Destroy return an error wrapping ErrPending while work that needs
// no attention is under way.
type Host interface {
	// Observe may answer with a sample taken before the call, but only with the
	// latest one finished. Samples are taken one at a time and each has its own
	// At. Drain receipts rest on this.
	Observe(ctx context.Context) (Observation, error)
	// Verify rechecks that the repository is still the owner's, private and
	// trusted, right before a listener is registered for it or kept.
	Verify(ctx context.Context, owner, repo int64) error
	// Start creates a fresh guest with its own disk and cache and registers one
	// just-in-time runner scoped to g.Want.Repo. Every later Observe lists the
	// guest until it is destroyed; one that is missing counts as gone.
	Start(ctx context.Context, g Guest) error
	// Withdraw removes the guest's listener. assigned means a job got there
	// first and is still running. An error means nobody knows.
	Withdraw(ctx context.Context, name string) (assigned bool, err error)
	// Destroy shuts the guest down gracefully and deletes its disk, cache and
	// registration. It never forces and never touches another guest.
	Destroy(ctx context.Context, name string) error
}

// Report says what one Tick did and why it did not admit more.
type Report struct {
	Reason  string
	Started string
	Alerts  []string
	// Memory holds what was compared when Reason is "memory" because the
	// sampled memory ran out, and is nil otherwise.
	Memory *MemoryBudget
}

// MemoryBudget is one refused comparison, in MiB. A guest needs
// request <= available + resident - os_margin - growth - committed, where the
// margin cannot take the first two below zero.
type MemoryBudget struct {
	AvailableMiB int `json:"available_mib"`
	ResidentMiB  int `json:"resident_mib"` // committed guests' memory, added back
	OSMarginMiB  int `json:"os_margin_mib"`
	GrowthMiB    int `json:"growth_mib"` // as sampled, background reservations included
	CommittedMiB int `json:"committed_mib"`
	RequestMiB   int `json:"request_mib"`
}

func (r *Report) alert(format string, args ...any) {
	r.Alerts = append(r.Alerts, fmt.Sprintf(format, args...))
}

// Supervisor owns one host's commitments. Its methods are safe for concurrent
// use and take the caller's clock. Only Tick calls the host, and only Close
// waits for a Tick.
type Supervisor struct {
	// ticking lets one Tick run at a time and Close wait for it. Only a Tick
	// changes the guests. mu guards all that follows and is never held across a
	// host call.
	ticking sync.Mutex
	mu      sync.Mutex
	cfg     Config
	host    Host
	path    string
	lock    *os.File
	state   ledger
	saved   []byte          // the ledger as last written
	leases  map[int64]Lease // in memory: a restart needs fresh authority

	boot, closed                  string // closed is why the last Tick shut admission
	prevAt, healthySince, emptyAt time.Time
	prevSwap                      int

	// clock only measures how long something has taken. strays and inventoried
	// describe the last observation: how many guests it listed outside the
	// ledger, and when by clock it was sampled, zero unless it was complete.
	// unsaved is a ledger write that failed during this Tick's host calls.
	clock       func() time.Time
	opened      time.Time // by clock, when this process took the ledger
	strays      int
	inventoried time.Time
	unsaved     error

	// samples counts the distinct samples read by Observe calls made since the
	// latest drain or Open, and sampled is the At of the last one counted.
	samples int
	sampled time.Time
	// drained holds one signal that a drain was applied, for the caller of Tick.
	drained chan struct{}
}

// Validate is Open's check of a config. It reads and changes nothing.
func (cfg Config) Validate() error {
	if cfg.Host == "" || cfg.Linux < 0 || cfg.Linux > maxLinux || cfg.MacOS < 0 || cfg.MacOS > maxMacOS {
		return errors.New("supervisor: host identity and guest caps within three Linux and one macOS required")
	}
	if cfg.SharedMiB < 0 || cfg.SharedMiB > 0 && cfg.MacOS > 0 {
		return errors.New("supervisor: a shared ceiling covers Linux guests only")
	}
	if cfg.ConservativeAccounting && (cfg.Host != "studio" || cfg.SharedMiB > 0) {
		return errors.New("supervisor: conservative accounting is for studio, which has no shared ceiling")
	}
	for name, p := range cfg.Profiles {
		if cfg.SharedMiB > 0 && !p.MacOS && cfg.Linux > 0 && p.RAMMiB+p.OverheadMiB > cfg.SharedMiB/cfg.Linux {
			return fmt.Errorf("supervisor: profile %s does not fit the shared ceiling with all %d slots full", name, cfg.Linux)
		}
	}
	keys := map[string]bool{string(cfg.Launcher): len(cfg.Launcher) > 0}
	for id, o := range cfg.Owners {
		if id <= 0 || len(o.Key) != ed25519.PublicKeySize || keys[string(o.Key)] {
			return errors.New("supervisor: every owner needs an ID and its own key")
		}
		keys[string(o.Key)] = true
	}
	return nil
}

// Open takes over an initialized ledger. A missing, locked or unreadable one is
// an error.
func Open(cfg Config, path string, host Host) (*Supervisor, error) {
	if host == nil {
		return nil, errors.New("supervisor: a driver is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	// A guest keeps the size it was started with, so a profile must not change
	// under a running supervisor.
	cfg.Profiles = maps.Clone(cfg.Profiles)
	lock, err := atomicfile.Lock(path)
	if err != nil {
		return nil, err
	}
	state, err := loadLedger(path)
	if err != nil {
		lock.Close()
		return nil, err
	}
	return &Supervisor{cfg: cfg, host: host, path: path, lock: lock, state: state, leases: map[int64]Lease{}, drained: make(chan struct{}, 1), clock: time.Now, opened: time.Now()}, nil
}

// Retry is the operator's recovery once the cause of failed starts is fixed: it
// forgets the owner's unused starts. Charges and served attempts stay. Nothing
// exposes it yet; whatever does must authenticate the operator.
func (s *Supervisor) Retry(owner int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return os.ErrClosed
	}
	before := maps.Clone(s.state.Tries)
	maps.DeleteFunc(s.state.Tries, func(key string, _ int) bool { return ownedKey(owner, key) })
	err := s.save()
	if err != nil {
		s.state.Tries = before
	}
	return err
}

func ownedKey(owner int64, key string) bool {
	return strings.HasPrefix(key, strconv.FormatInt(owner, 10)+"/")
}

func (s *Supervisor) tracked(owner int64) (n int) {
	for key := range s.state.Tries {
		if ownedKey(owner, key) {
			n++
		}
	}
	return n
}

// guarantees reports that a guest of the profile gets at least that much memory.
func (s *Supervisor) guarantees(profile string, mib int) bool {
	return s.cfg.Profiles[profile].RAMMiB >= mib
}

// dropped reports that current authority no longer asks for the attempt.
func (s *Supervisor) dropped(now time.Time, owner int64, key string) bool {
	lease, ok := s.leases[owner]
	return ok && now.Before(lease.Expires) &&
		!slices.ContainsFunc(lease.Jobs, func(j Job) bool { return j.Key(owner) == key })
}

// withdraw takes an unused listener back for the host's own reasons. One that
// was listening had started properly, so it does not count against its job. Nor
// does one a drain takes while this Tick's sample shows it booting.
func (s *Supervisor) withdraw(g *Guest, booting bool) {
	if g.Phase == idle || booting && len(s.state.Holders) > 0 {
		s.refund(g)
	}
	g.Phase = draining
}

// refund gives back the start of a guest the host took away through no fault of
// its own.
func (s *Supervisor) refund(g *Guest) {
	key := g.Want.Key(g.Owner)
	if s.state.Tries[key]--; s.state.Tries[key] <= 0 {
		delete(s.state.Tries, key)
	}
}

// Close releases the ledger once any Tick under way has finished. It leaves
// every guest as it is.
func (s *Supervisor) Close() error {
	s.ticking.Lock()
	defer s.ticking.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return os.ErrClosed
	}
	lock := s.lock
	s.lock = nil
	return lock.Close()
}

// Tick reconciles the ledger with one observation, withdraws what may no longer
// listen and starts at most one guest. The error reports a failed ledger write,
// after which nothing new is started. now is the current time, read right before
// the call: an older one has samples taken during the call refused.
//
// Drains, leases and status reads are served while a host call runs, and each
// decision after it reads them again.
func (s *Supervisor) Tick(ctx context.Context, now time.Time) (Report, error) {
	began := s.clock()
	s.ticking.Lock()
	defer s.ticking.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return Report{}, os.ErrClosed
	}
	// current is the caller's time moved on by however long this Tick has run.
	current := func() time.Time { return now.Add(s.since(began)) }
	s.unsaved = nil
	if s.state.Calling {
		// The process ended during a start or shutdown, so when that call ended is
		// unknown.
		s.state.Calling = false
		s.mark(now)
	}
	// A clock set back leaves Cutoff ahead of every sample for as long as it went
	// back, so start again from this Tick. A caller's time that is itself old is
	// not that: only one read from the clock can tell its age.
	old := now != now.Round(0) && began.Sub(now) > ClockSkew
	if at := current().Round(0); !old && s.state.Cutoff.Sub(at) > ClockSkew {
		s.state.Cutoff = at
	}
	// Nor may a guest's timers wait for the clock to catch up, so one dated that
	// far ahead starts over. Times that kept their monotonic readings are never
	// ahead by this comparison, and go on counting.
	if at := current(); !old {
		for _, g := range s.state.Guests {
			if g.Since.Sub(at) > ClockSkew {
				g.Since = at
			}
			if g.Pending.Sub(at) > ClockSkew {
				g.Pending = at
			}
		}
	}
	var r Report
	var o Observation
	var err error
	drains := s.state.DrainSeq
	s.away(func() { o, err = s.host.Observe(ctx) })
	// Evidence is judged as it arrives: the sample and the watchdog's beat may
	// have aged out while the host was being read.
	arrived := current()
	valid := err == nil && usable(arrived, o)
	// A drain that arrived during the read leaves this sample out of its count.
	if valid && drains == s.state.DrainSeq && !o.At.Equal(s.sampled) {
		s.samples, s.sampled = s.samples+1, o.At
	}
	// Only a sample taken after the last start, shutdown and drain proves that
	// something is gone.
	recent := o.At.After(s.state.Cutoff)
	proven := recent && (!s.cfg.ConservativeAccounting || o.VMsAccounted)
	// An inventory that lists a name twice contradicts itself, so it is not one
	// to admit, release or give a receipt on.
	o.Complete = o.Complete && distinct(o.Guests)
	s.lapse(arrived)

	// hold blocks new starts; shut also withdraws every unused listener.
	hold, resident, attributed, lendable := "", 0, false, false
	s.inventoried = time.Time{}
	booting := map[*Guest]bool{}
	if valid {
		if s.sample(o) {
			hold = "baseline"
		}
		resident, attributed, lendable, s.strays = s.reconcile(now, o, proven, booting, &r)
		switch {
		case !o.Complete:
			hold = "inventory"
		case s.strays > 0:
			hold = "orphan"
		case s.cfg.ConservativeAccounting && !o.VMsAccounted:
			hold = "unaccounted"
		case !attributed && !lendable:
			hold = "attribution"
		}
		if hold == "" && !recent {
			hold = "outdated"
		}
		if o.Complete && recent {
			s.inventoried = s.clock().Add(o.At.Sub(current()))
		}
	} else {
		s.healthySince = time.Time{}
	}
	// A receipt rests on this, so it follows the observation at once.
	s.emptyAt = time.Time{}
	if valid && proven && o.Complete && !o.Autostart && len(o.Guests) == 0 && len(s.state.Guests) == 0 {
		s.emptyAt = o.At
	}
	sample := policy.HostSample{
		At: o.At, FreeMiB: max(0, o.AvailableMiB+resident-s.cfg.OSMarginMiB), GrowthMiB: o.GrowthMiB, CPUs: o.CPUs,
		ServiceLatency: o.ServiceLatency, ServiceLimit: s.cfg.ServiceLimit,
	}
	s.shed(ctx, arrived, current, o, valid, attributed, sample, booting, &r)
	// A failed write must not stop withdrawal, only admission.
	saveErr := s.save()
	s.retire(ctx, now, current, &r)
	switch closed := s.shut(arrived, o, valid); {
	case closed != "":
		r.Reason = closed
	case hold != "":
		r.Reason = hold
	// Read after withdrawal and shutdown have run, which may have moved a guest.
	case s.cfg.ConservativeAccounting && slices.ContainsFunc(s.state.Guests, func(g *Guest) bool { return !g.live() }):
		r.Reason = "releasing"
	case saveErr != nil || s.unsaved != nil:
		r.Reason = "ledger"
	default:
		r.Reason, saveErr = s.admit(ctx, current, o, sample, resident, &r)
	}
	return r, errors.Join(saveErr, s.unsaved, s.save())
}

// away makes a host call without mu, so drains, leases and status reads never
// wait for the host. It saves first, so what they read is on disk. A failed
// write is kept for the Tick: the call still runs, since withdrawal must not
// stop, but nothing new starts. Only the holder of ticking may call it.
func (s *Supervisor) away(call func()) {
	if err := s.save(); err != nil {
		s.unsaved = err
	}
	s.mu.Unlock()
	defer s.mu.Lock()
	call()
}

// mutate makes a host call that adds or removes a guest. The ledger says so
// before the call and dates it afterwards.
func (s *Supervisor) mutate(current func() time.Time, call func()) {
	s.state.Calling = true
	s.away(call)
	s.state.Calling = false
	s.mark(current())
}

// mark moves Cutoff up to t, as wall time: a reloaded ledger has no other.
func (s *Supervisor) mark(t time.Time) {
	if t = t.Round(0); t.After(s.state.Cutoff) {
		s.state.Cutoff = t
	}
}

// lapse ends for good the authority of each lease that no longer holds at now:
// one past its expiry or its lifetime, or one expiring further off than any
// accepted lease can, as after the clock is set back. Only a new signed lease
// restores it.
func (s *Supervisor) lapse(now time.Time) {
	for owner, l := range s.leases {
		if !now.Before(l.Expires) || l.Expires.Sub(now) > MaxLease+ClockSkew || !s.clock().Before(l.until) {
			l.Expires = time.Time{}
			s.leases[owner] = l
		}
	}
}

// since is how long ago clock gave t. The wall clock runs on through a suspend
// and the monotonic one may not, so it takes the longer.
func (s *Supervisor) since(t time.Time) time.Duration {
	now := s.clock()
	return max(now.Sub(t), now.Round(0).Sub(t.Round(0)))
}

func distinct(guests []GuestState) bool {
	seen := map[string]bool{}
	for _, g := range guests {
		if seen[g.Name] {
			return false
		}
		seen[g.Name] = true
	}
	return true
}

// usable reports that the sample is well formed, taken no later than at and
// still fresh then.
func usable(at time.Time, o Observation) bool {
	return o.Boot != "" && !o.At.IsZero() && !at.Before(o.At) && at.Sub(o.At) < sampleFresh &&
		o.AvailableMiB >= 0 && o.GrowthMiB >= 0 && o.CPUs >= 0 && o.SwapMiB >= 0 && o.Pressure >= 0 && o.ServiceLatency > 0
}

// shut names why no unused listener may stay, empty while admission is open.
// valid says that the observation holds at now.
func (s *Supervisor) shut(now time.Time, o Observation, valid bool) string {
	switch {
	case len(s.state.Holders) > 0:
		return "exclusive"
	case !valid:
		return "stale"
	case s.cfg.OSMarginMiB <= 0 || s.cfg.ServiceRecover <= 0 || s.cfg.ServiceLimit < s.cfg.ServiceRecover:
		return "uncalibrated"
	case o.Watchdog.IsZero() || o.Watchdog.Sub(now) > ClockSkew || now.Sub(o.Watchdog) >= sampleFresh:
		return "watchdog"
	case o.Autostart:
		return "autostart"
	case s.state.Recovering && s.state.Ceiling == 0:
		return "pressure"
	}
	return ""
}

// sample tracks the boot session and pressure hysteresis. It reports true when
// there is no recent sample to compare with: at startup, after sleep, or after
// the supervisor stopped.
func (s *Supervisor) sample(o Observation) (baseline bool) {
	if o.Boot != s.boot {
		s.boot, s.prevAt = o.Boot, time.Time{}
	}
	if o.Boot != s.state.Boot {
		// A reboot ends every earlier session, including whoever held a drain.
		s.state.Boot, s.state.Writers, s.state.Holders, s.state.DrainSeq = o.Boot, map[int64]writer{}, nil, 0
		clear(s.leases)
	}
	baseline = s.prevAt.IsZero() || !o.At.After(s.prevAt) || o.At.Sub(s.prevAt) >= sampleFresh
	switch {
	case o.Pressure >= 2 || !baseline && o.SwapMiB > s.prevSwap ||
		o.ServiceLatency > s.cfg.ServiceLimit || o.ServiceLatency == Unanswered:
		s.state.Recovering, s.state.Ceiling, s.healthySince = true, 0, time.Time{}
	case !s.state.Recovering:
	case o.Pressure > 0 || o.ServiceLatency > s.cfg.ServiceRecover:
		s.healthySince = time.Time{}
	case baseline || s.healthySince.IsZero():
		s.healthySince = o.At
	case o.At.Sub(s.healthySince) >= recoveryWindow:
		s.state.Ceiling++
		s.state.Recovering, s.healthySince = s.state.Ceiling < s.cfg.Linux+s.cfg.MacOS, o.At
	}
	s.prevAt, s.prevSwap = o.At, o.SwapMiB
	return baseline
}

// reconcile moves each commitment to what the host actually shows. It returns
// the resident memory provably used by committed guests, whether that covers
// every one of them, whether conservative accounting may start a guest all the
// same, and how many listed guests the ledger does not hold. proven says that a
// guest missing from a complete list is gone. It adds to booting the started
// guests that the sample shows still booting.
func (s *Supervisor) reconcile(now time.Time, o Observation, proven bool, booting map[*Guest]bool, r *Report) (resident int, attributed, lendable bool, strays int) {
	listed := map[string]GuestState{}
	for _, g := range o.Guests {
		listed[g.Name] = g
	}
	attributed, lendable = o.Complete, o.Complete && s.cfg.ConservativeAccounting
	s.state.Guests = slices.DeleteFunc(s.state.Guests, func(g *Guest) bool {
		state, ok := listed[g.Name]
		delete(listed, g.Name)
		gone := !ok && o.Complete && proven
		if g.Phase == destroyed {
			switch {
			case gone:
				return true
			case ok:
				r.alert("guest %s is still listed after shutdown", g.Name)
			default:
				r.alert("guest %s is not proven gone after shutdown", g.Name)
			}
		}
		if ok {
			if state.ResidentMiB < 0 || state.ResidentMiB > g.RAMMiB {
				attributed = false
				// Only a positively known running Linux guest with no reading is
				// lent around. Anything else unknown holds.
				lendable = lendable && state.ResidentMiB == -1 && state.Unmeasured && !state.Done && !g.MacOS
			} else {
				resident += state.ResidentMiB
			}
			switch {
			case state.Job == nil:
			case g.Actual == nil && g.Phase != destroyed:
				job := *state.Job
				g.Actual, g.Phase, g.Since, g.Pending = &job, assigned, now, time.Time{}
				s.serve(job.Key(g.Owner))
				delete(s.state.Tries, job.Key(g.Owner))
				delete(s.state.Tries, g.Want.Key(g.Owner))
				if job.Repo != g.Want.Repo {
					r.alert("guest %s was given a job outside its registration scope", g.Name)
				}
			case g.Actual != nil && state.Job.Key(g.Owner) != g.Actual.Key(g.Owner):
				// A one-job runner cannot do this. Its running work is kept all
				// the same, and counts as served so no other guest starts for it.
				key := state.Job.Key(g.Owner)
				r.alert("guest %s reported a second job %s after %s", g.Name, key, g.Actual.Key(g.Owner))
				if !slices.Contains(s.state.Served, key) {
					s.serve(key)
				}
				delete(s.state.Tries, key)
				if !state.Done && g.Phase != destroyed {
					g.Phase = assigned
				}
			}
		}
		if !g.live() {
			return false
		}
		switch {
		case gone || state.Done,
			g.Phase == starting && !state.Ready && now.Sub(g.Since) >= bootLimit:
			g.Phase = draining
		case g.Phase == idle && now.Sub(g.Since) >= idleGrace:
			// A cancelled job leaves no record; one still waiting does.
			if key := g.Want.Key(g.Owner); s.dropped(now, g.Owner, key) {
				delete(s.state.Tries, key)
			}
			g.Phase = draining
		case g.Phase == starting && state.Ready:
			g.Phase, g.Since = idle, now
		case g.Phase == starting && g.Started && ok:
			booting[g] = true
		}
		return false
	})
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		r.alert("guest %s is not in the ledger; left untouched", name)
	}
	return resident, attributed, lendable, len(listed)
}

func (s *Supervisor) serve(key string) {
	s.state.Served = append(s.state.Served, key)
	s.state.Served = s.state.Served[max(0, len(s.state.Served)-maxServed):]
}

type usage struct{ ramMiB, cpus, linux, macOS int }

func (s *Supervisor) used(count func(*Guest) bool) (u usage) {
	for _, g := range s.state.Guests {
		if !count(g) {
			continue
		}
		u.ramMiB, u.cpus = u.ramMiB+g.RAMMiB, u.cpus+g.CPUs
		if g.MacOS {
			u.macOS++
		} else {
			u.linux++
		}
	}
	return u
}

// shed marks unused listeners for withdrawal, newest first. Assigned jobs are
// never touched. Each pass applies every gate as it then stands, then asks the
// host about one repository and starts over, so a drain or lease that arrives
// meanwhile counts for every listener.
func (s *Supervisor) shed(ctx context.Context, arrived time.Time, current func() time.Time, o Observation, valid, attributed bool, h policy.HostSample, booting map[*Guest]bool, r *Report) {
	eligible := map[*Guest]bool{}
	for {
		s.closed = s.shut(arrived, o, valid)
		s.lapse(current())
		var unchecked *Guest
		for _, g := range slices.Backward(s.state.Guests) {
			if !g.unassigned() {
				continue
			}
			lease, ok := s.leases[g.Owner]
			u := s.used((*Guest).live)
			// A lowered cap only sheds its own system.
			over := !g.MacOS && u.linux > s.cfg.Linux || g.MacOS && u.macOS > s.cfg.MacOS ||
				s.state.Recovering && u.linux+u.macOS > s.state.Ceiling ||
				u.cpus > h.CPUs || attributed && u.ramMiB > h.FreeMiB-h.GrowthMiB
			passed, checked := eligible[g]
			switch {
			case s.closed != "", !ok, !current().Before(lease.Expires), over, slices.Contains(lease.Withheld, g.Want.Repo),
				!s.guarantees(g.Profile, lease.JobMemoryMiB),
				len(s.owned(g.Owner, (*Guest).live)) > lease.Limit,
				checked && !passed:
				s.withdraw(g, booting[g])
			case !checked && unchecked == nil:
				unchecked = g
			}
		}
		if unchecked == nil {
			return
		}
		var err error
		s.away(func() { err = s.host.Verify(ctx, unchecked.Owner, unchecked.Want.Repo) })
		if err != nil {
			r.alert("guest %s is no longer eligible: %v", unchecked.Name, err)
		}
		eligible[unchecked] = err == nil
	}
}

func (s *Supervisor) owned(owner int64, count func(*Guest) bool) []*Guest {
	var out []*Guest
	for _, g := range s.state.Guests {
		if g.Owner == owner && count(g) {
			out = append(out, g)
		}
	}
	return out
}

// underway reports that err only says the current step has not finished, and
// has not said so for too long.
func underway(now time.Time, g *Guest, err error) bool {
	if !errors.Is(err, ErrPending) {
		g.Pending = time.Time{}
		return false
	}
	if g.Pending.IsZero() {
		g.Pending = now
	}
	return now.Sub(g.Pending) < pendingLimit
}

// retire withdraws and destroys. Anything it cannot confirm keeps its charge and
// is tried again, never forced.
func (s *Supervisor) retire(ctx context.Context, now time.Time, current func() time.Time, r *Report) {
	for _, g := range s.state.Guests {
		if g.Phase == draining {
			var busy bool
			var err error
			s.away(func() { busy, err = s.host.Withdraw(ctx, g.Name) })
			switch {
			case err != nil:
				if !underway(now, g, err) {
					r.alert("guest %s quarantined, withdrawal unconfirmed: %v", g.Name, err)
				}
				continue
			case busy:
				r.alert("guest %s has a job; keeping it", g.Name)
				g.Phase, g.Pending = assigned, time.Time{}
				delete(s.state.Tries, g.Want.Key(g.Owner))
				continue
			}
			g.Phase, g.Pending = withdrawn, time.Time{}
		}
		if g.Phase == withdrawn {
			var err error
			s.mutate(current, func() { err = s.host.Destroy(ctx, g.Name) })
			if err != nil {
				if !underway(now, g, err) {
					r.alert("guest %s quarantined, shutdown failed: %v", g.Name, err)
				}
				continue
			}
			g.Phase, g.Pending = destroyed, time.Time{}
		}
	}
}

// claims returns the attempts that already have a guest or were already served.
// A listener is scoped to one repository and size, so pools are too.
func (s *Supervisor) claims() map[string]bool {
	claimed := map[string]bool{}
	for _, key := range s.state.Served {
		claimed[key] = true
	}
	type pool struct {
		repo    int64
		profile string
	}
	for owner, lease := range s.leases {
		queued, listeners, wanted := map[pool][]string{}, map[pool][]policy.PollingListener{}, map[string]bool{}
		for _, j := range lease.Jobs {
			if key := j.Key(owner); !claimed[key] {
				p := pool{j.Repo, j.Profile}
				queued[p], wanted[key] = append(queued[p], key), true
			}
		}
		for _, g := range s.owned(owner, func(g *Guest) bool { return g.live() || g.Phase == draining }) {
			l := policy.PollingListener{Requested: g.Want.Key(owner)}
			if g.Actual != nil {
				l.Actual = g.Actual.Key(owner)
			} else if g.unassigned() && !wanted[l.Requested] {
				l.Requested = "" // its request is gone, so it is free for another
			}
			p := pool{g.Want.Repo, g.Profile}
			listeners[p] = append(listeners[p], l)
		}
		// An attempt stays claimed even if its lease now requests another profile.
		for p, poolListeners := range listeners {
			for key := range policy.PollingClaims(queued[p], poolListeners) {
				claimed[key] = true
			}
		}
	}
	return claimed
}

// admit reserves and starts one guest. Every gate is read in the same hold of mu
// that writes the charge, and the charge is durable before the host is asked to
// start the guest.
func (s *Supervisor) admit(ctx context.Context, current func() time.Time, o Observation, h policy.HostSample, resident int, r *Report) (string, error) {
	verified, ineligible := map[string]bool{}, map[string]bool{}
	for {
		now := current()
		s.lapse(now)
		if closed := s.shut(now, o, usable(now, o)); closed != "" {
			return closed, nil
		}
		if s.unsaved != nil {
			return "ledger", nil
		}
		var found Report
		g, key, reason := s.next(now, h, ineligible, &found)
		if key != "" && !verified[key] {
			var err error
			s.away(func() { err = s.host.Verify(ctx, g.Owner, g.Want.Repo) })
			if err != nil {
				r.alert("repository %d is not eligible: %v", g.Want.Repo, err)
				ineligible[key] = true
			} else {
				verified[key] = true
			}
			continue // the gates may have moved, so read them all again
		}
		r.Alerts = append(r.Alerts, found.Alerts...)
		if key == "" {
			if len(ineligible) > 0 {
				reason = "ineligible"
			}
			if reason == "memory" && found.Memory != nil {
				b := *found.Memory
				b.AvailableMiB, b.ResidentMiB, b.OSMarginMiB = o.AvailableMiB, resident, s.cfg.OSMarginMiB
				r.Memory = &b
			}
			return reason, nil
		}
		s.state.Next++
		g.Name, s.state.LastOwner = "zb-"+strconv.FormatUint(s.state.Next, 10), g.Owner
		charged := g
		s.state.Guests = append(s.state.Guests, &charged)
		s.state.Tries[key]++
		s.emptyAt = time.Time{}
		s.state.Calling = true // on disk together with the charge
		if err := s.save(); err != nil {
			s.state.Calling = false
			s.state.Guests = s.state.Guests[:len(s.state.Guests)-1]
			if s.state.Tries[key]--; s.state.Tries[key] == 0 {
				delete(s.state.Tries, key)
			}
			return "ledger", err
		}
		var err error
		s.mutate(current, func() { err = s.host.Start(ctx, g) })
		if err != nil {
			// The guest may exist, so it stays charged until proven gone.
			r.alert("guest %s failed to start: %v", g.Name, err)
			charged.Phase = draining
			return "start", nil
		}
		charged.Started, r.Started = true, g.Name
		return "", nil
	}
}

// next picks the attempt that current authority and the sample allow a guest
// for. An empty key comes with the reason there is none. It changes nothing.
func (s *Supervisor) next(now time.Time, h policy.HostSample, ineligible map[string]bool, r *Report) (picked Guest, key, reason string) {
	ceiling := s.cfg.Linux + s.cfg.MacOS
	if s.state.Recovering {
		ceiling = s.state.Ceiling
	}
	u := s.used(func(*Guest) bool { return true })
	h.CommittedMiB, h.CommittedCPUs = u.ramMiB, u.cpus
	claimed, reason := s.claims(), "no demand"
	maps.Copy(claimed, ineligible)

	var jobs []policy.ShadowJob
	wanted := map[string]Guest{}
	for _, owner := range slices.Sorted(maps.Keys(s.leases)) {
		lease := s.leases[owner]
		if !now.Before(lease.Expires) {
			reason = "lease"
			continue
		}
		full := s.tracked(owner) >= maxTracked
		if full && len(lease.Jobs) > 0 {
			r.alert("owner %d has %d attempts with unused starts, so no other job starts; fix the host and call Retry", owner, maxTracked)
		}
		for _, j := range lease.Jobs {
			key := j.Key(owner)
			if claimed[key] || slices.Contains(lease.Withheld, j.Repo) {
				continue
			}
			if n := s.state.Tries[key]; n >= maxTries || n == 0 && full {
				if n >= maxTries {
					r.alert("job %s is blocked after %d starts; rerun it, or fix the host and call Retry", key, n)
				}
				reason = "failed"
				continue
			}
			p := s.cfg.Profiles[j.Profile]
			free := s.cfg.Linux - u.linux
			if p.MacOS {
				free = s.cfg.MacOS - u.macOS
			}
			// ShadowLimit counts additional starts, so every cap here is
			// what remains.
			free = min(free, ceiling-u.linux-u.macOS, lease.Limit-len(s.owned(owner, func(*Guest) bool { return true })))
			n, why := 0, "slots"
			var budget *MemoryBudget
			switch {
			case p.RAMMiB <= 0 || p.CPUs <= 0 || p.OverheadMiB <= 0 || p.OverheadCPUs < 0:
				why = "uncalibrated"
			case !s.guarantees(j.Profile, lease.JobMemoryMiB):
				why = "memory"
			case free > 0:
				// Guests charged under an earlier configuration may be larger.
				if s.cfg.SharedMiB > 0 {
					if free = min(free, (s.cfg.SharedMiB-u.ramMiB)/(p.RAMMiB+p.OverheadMiB)); free <= 0 {
						why = "memory"
						break
					}
				}
				if n, why = policy.ShadowLimit(now, h, p.RAMMiB+p.OverheadMiB, p.CPUs+p.OverheadCPUs, free); why == "memory" {
					budget = &MemoryBudget{GrowthMiB: h.GrowthMiB, CommittedMiB: h.CommittedMiB, RequestMiB: p.RAMMiB + p.OverheadMiB}
				}
			}
			if n == 0 {
				reason, r.Memory = why, budget
				continue
			}
			jobs = append(jobs, policy.ShadowJob{Owner: strconv.FormatInt(owner, 10), Key: key, Studio: true})
			wanted[key] = Guest{Owner: owner, Profile: j.Profile, MacOS: p.MacOS, Want: j, Phase: starting, Since: now,
				RAMMiB: p.RAMMiB + p.OverheadMiB, CPUs: p.CPUs + p.OverheadCPUs}
		}
	}
	first := policy.ProjectBurst(jobs, claimed, 1, 0, strconv.FormatInt(s.state.LastOwner, 10))
	if len(first) == 0 {
		return Guest{}, "", reason
	}
	key = first[0].Job.Key
	return wanted[key], key, ""
}
