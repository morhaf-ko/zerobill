// Package linuxhost implements supervisor.Host for one-job Linux guests in slots
// the operator fixed in advance: Lima instances cloned from a stopped base, or
// installed systemd units that each run one fresh container. It runs only
// systemctl and limactl, with argument lists built from local configuration.
//
// A unit slot with Slot.Control asks that socket to start and release it, and
// never runs systemctl start or stop on the unit itself. The guest's name is the
// generation. The slot keeps its record and registration file until the control
// answers closed, however idle the unit looks, as a start whose answer was lost
// may still arrive.
//
// Only hostagent.OpenGuests opens it, for a host config that sets start_guests,
// and a zero Config is disabled. Package registration is the Authority and package
// hostmeter a Meter. No Fence ships. Neither a controller nor a guest can name a
// unit, an instance or a command: a lease only picks among configured profiles
// and repositories.
//
// Missing evidence keeps a slot, and so the supervisor's charge. A running guest
// that holds a registration is stopped only after one of two proofs that its
// listener can take no job: the Fence excluded it and found no worker, or, with
// Config.Withdrawal, Withdrawer confirmed a removal GitHub refuses for a busy
// runner. GitHub, read after that, must show no unfinished job. A slot empties
// only after its unit or VM exited and a later measurement reports exactly zero
// for it. The adapter never forces a shutdown.
//
// GitHub's ordinary REST DELETE forces the removal, so Authority.Remove is not
// the busy guard. A running guest's is removed only after the Fence.
package linuxhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	// fresh bounds the age of a scope answer and of the watchdog's heartbeat.
	fresh = 15 * time.Second
	// observed is how old Observe lets its sample or the watchdog's beat get
	// while it reads GitHub. The rest of fresh is left for the caller.
	observed     = 10 * time.Second
	opTimeout    = 5 * time.Minute
	stateVersion = 1

	launching = "launch"
	stopping  = "stop"
	releasing = "release"

	// What record.Listener holds with Config.Withdrawal.
	unconfigured = "unconfigured" // the guest never got a registration
	configured   = "configured"   // it may have one and listen
)

var (
	// ErrBusy is Authority.Remove's and Withdrawer.Withdraw's answer while a job
	// holds the runner.
	ErrBusy = errors.New("linuxhost: runner has a job")
	// ErrDisabled refuses every launch until the operator enables the host.
	ErrDisabled = errors.New("linuxhost: disabled")

	guestName    = regexp.MustCompile(`^zb-[0-9]+$`)
	hostName     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	unitName     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]*\.service$`)
	instanceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// Scope is what GitHub says about a repository at CheckedAt. Trusted means its
// workflows and contributors still meet the operator's enrollment rules.
type Scope struct {
	Owner            int64
	Private, Trusted bool
	CheckedAt        time.Time
}

// Runner is GitHub's record of one registration name, read at CheckedAt.
// Registered is false only when GitHub positively has no such runner. Busy means
// GitHub shows an unfinished job on it. Idle means GitHub's job records were
// reconciled and show none; an answer that cannot tell sets neither. Job names
// the attempt GitHub gave the runner, finished or not. All of this still applies
// after the registration is removed. A guest's own report is never a source.
type Runner struct {
	CheckedAt                   time.Time
	Registered, Online, Offline bool
	Busy, Idle                  bool
	Job                         *supervisor.Job
}

// Authority is the trusted local process that holds the GitHub credential. No
// guest and no controller reaches it. Its errors and answers carry no token.
// Like Meter, Fence and Run, it must be safe for concurrent use.
type Authority interface {
	Scope(ctx context.Context, owner, repo int64) (Scope, error)
	// Register creates one just-in-time runner with this name, scoped to repo,
	// with the labels the operator fixed for profile.
	Register(ctx context.Context, owner, repo int64, name, profile string) (jitConfig []byte, err error)
	Runner(ctx context.Context, owner, repo int64, name string) (Runner, error)
	// Remove deletes the registration. It returns ErrBusy if GitHub refuses
	// because a job holds it. Nothing here relies on GitHub doing so.
	Remove(ctx context.Context, owner, repo int64, name string) error
}

// Withdrawer is an Authority that can remove a registration through a call
// GitHub refuses while the runner holds a job.
type Withdrawer interface {
	// Withdraw returns nil only once GitHub confirmed that removal, now or
	// earlier, and that is recorded durably. ErrBusy means a job holds the
	// runner. Anything unclear is another error, and so is a registration that is
	// missing without such a confirmation.
	Withdraw(ctx context.Context, owner, repo int64, name string) error
}

// Exclusion is what a Fence found for one slot and runner at CheckedAt. A false
// field means not proven.
type Exclusion struct {
	Slot, Runner     string
	CheckedAt        time.Time
	ListenerExcluded bool // the listener can neither receive nor accept a job
	NoWorker         bool // no process is running a job
	Working          bool // a job worker was seen
}

// Fence is a trusted control on the host, outside every guest. A guest's own
// report is never its evidence.
type Fence interface {
	// Exclude cuts the running guest's listener off from new jobs, only while no
	// worker is active, until Restore or until the guest is gone. With a worker
	// active, or when it cannot tell, it changes nothing. It never stops a
	// process and is safe to repeat.
	Exclude(ctx context.Context, slot, runner string) (Exclusion, error)
	// Restore lifts the exclusion. It is called only when a job is positively the
	// runner's, and is safe to call when there is none.
	Restore(ctx context.Context, slot, runner string) error
}

// Sample is one measurement of the physical host. The fields it shares with
// supervisor.Observation mean the same there.
type Sample struct {
	At, Watchdog                                     time.Time
	Boot                                             string
	AvailableMiB, GrowthMiB, CPUs, SwapMiB, Pressure int
	ServiceLatency                                   time.Duration
	Autostart                                        bool
	// ResidentMiB is memory proven to be held by a slot, by unit or instance
	// name, without reclaimable cache. List every slot, with zero when it holds
	// none: a slot left out is unattributed, which stops further starts and
	// keeps a stopped guest's charge.
	ResidentMiB map[string]int
	// VMsAccounted says that every VM on the host is positively tied to a slot.
	// False unless the meter proved it.
	VMsAccounted bool
	// Unmeasured names running slots left out of ResidentMiB only because their
	// memory cannot be read, and only while VMsAccounted. It releases nothing.
	// It takes evidence of which VM is which slot's, never a count. Package
	// hostmeter sets it only on macOS with ConservativeAccounting.
	Unmeasured map[string]bool
}

// Meter reads the calibrated local probe and its independent watchdog. Its
// samples carry the sampling rules of supervisor.Host's Observe.
type Meter interface {
	Sample(ctx context.Context) (Sample, error)
}

// Slot is one fixed place for a guest. Set Unit or Instance, not both.
type Slot struct {
	Profile string
	// MemoryMiB and CPUs are the guest's own limits. The profile's charge must
	// add overhead on top of them.
	MemoryMiB, CPUs int
	Unit            string // installed systemd service
	Instance        string // Lima instance name, created and deleted per job
	// Control is the socket of this unit's control. It needs Config.Withdrawal,
	// as a removal GitHub refuses for a busy runner is the only proof that holds
	// for a start still on its way, and system units.
	Control string
}

// Config comes from a local file the operator owns.
type Config struct {
	Enabled bool
	// Withdrawal replaces the Fence with the Authority's Withdrawer. Off by
	// default. Turn it on only with every slot empty. See docs/sdk-withdrawal.md.
	Withdrawal bool
	Host       string // also prefixes runner names, so hosts cannot collide
	// Repos lists, by owner ID, the repository IDs this host may serve.
	Repos map[int64][]int64
	Slots []Slot

	// For Unit slots. CredentialDir takes each launch's registration as
	// <unit>.jit; put it on memory-backed storage.
	Systemctl     string
	UserUnits     bool
	CredentialDir string

	// For Instance slots. AutostartDirs are where launchd would hold Lima's
	// autostart entries.
	Tart          *Tart
	Limactl       string
	LimaBase      string
	AutostartDirs []string
}

// record is one occupied slot. It is written before anything is launched.
type record struct {
	Guest       string
	Owner, Repo int64
	Launched    bool // every launch step succeeded
	Removed     bool // no listener and no job, as GitHub showed
	// Excluded is written before the Fence is asked, and cleared only when the
	// listener was given back.
	Excluded bool
	// Stopping is written before a stop is asked for. It cannot be recalled, so
	// the listener is never given back afterwards.
	Stopping bool
	// Listener says whether a guest started with Config.Withdrawal was given its
	// registration. It is written as configured before the guest gets it.
	Listener string `json:",omitempty"`
	// StoppedAt is when the unit or VM was first found exited. Only a later
	// measurement can show its memory came back.
	StoppedAt time.Time
	Job       *supervisor.Job
	// Control is the socket the guest is started and released through.
	Control string `json:",omitempty"`
	// closed is the control's answer. It is not kept: after a restart the control
	// is asked again. releaseErr is why the last release failed.
	closed     bool
	releaseErr error
}

type state struct {
	Version int
	Slots   map[string]*record // by unit or instance name
}

// native is what systemd or Lima shows for one configured name.
type native struct {
	present   bool // something holds the name
	running   bool // processes or a VM may still hold memory
	healthy   bool // Lima shows the VM and both its processes up
	autostart bool // something else can start it
}

type backend interface {
	inspect(context.Context) (map[string]native, error)
	// prepare readies a fresh guest that is not yet registered.
	prepare(context.Context, Slot) error
	launch(ctx context.Context, s Slot, guest string, jitConfig []byte) error
	// stop asks for a graceful shutdown.
	stop(context.Context, Slot) error
	// discard removes what is left of a guest that no longer runs.
	discard(context.Context, Slot) error
}

// Host is safe for concurrent use. Booting and stopping run in the background,
// so the supervisor's calls return promptly.
type Host struct {
	cfg        Config
	authority  Authority
	withdrawer Withdrawer // nil unless Config.Withdrawal
	meter      Meter
	fence      Fence
	now        func() time.Time

	names    []string // slot names, then the Lima base
	slots    map[string]Slot
	backends []backend
	systemd  *systemd
	vm       backend

	ctx    context.Context
	cancel context.CancelFunc
	work   sync.WaitGroup

	mu       sync.Mutex
	path     string
	lock     *os.File
	state    state
	saved    []byte
	ops      map[string]string // background work by slot name
	failed   map[string]error  // why a slot's last background work failed
	withdraw map[string]bool   // launches that must not register or start
}

var _ supervisor.Host = (*Host)(nil)

// Init writes an empty slot record and refuses to replace one. Use it only with
// every slot empty.
func Init(path string) error {
	raw, err := json.Marshal(state{Version: stateVersion})
	if err != nil {
		return err
	}
	return atomicfile.Create(path, raw)
}

// Open takes over an initialized slot record. run executes systemctl and
// limactl; production code passes Exec.
func Open(cfg Config, path string, authority Authority, meter Meter, fence Fence, run Run) (*Host, error) {
	if authority == nil || meter == nil || run == nil || fence == nil && !cfg.Withdrawal {
		return nil, errors.New("linuxhost: authority, meter, fence and command runner required")
	}
	h := &Host{cfg: cfg, path: path, authority: authority, meter: meter, fence: fence, now: time.Now,
		slots: map[string]Slot{}, ops: map[string]string{}, failed: map[string]error{}, withdraw: map[string]bool{}}
	if cfg.Withdrawal {
		w, ok := authority.(Withdrawer)
		if !ok || fence != nil {
			return nil, errors.New("linuxhost: withdrawal needs an authority that can withdraw, and no fence")
		}
		h.withdrawer = w
	}
	if err := h.bind(run); err != nil {
		return nil, fmt.Errorf("linuxhost: %w", err)
	}
	lock, err := atomicfile.Lock(path)
	if err != nil {
		return nil, err
	}
	if err := h.load(); err != nil {
		lock.Close()
		return nil, err
	}
	h.lock = lock
	h.ctx, h.cancel = context.WithCancel(context.Background())
	return h, nil
}

// Validate is Open's check of the slot bindings. It runs and changes nothing.
func (c Config) Validate() error {
	h := &Host{cfg: c, slots: map[string]Slot{}}
	if err := h.bind(nil); err != nil {
		return fmt.Errorf("linuxhost: %w", err)
	}
	return nil
}

// bind validates the slot bindings and picks their backends.
func (h *Host) bind(run Run) error {
	if !hostName.MatchString(h.cfg.Host) || len(h.cfg.Slots) == 0 {
		return errors.New("host name and slots required")
	}
	repos := map[int64]bool{}
	for owner, ids := range h.cfg.Repos {
		for _, id := range ids {
			if owner <= 0 || id <= 0 || repos[id] {
				return errors.New("every repository needs one owner")
			}
			repos[id] = true
		}
	}
	if len(repos) == 0 {
		return errors.New("no repository is in scope")
	}
	var units, instances []string
	memory := map[string]uint64{}
	controls := map[string]bool{}
	for _, s := range h.cfg.Slots {
		name := s.Unit + s.Instance
		_, seen := h.slots[name]
		switch {
		case s.Profile == "" || s.MemoryMiB <= 0 || s.CPUs <= 0:
			return fmt.Errorf("slot %q needs a profile, memory and CPUs", name)
		case (s.Unit == "") == (s.Instance == ""):
			return fmt.Errorf("slot %q needs a unit or an instance, not both", name)
		case seen || guestName.MatchString(name):
			return fmt.Errorf("slot name %q is taken or reserved", name)
		case s.Unit != "" && !unitName.MatchString(s.Unit), s.Instance != "" && !instanceName.MatchString(s.Instance):
			return fmt.Errorf("slot name %q is invalid", name)
		case s.Control != "" && (s.Unit == "" || !h.cfg.Withdrawal || h.cfg.UserUnits ||
			!filepath.IsAbs(s.Control) || controls[filepath.Clean(s.Control)]):
			return fmt.Errorf("slot %q needs a system unit, withdrawal and an absolute control socket of its own", name)
		}
		if s.Control != "" {
			controls[filepath.Clean(s.Control)] = true
		}
		h.slots[name] = s
		h.names = append(h.names, name)
		if s.Unit != "" {
			units = append(units, s.Unit)
			memory[s.Unit] = uint64(s.MemoryMiB) << 20
		} else {
			instances = append(instances, s.Instance)
		}
	}
	if len(units) > 0 {
		if !filepath.IsAbs(h.cfg.Systemctl) || !filepath.IsAbs(h.cfg.CredentialDir) {
			return errors.New("unit slots need absolute systemctl and credential directory paths")
		}
		h.systemd = &systemd{run: run, path: h.cfg.Systemctl, user: h.cfg.UserUnits, dir: h.cfg.CredentialDir,
			units: units, memory: memory}
		h.backends = append(h.backends, h.systemd)
	}
	if t := h.cfg.Tart; t != nil {
		if h.cfg.Host != "studio" || len(units) > 0 || !h.cfg.Withdrawal || h.cfg.LimaBase != "" || !filepath.IsAbs(t.Path) || !filepath.IsAbs(t.Home) || !instanceName.MatchString(t.Base) || slices.Contains(instances, t.Base) {
			return errors.New("Tart needs Studio instance slots, withdrawal, absolute paths and its own base")
		}
		meter, ok := h.meter.(tartMeter)
		if run != nil && !ok {
			return errors.New("Tart requires VM identity checks")
		}
		h.vm = &tartBackend{cfg: *t, slots: h.cfg.Slots, run: run, meter: meter}
		h.backends = append(h.backends, h.vm)
	} else if len(instances) > 0 {
		base := h.cfg.LimaBase
		if !filepath.IsAbs(h.cfg.Limactl) || !instanceName.MatchString(base) || slices.Contains(instances, base) {
			return errors.New("instance slots need an absolute limactl path and a separate base instance")
		}
		if len(h.cfg.AutostartDirs) == 0 || slices.ContainsFunc(h.cfg.AutostartDirs, func(d string) bool { return !filepath.IsAbs(d) }) {
			return errors.New("instance slots need absolute autostart directories")
		}
		h.vm = &lima{run: run, path: h.cfg.Limactl, base: base, instances: instances, autostart: h.cfg.AutostartDirs}
		h.backends = append(h.backends, h.vm)
		h.names = append(h.names, base)
	}
	return nil
}

func (h *Host) backend(s Slot) backend {
	if s.Unit != "" {
		return h.systemd
	}
	return h.vm
}

func (h *Host) load() error {
	raw, err := os.ReadFile(h.path)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&h.state); err != nil {
		return fmt.Errorf("linuxhost: slot record %s: %w", h.path, err)
	}
	if h.state.Version != stateVersion {
		return fmt.Errorf("linuxhost: slot record %s: unsupported version %d", h.path, h.state.Version)
	}
	if h.state.Slots == nil {
		h.state.Slots = map[string]*record{}
	}
	for name, rec := range h.state.Slots {
		slot, ok := h.slots[name]
		if !ok || rec == nil {
			return fmt.Errorf("linuxhost: slot %s holds a guest but is no longer configured", name)
		}
		// Its start may still be on the way there, and only that control seals it.
		if rec.Control != slot.Control {
			return fmt.Errorf("linuxhost: slot %s holds a guest of another control setting; drain the host first", name)
		}
		// Such a record does not say whether its guest can listen.
		if h.cfg.Withdrawal && (rec.Listener == "" || rec.Excluded) {
			return fmt.Errorf("linuxhost: slot %s holds a guest started without withdrawal; drain the host first", name)
		}
	}
	return nil
}

func (h *Host) save() error {
	raw, err := json.Marshal(h.state)
	if err != nil || bytes.Equal(raw, h.saved) {
		return err
	}
	if err := atomicfile.Write(h.path, raw); err != nil {
		return err
	}
	h.saved = raw
	return nil
}

// Close cancels background commands and releases the slot record. It stops no
// guest.
func (h *Host) Close() error {
	h.mu.Lock()
	lock := h.lock
	h.lock = nil
	h.mu.Unlock()
	if lock == nil {
		return os.ErrClosed
	}
	h.cancel()
	h.work.Wait()
	return lock.Close()
}

func (h *Host) sample(ctx context.Context) (Sample, error) {
	s, err := h.meter.Sample(ctx)
	if err == nil && (s.At.IsZero() || s.Boot == "" || min(s.AvailableMiB, s.GrowthMiB, s.CPUs, s.SwapMiB, s.Pressure) < 0) {
		err = errors.New("linuxhost: invalid measurement")
	}
	return s, err
}

func (h *Host) inspect(ctx context.Context) (map[string]native, error) {
	all := map[string]native{}
	for _, b := range h.backends {
		found, err := b.inspect(ctx)
		if err != nil {
			return nil, err
		}
		maps.Copy(all, found)
	}
	return all, nil
}

func current(now, at time.Time) bool {
	age := now.Sub(at)
	return !at.IsZero() && age >= -supervisor.ClockSkew && age < fresh
}

// Verify requires the repository in local configuration and a current answer
// from GitHub that it is still the owner's, private and trusted.
func (h *Host) Verify(ctx context.Context, owner, repo int64) error {
	if !slices.Contains(h.cfg.Repos[owner], repo) {
		return fmt.Errorf("linuxhost: repository %d is outside owner %d's local scope", repo, owner)
	}
	s, err := h.authority.Scope(ctx, owner, repo)
	switch {
	case err != nil:
		return fmt.Errorf("linuxhost: scope of repository %d: %w", repo, err)
	case s.Owner != owner || !s.Private || !s.Trusted:
		return fmt.Errorf("linuxhost: repository %d is not owner %d's private trusted repository", repo, owner)
	case !current(h.now(), s.CheckedAt):
		return fmt.Errorf("linuxhost: scope of repository %d is stale", repo)
	}
	return nil
}

// gate is checked before a slot is taken and again right before registration.
func (h *Host) gate(ctx context.Context, owner, repo int64) (map[string]native, error) {
	s, err := h.sample(ctx)
	switch {
	case err != nil:
		return nil, err
	case !current(h.now(), s.At):
		return nil, errors.New("linuxhost: measurement is stale")
	case !current(h.now(), s.Watchdog):
		return nil, errors.New("linuxhost: watchdog is missing or stale")
	case h.cfg.Tart != nil && (!s.VMsAccounted || s.Pressure != 0):
		return nil, errors.New("linuxhost: Studio pressure or incomplete VM inventory")
	case s.Autostart:
		return nil, errors.New("linuxhost: something else can start guests")
	}
	found, err := h.inspect(ctx)
	if err != nil {
		return nil, err
	}
	for name, n := range found {
		if n.autostart {
			return nil, fmt.Errorf("linuxhost: %s has a competing autostart", name)
		}
	}
	return found, h.Verify(ctx, owner, repo)
}

// Observe lists every occupied slot, and anything running under a configured
// name that no record explains.
func (h *Host) Observe(ctx context.Context) (supervisor.Observation, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var o supervisor.Observation
	if h.lock == nil {
		return o, os.ErrClosed
	}
	s, err := h.sample(ctx)
	if err != nil {
		return o, err
	}
	found, err := h.inspect(ctx)
	if err != nil {
		return o, err
	}
	o = supervisor.Observation{At: s.At, Boot: s.Boot, AvailableMiB: s.AvailableMiB, GrowthMiB: s.GrowthMiB, CPUs: s.CPUs,
		SwapMiB: s.SwapMiB, Pressure: s.Pressure, ServiceLatency: s.ServiceLatency, Watchdog: s.Watchdog,
		Autostart: s.Autostart, Complete: true, VMsAccounted: s.VMsAccounted}
	// A disabled host lends no CPUs, so unused listeners are withdrawn too.
	if !h.cfg.Enabled {
		o.CPUs = 0
	}
	// Each occupied slot gets an equal part of what is left, so one slot's slow
	// answer spends neither the sample's life nor another slot's read.
	oldest := s.At
	if s.Watchdog.Before(oldest) && current(h.now(), s.Watchdog) {
		oldest = s.Watchdog
	}
	left := observed - max(0, h.now().Sub(oldest))
	// The caller still has to act on this before its own deadline.
	if deadline, ok := ctx.Deadline(); ok {
		left = min(left, time.Until(deadline)/2)
	}
	each := left / time.Duration(max(1, len(h.state.Slots)))
	for _, name := range h.names {
		n := found[name]
		o.Autostart = o.Autostart || n.autostart
		// The sample may predate a VM that runs now.
		o.VMsAccounted = o.VMsAccounted && (!n.running || s.Unmeasured[name])
		switch rec := h.state.Slots[name]; {
		case rec != nil:
			o.Guests = append(o.Guests, h.guest(ctx, each, name, rec, n, s))
		case n.present:
			o.Guests = append(o.Guests, supervisor.GuestState{Name: name, ResidentMiB: -1})
		}
	}
	return o, h.save()
}

func (h *Host) runnerName(rec *record) string { return h.cfg.Host + "-" + rec.Guest }

// runner asks GitHub about a slot's registration and keeps the job it names.
func (h *Host) runner(ctx context.Context, rec *record) (Runner, error) {
	r, err := h.authority.Runner(ctx, rec.Owner, rec.Repo, h.runnerName(rec))
	switch {
	case err != nil:
		return Runner{}, err
	case !current(h.now(), r.CheckedAt):
		return Runner{}, errors.New("linuxhost: GitHub's answer is undated or stale")
	case r.Busy && r.Idle:
		return Runner{}, errors.New("linuxhost: GitHub's answer is contradictory")
	}
	if j := r.Job; j != nil && j.Repo > 0 && j.Run > 0 && j.ID > 0 && j.Attempt > 0 {
		job := *j
		rec.Job = &job
	}
	return r, nil
}

func (h *Host) guest(ctx context.Context, limit time.Duration, name string, rec *record, n native, s Sample) supervisor.GuestState {
	g := supervisor.GuestState{Name: rec.Guest, ResidentMiB: -1}
	resident, measured := s.ResidentMiB[name]
	if measured {
		g.ResidentMiB = resident
	}
	if n.running {
		rec.StoppedAt = time.Time{}
	}
	// Without GitHub's answer the guest stays listed and neither ready nor busy.
	read, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	r, _ := h.runner(read, rec)
	// The supervisor stops calling Withdraw once it sees the job, so an excluded
	// listener is given back here too.
	if r.Busy && n.running {
		if err := h.restore(ctx, name, rec); err != nil {
			slog.Warn("linuxhost: accepted job waits for its listener", "slot", name, "error", err)
		}
	}
	g.Job = rec.Job
	starting := h.ops[name] == launching
	// Only the unit or VM exiting, or a proven withdrawal, ends a guest. A
	// registration that disappears does not. A named job that finished while the
	// listener was excluded asks for that withdrawal.
	ended := !rec.Launched || !n.running || rec.Removed || rec.Excluded && r.Idle && rec.Job != nil
	g.Done = !r.Busy && !starting && ended
	g.Ready = !g.Done && rec.Launched && n.running && r.Registered && r.Online
	// A reading, however wrong, is not a missing one. A failed stop leaves
	// Stopping set.
	g.Unmeasured = !measured && s.VMsAccounted && s.Unmeasured[name] && g.Ready && n.healthy &&
		!starting && !rec.Removed && !rec.Excluded && !rec.Stopping
	return g
}

// Start takes a free slot of the guest's profile. The launch itself continues
// in the background and shows in Observe.
func (h *Host) Start(ctx context.Context, g supervisor.Guest) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.lock == nil:
		return os.ErrClosed
	case !h.cfg.Enabled:
		return ErrDisabled
	case !guestName.MatchString(g.Name) || g.MacOS:
		return fmt.Errorf("linuxhost: %q is not a Linux guest", g.Name)
	case h.find(g.Name) != "":
		return fmt.Errorf("linuxhost: guest %s already has a slot", g.Name)
	}
	found, err := h.gate(ctx, g.Owner, g.Want.Repo)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(h.cfg.Slots, func(s Slot) bool {
		name := s.Unit + s.Instance
		return s.Profile == g.Profile && h.state.Slots[name] == nil && h.ops[name] == "" && !found[name].present &&
			g.RAMMiB > s.MemoryMiB && g.CPUs >= s.CPUs && (s.Control == "" || controllable(g.Name))
	})
	if i < 0 {
		return fmt.Errorf("linuxhost: no free slot for profile %s within a charge of %d MiB and %d CPUs", g.Profile, g.RAMMiB, g.CPUs)
	}
	slot := h.cfg.Slots[i]
	name := slot.Unit + slot.Instance
	rec := &record{Guest: g.Name, Owner: g.Owner, Repo: g.Want.Repo, Control: slot.Control}
	if h.withdrawer != nil {
		rec.Listener = unconfigured
	}
	h.state.Slots[name] = rec
	if err := h.save(); err != nil {
		delete(h.state.Slots, name)
		return err
	}
	delete(h.withdraw, name)
	runner, profile := h.runnerName(rec), g.Profile
	h.background(name, launching, func(ctx context.Context) error {
		return h.launch(ctx, slot, g.Name, g.Owner, g.Want.Repo, runner, profile)
	})
	return nil
}

func (h *Host) launch(ctx context.Context, s Slot, guest string, owner, repo int64, runner, profile string) error {
	b, name := h.backend(s), s.Unit+s.Instance
	unwanted := func() error {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.withdraw[name] {
			return errors.New("withdrawn during launch")
		}
		return nil
	}
	if err := unwanted(); err != nil {
		return err
	}
	if err := b.prepare(ctx, s); err != nil {
		return err
	}
	// Booting takes a while, so scope and the watchdog are checked again.
	if _, err := h.gate(ctx, owner, repo); err != nil {
		return err
	}
	if err := unwanted(); err != nil {
		return err
	}
	jit, err := h.authority.Register(ctx, owner, repo, runner, profile)
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	defer clear(jit)
	if len(jit) == 0 {
		return errors.New("register: empty configuration")
	}
	if err := unwanted(); err != nil {
		return err
	}
	if h.withdrawer != nil {
		if err := h.configure(name); err != nil {
			return err
		}
	}
	return b.launch(ctx, s, guest, jit)
}

// configure records, before the guest gets its registration, that it may listen
// from here on.
func (h *Host) configure(name string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	rec := h.state.Slots[name]
	rec.Listener = configured
	if err := h.save(); err != nil {
		rec.Listener = unconfigured
		return err
	}
	return nil
}

// background runs one slot operation without blocking the supervisor. The
// caller holds h.mu.
func (h *Host) background(name, op string, work func(context.Context) error) {
	h.ops[name] = op
	delete(h.failed, name)
	h.work.Go(func() {
		ctx, cancel := context.WithTimeout(h.ctx, opTimeout)
		defer cancel()
		err := work(ctx)
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.ops, name)
		if rec := h.state.Slots[name]; err == nil && op == launching && rec != nil {
			rec.Launched = true
			err = h.save()
		}
		if err != nil {
			h.failed[name] = err
			slog.Warn("linuxhost: slot operation failed", "slot", name, "operation", op, "error", err)
		}
	})
}

// find returns the slot that records guest, or "".
func (h *Host) find(guest string) string {
	for name, rec := range h.state.Slots {
		if rec.Guest == guest {
			return name
		}
	}
	return ""
}

// unexplained reports an error if a guest without a record could be the one
// asked about.
func (h *Host) unexplained(ctx context.Context, guest string) error {
	found, err := h.inspect(ctx)
	if err != nil {
		return err
	}
	for _, name := range h.names {
		if h.state.Slots[name] == nil && found[name].present {
			return fmt.Errorf("linuxhost: cannot rule out that %s is guest %s", name, guest)
		}
	}
	return nil
}

// prove reports whether a slot can end without losing a job. busy means GitHub
// shows one. An error means something is not proven.
func (h *Host) prove(ctx context.Context, name string, rec *record, running bool) (busy bool, err error) {
	runner := h.runnerName(rec)
	// read returns an answer no older than notBefore that positively shows
	// either a job or none.
	var notBefore time.Time
	read := func() (Runner, error) {
		r, err := h.runner(ctx, rec)
		switch {
		case err != nil:
			return r, err
		case r.CheckedAt.Before(notBefore):
			return r, errors.New("linuxhost: GitHub was not read after the listener was withdrawn")
		case !r.Busy && !r.Idle:
			return r, fmt.Errorf("linuxhost: GitHub has not reconciled the jobs of %s", runner)
		}
		return r, nil
	}
	r, err := read()
	if err != nil || r.Busy {
		return r.Busy, err
	}
	// Only a registration that never reached the guest can be withdrawn
	// on Studio. A configured listener may already have an assignment.
	unused := rec.Listener == unconfigured && !rec.Launched && r.Registered && r.Offline && !r.Online && rec.Job == nil && h.withdrawer != nil
	if h.cfg.Tart != nil && !unused {
		// GitHub can assign a job after the idle read. Let the one-job
		// Studio listener finish without using a removal call as a fence.
		if r.Registered || running && rec.Listener != unconfigured {
			return false, fmt.Errorf("linuxhost: waiting for Studio runner %s to exit and deregister: %w", runner, supervisor.ErrPending)
		}
		return false, nil
	}
	remove := h.authority.Remove
	switch {
	case h.withdrawer == nil:
		// An exited unit or VM has no listener or worker. A running one needs proof.
		if running {
			excluded := rec.Excluded
			rec.Excluded = true
			if err := h.save(); err != nil {
				rec.Excluded = excluded
				return false, err
			}
			x, err := h.fence.Exclude(ctx, name, runner)
			ours := x.Slot == name && x.Runner == runner && current(h.now(), x.CheckedAt)
			switch {
			case err != nil:
				return false, fmt.Errorf("linuxhost: exclude %s: %w", runner, err)
			case ours && x.Working:
				return true, nil
			case !ours || !x.ListenerExcluded || !x.NoWorker:
				return false, fmt.Errorf("linuxhost: no current proof that %s is excluded and has no worker", runner)
			}
			notBefore = x.CheckedAt
			if r, err = read(); err != nil || r.Busy {
				return r.Busy, err
			}
		}
		if !r.Registered {
			return false, nil
		}
	case !r.Registered && (!running || rec.Listener == unconfigured || rec.Removed):
		// Nothing can listen: the guest exited, never got a registration, or was
		// already withdrawn.
		return false, nil
	default:
		// A registration missing from a running guest proves nothing, so Withdraw
		// is asked and fails unless it confirmed the removal itself.
		remove = h.withdrawer.Withdraw
	}
	if err := remove(ctx, rec.Owner, rec.Repo, runner); err != nil {
		if errors.Is(err, ErrBusy) {
			return true, nil
		}
		return false, err
	}
	if h.withdrawer != nil {
		notBefore = h.now()
	}
	if r, err = read(); err != nil || r.Busy {
		return r.Busy, err
	}
	if r.Registered {
		return false, fmt.Errorf("linuxhost: %s is still registered after removal", runner)
	}
	return false, nil
}

// restore gives an excluded listener back. After a stop was asked for it does
// not: the guest could accept the job and then be stopped under it.
func (h *Host) restore(ctx context.Context, name string, rec *record) error {
	if !rec.Excluded {
		return nil
	}
	if rec.Stopping {
		return fmt.Errorf("linuxhost: %s shows a job after its stop was asked for; the operator must check it", h.runnerName(rec))
	}
	if err := h.fence.Restore(ctx, name, h.runnerName(rec)); err != nil {
		return fmt.Errorf("linuxhost: restore the listener of %s: %w", h.runnerName(rec), err)
	}
	rec.Excluded = false
	return nil
}

// settle is prove, and gives a running guest its listener back when a job is
// positively its own. Anything merely unknown leaves the listener excluded, so
// a draining guest takes no new work.
func (h *Host) settle(ctx context.Context, name string, rec *record, running bool) (bool, error) {
	busy, err := h.prove(ctx, name, rec, running)
	if busy && running {
		err = errors.Join(err, h.restore(ctx, name, rec))
	}
	return busy, err
}

// Withdraw removes a guest's listener and registration once that is proven safe.
// A job that got there first is reported and kept.
func (h *Host) Withdraw(ctx context.Context, guest string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lock == nil {
		return false, os.ErrClosed
	}
	name := h.find(guest)
	if name == "" {
		return false, h.unexplained(ctx, guest)
	}
	rec := h.state.Slots[name]
	if h.ops[name] == launching {
		h.withdraw[name] = true
		return false, fmt.Errorf("linuxhost: guest %s is still launching: %w", guest, supervisor.ErrPending)
	}
	found, err := h.inspect(ctx)
	if err != nil {
		return false, err
	}
	busy, err := h.settle(ctx, name, rec, found[name].running)
	if err != nil {
		return busy, err
	}
	if busy {
		return true, h.save()
	}
	removed := rec.Removed
	rec.Removed = true
	if err := h.save(); err != nil {
		rec.Removed = removed
		return false, err
	}
	return false, nil
}

// Destroy stops a withdrawn guest and deletes what is left of it. It returns
// nil only once the slot is empty and its memory is back. Until then the error
// wraps supervisor.ErrPending while a shutdown is simply under way. A slot with
// a control is released through it first, whether or not its unit runs.
func (h *Host) Destroy(ctx context.Context, guest string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lock == nil {
		return os.ErrClosed
	}
	name := h.find(guest)
	if name == "" {
		return h.unexplained(ctx, guest)
	}
	rec, slot := h.state.Slots[name], h.slots[name]
	pending := func(what string) error {
		return fmt.Errorf("linuxhost: guest %s %s: %w", guest, what, supervisor.ErrPending)
	}
	switch {
	case !rec.Removed:
		return fmt.Errorf("linuxhost: guest %s is not proven withdrawn", guest)
	case h.ops[name] != "":
		return pending("is still busy with its " + h.ops[name])
	}
	b := h.backend(slot)
	found, err := h.inspect(ctx)
	if err != nil {
		return err
	}
	running := found[name].running
	// The proof is taken again, whether or not the guest still runs: GitHub may
	// name a job late, and a restart forgets nothing it can rely on.
	busy, err := h.settle(ctx, name, rec, running)
	if err != nil {
		return err
	}
	if busy {
		return errors.Join(fmt.Errorf("linuxhost: guest %s has a job", guest), h.save())
	}
	if slot.Control != "" && !rec.closed {
		last := rec.releaseErr
		h.background(name, releasing, func(ctx context.Context) error {
			closed, err := release(ctx, slot.Control, guest)
			h.mu.Lock()
			defer h.mu.Unlock()
			rec.releaseErr = err
			if closed {
				// Only a measurement taken from here on shows the slot's memory.
				rec.closed, rec.StoppedAt = true, time.Time{}
			}
			return err
		})
		if last != nil {
			return fmt.Errorf("linuxhost: guest %s is not released: %w", guest, last)
		}
		return pending("awaits its control's release")
	}
	if running {
		if slot.Control != "" {
			rec.closed = false
			return fmt.Errorf("linuxhost: guest %s runs after its control closed it; the operator must check it", guest)
		}
		rec.StoppedAt, rec.Stopping = time.Time{}, true
		if err := h.save(); err != nil {
			return err
		}
		last := h.failed[name]
		h.background(name, stopping, func(ctx context.Context) error { return b.stop(ctx, slot) })
		if last != nil {
			return fmt.Errorf("linuxhost: guest %s is not shut down: %w", guest, last)
		}
		return pending("is shutting down")
	}
	if rec.StoppedAt.IsZero() {
		rec.StoppedAt = h.now()
		if err := h.save(); err != nil {
			rec.StoppedAt = time.Time{}
			return err
		}
		return pending("has exited and awaits a memory measurement")
	}
	sample, err := h.sample(ctx)
	if err != nil {
		return err
	}
	held, measured := sample.ResidentMiB[name]
	switch {
	case !current(h.now(), sample.At):
		return fmt.Errorf("linuxhost: the measurement for guest %s is stale", guest)
	case !sample.At.After(rec.StoppedAt):
		return pending("awaits a measurement taken after it exited")
	case !measured || held < 0:
		return fmt.Errorf("linuxhost: the measurement does not report %s, so guest %s may still hold memory", name, guest)
	case held != 0:
		return pending(fmt.Sprintf("still holds %d MiB", held))
	}
	if err := b.discard(ctx, slot); err != nil {
		return err
	}
	delete(h.state.Slots, name)
	if err := h.save(); err != nil {
		h.state.Slots[name] = rec
		return err
	}
	return nil
}
