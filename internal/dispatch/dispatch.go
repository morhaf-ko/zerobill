// Package dispatch offers verified queued attempts to the Studio and Casa
// supervisors through signed leases, one host per attempt.
//
// An offer is written to disk before any lease names it. It stays with its host,
// through failed deliveries, outages and restarts, until that host reports that
// it accepted a later lease and that no guest of its own holds the attempt. The
// host then refuses every lease that named it. The controller's clock cannot
// show this, so a host that cannot be read, or that refuses new leases, keeps
// its offers. An owner with offers must stay configured until they are released,
// since only its key can sign the lease that releases them.
//
// A host therefore gets a new offer only from an owner whose lease from the
// previous Tick its status shows as accepted, only for a repository it lists for
// that owner, and only while its clock is within supervisor.ClockSkew of the
// controller's. After a start, a restart or a missed lease, that costs one Tick.
//
// New offers wait until each host has shown that it can run the shared label
// with every slot full. A host that showed it may then go unreadable while the
// other keeps taking work. Every lease also carries the label's memory
// requirement, so a host that shrank after its status was read refuses it.
//
// A Link must authenticate each host and fetch its status afresh; package
// control does so over mutual TLS. Package controller, run only by the opt-in
// controller command, uses both. Demand must already be verified against GitHub,
// including the infrastructure jobs that hold Casa slots outside this package.
package dispatch

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
	"github.com/morhaf-ko/zerobill/internal/policy"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// The two hosts and their fixed bounds. Casa runs two containers under one
// 5 GiB ceiling, so a shared job can be promised at most half of it.
const (
	Studio = "studio"
	Casa   = "casa"

	studioSlots = 3
	casaSlots   = 2
	casaMiB     = 5120
	// MaxSharedMiB is the most a job on the shared label may require.
	MaxSharedMiB = casaMiB / casaSlots

	// patience is how long a host may hold an attempt without a listener for it
	// before another host gets a turn.
	patience     = time.Minute
	stateVersion = 1
)

var hosts = []string{Studio, Casa}

// Owner is one account's signing key and verified repository IDs.
type Owner struct {
	Key   ed25519.PrivateKey
	Repos []int64
	// Infrastructure marks an owner whose demand counts Casa infrastructure
	// jobs. In two-host mode at least one must, and Casa gets nothing new while
	// that count is unknown.
	Infrastructure bool
}

type Config struct {
	Writer string // keep it across restarts
	Owners map[int64]Owner
	// Needs enrolls profiles on the shared label: the memory in MiB that a job
	// of each needs. Any listener there can take any of those jobs, so every
	// profile on every host must guarantee the largest.
	Needs map[string]int
	// CasaOnly serves one repository on a label only Casa answers to, and never
	// asks for Studio. Nobody counts infrastructure jobs, so the operator must
	// keep them off that host. Its state file is not interchangeable with one
	// for both hosts.
	CasaOnly   bool
	StudioOnly bool
}

// hosts are those that can serve the label, so the ones that must prove its
// guarantee.
func (cfg Config) hosts() []string {
	if cfg.CasaOnly {
		return []string{Casa}
	}
	if cfg.StudioOnly {
		return []string{Studio}
	}
	return hosts
}

// Link reaches the supervisors. A Send error means nobody knows whether the
// lease arrived.
type Link interface {
	Status(ctx context.Context, host string) (supervisor.Status, error)
	Send(ctx context.Context, host string, raw, sig []byte) error
}

// Demand is one owner's verified view of its queue. An owner without one gets no
// lease, so its unused listeners expire. Once an offer of its own has, the host
// gets a lease that keeps none, which lets it confirm the attempt is free.
type Demand struct {
	Jobs           []supervisor.Job // queued and unassigned, oldest first
	Infrastructure int              // queued and running Casa infrastructure jobs
	// Withheld repositories get no listener, and lose any unused one.
	Withheld []int64
}

type Report struct {
	Offers map[string]string // attempt to the host that holds it
	Alerts []string
}

func (r *Report) alert(format string, args ...any) {
	r.Alerts = append(r.Alerts, fmt.Sprintf(format, args...))
}

type offer struct {
	Owner int64
	Job   supervisor.Job
	Host  string
	Since time.Time // last time it was new or had a listener
	// The newest lease that named the attempt.
	Seq     uint64
	Expires time.Time
}

// lapsed reports that by this clock the newest lease naming the attempt has run
// out, or that the clock has been set back since. It is never proof that the
// host, which has its own clock, is done with the lease.
func (o *offer) lapsed(now time.Time) bool {
	return now.After(o.Expires.Add(supervisor.ClockSkew)) || o.Expires.Sub(now) > supervisor.MaxLease+supervisor.ClockSkew
}

type state struct {
	Version   int
	Seq       uint64 // over every lease to every host
	Offers    map[string]*offer
	Passed    map[string]string // host that last gave a queued attempt up
	LastOwner int64
	Frozen    bool
	// Single-host flags are fixed at init. Omit them in two-host mode so
	// earlier releases still read that file and refuse this one.
	CasaOnly   bool `json:",omitempty"`
	StudioOnly bool `json:",omitempty"`
}

// Dispatcher is the only writer of leases for its owners. Its methods are safe
// for concurrent use and take the caller's clock.
type Dispatcher struct {
	mu    sync.Mutex
	cfg   Config
	link  Link
	path  string
	lock  *os.File
	state state
	// From the last Tick.
	guests, unreachable int
	// proven records whether the last status read from a host showed the shared
	// guarantee. It is never saved: what it was checked against changes only
	// with a restart.
	proven map[string]bool
	// sent holds the sequence number of each lease the previous Tick sent. It is
	// never saved, so a restarted controller waits to see a lease accepted.
	sent map[lease]uint64
}

// lease addresses one owner's lease to one boot of one host.
type lease struct {
	host, boot string
	owner      int64
}

// Init writes an empty state file and refuses to replace one. Use it only while
// no host holds a lease or guest from an earlier state. A host keeps the last
// sequence number it accepted until it reboots, so reboot every host that had a
// lease from an earlier state, or every Tick refuses the new one.
func Init(path string) error { return create(path, state{}) }

// InitCasaOnly is Init for a Config with CasaOnly.
func InitCasaOnly(path string) error { return create(path, state{CasaOnly: true}) }

// InitStudioOnly creates state for a Studio-only pool.
func InitStudioOnly(path string) error { return create(path, state{StudioOnly: true}) }

func create(path string, initial state) error {
	initial.Version = stateVersion
	raw, err := json.Marshal(initial)
	if err != nil {
		return err
	}
	return atomicfile.Create(path, raw)
}

// Validate checks what Open requires of a config. It reads and writes nothing.
func (cfg Config) Validate() error {
	if cfg.Writer == "" || len(cfg.Owners) == 0 || len(cfg.Needs) == 0 {
		return errors.New("dispatch: writer, owners and enrolled profiles required")
	}
	for profile, need := range cfg.Needs {
		if need <= 0 {
			return fmt.Errorf("dispatch: profile %s cannot share the label: requires positive job memory", profile)
		}
		if !cfg.StudioOnly && need > MaxSharedMiB {
			return fmt.Errorf("dispatch: profile %s cannot share the label: Casa guarantees at most %d MiB with both slots full", profile, MaxSharedMiB)
		}
	}
	keys, repos, infrastructure := map[string]bool{}, map[int64]bool{}, false
	for id, o := range cfg.Owners {
		infrastructure = infrastructure || o.Infrastructure
		if id <= 0 || len(o.Key) != ed25519.PrivateKeySize || keys[string(o.Key)] {
			return errors.New("dispatch: every owner needs an ID and its own key")
		}
		keys[string(o.Key)] = true
		for _, repo := range o.Repos {
			if repo <= 0 || repos[repo] {
				return errors.New("dispatch: every repository belongs to one owner")
			}
			repos[repo] = true
		}
	}
	if cfg.StudioOnly {
		if cfg.CasaOnly || infrastructure {
			return errors.New("dispatch: studio_only requires casa_only off and no infrastructure_label")
		}
		return nil
	}
	if cfg.CasaOnly {
		if len(cfg.Owners) != 1 || len(repos) != 1 || infrastructure {
			return errors.New("dispatch: casa_only takes one owner with one repository and no infrastructure_label")
		}
		return nil
	}
	if !infrastructure {
		return errors.New("dispatch: one owner must report Casa infrastructure demand")
	}
	return nil
}

// Open takes over an initialized state file. It refuses one that holds offers
// of an owner missing from cfg.
func Open(cfg Config, path string, link Link) (*Dispatcher, error) {
	if link == nil {
		return nil, errors.New("dispatch: link required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	lock, err := atomicfile.Lock(path)
	if err != nil {
		return nil, err
	}
	d := &Dispatcher{cfg: cfg, link: link, path: path, lock: lock, unreachable: len(cfg.hosts()), proven: map[string]bool{}}
	if err := d.load(); err != nil {
		lock.Close()
		return nil, err
	}
	return d, nil
}

func (d *Dispatcher) load() error {
	f, err := os.Open(d.path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d.state); err != nil {
		return fmt.Errorf("dispatch state %s: %w", d.path, err)
	}
	if d.state.Version != stateVersion {
		return fmt.Errorf("dispatch state %s: unsupported version %d", d.path, d.state.Version)
	}
	if d.state.StudioOnly != d.cfg.StudioOnly {
		return fmt.Errorf("dispatch state %s: studio_only mismatch; freeze and drain the old pool and initialize separate state", d.path)
	}
	if d.state.CasaOnly != d.cfg.CasaOnly {
		return fmt.Errorf("dispatch state %s: written with casa_only %t, not %t; freeze and drain under the old setting, then give the new one its own state", d.path, d.state.CasaOnly, d.cfg.CasaOnly)
	}
	if d.state.Offers == nil {
		d.state.Offers = map[string]*offer{}
	}
	if d.state.Passed == nil {
		d.state.Passed = map[string]string{}
	}
	for _, key := range slices.Sorted(maps.Keys(d.state.Offers)) {
		o := d.state.Offers[key]
		if o == nil || !slices.Contains(d.cfg.hosts(), o.Host) {
			return fmt.Errorf("dispatch state %s: attempt %s is not offered to a known host", d.path, key)
		}
		if _, ok := d.cfg.Owners[o.Owner]; !ok {
			return fmt.Errorf("dispatch: attempt %s is still offered but owner %d is not configured; restore it, then freeze and drain first", key, o.Owner)
		}
	}
	return nil
}

func (d *Dispatcher) save() error {
	raw, err := json.Marshal(d.state)
	if err != nil {
		return err
	}
	return atomicfile.Write(d.path, raw)
}

// Close releases the state file. Outstanding leases expire on their own.
func (d *Dispatcher) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lock == nil {
		return os.ErrClosed
	}
	lock := d.lock
	d.lock = nil
	return lock.Close()
}

// Freeze is the drain step of a rollback, for after queued jobs on the shared
// label have cleared: no new offers, no listeners for queued work, running jobs
// finish. It survives restarts. Outstanding reports when it is done.
func (d *Dispatcher) Freeze(on bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lock == nil {
		return os.ErrClosed
	}
	before := d.state.Frozen
	d.state.Frozen = on
	err := d.save()
	// An unsaved freeze still applies; an unsaved thaw must not.
	if err != nil && !on {
		d.state.Frozen = before
	}
	return err
}

// Outstanding counts offers and guests still held, those outside a host's ledger
// included, and hosts the last Tick could not read or that could not account for
// their guests. Previous supervision may return only when both are zero.
func (d *Dispatcher) Outstanding() (held, uncertain int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.state.Offers) + d.guests, d.unreachable
}

type queuedJob struct {
	owner int64
	job   supervisor.Job
}

// capacity is one host's room in one Tick.
type capacity struct {
	free    int
	limit   map[int64]int   // lease limit per owner
	present map[string]bool // attempts a guest holds
	covered map[string]bool // present attempts whose guest keeps its slot
}

// Tick reads its hosts, releases what they prove free, offers what fits and
// sends each owner's leases. The error reports state that could not be saved or
// trusted, after which nothing is sent. now is the current time, read right
// before the call: hosts' clocks are compared with it.
func (d *Dispatcher) Tick(ctx context.Context, now time.Time, demand map[int64]Demand) (Report, error) {
	began := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lock == nil {
		return Report{}, os.ErrClosed
	}
	var r Report
	status, skewed, err := d.observe(ctx, now, began, &r)
	if err != nil {
		return r, err
	}
	queued, order := d.queued(demand, &r)
	d.unlisted(status, queued, order, &r)
	accepted := d.accepted(status, &r)
	d.sent = nil // only leases this Tick sends count at the next one
	// Blocked, no host gets new work or keeps an unused listener.
	blocked := d.unsafe(status, &r) || d.state.Frozen

	infra, infraKnown := 0, true
	for id, o := range d.cfg.Owners {
		if !o.Infrastructure {
			continue
		}
		v, ok := demand[id]
		infraKnown = infraKnown && ok && v.Infrastructure >= 0
		infra += max(0, v.Infrastructure)
	}
	// held attempts have a guest somewhere; taken ones were already given one.
	rooms, held, taken := map[string]*capacity{}, map[string]bool{}, map[string]bool{}
	for host, st := range status {
		reserved := 0
		if host == Casa {
			reserved = infra
			// Only a complete count may be given to the outside runner.
			if infraKnown && besideInfrastructure(st) {
				reserved = max(0, infra-1)
			}
		}
		rooms[host] = room(host, st, reserved, blocked)
		if host == Casa && !infraKnown {
			rooms[host].free = 0
			r.alert("infrastructure demand is unknown, so nothing new goes to %s", Casa)
		}
		for key := range rooms[host].present {
			held[key] = true
		}
		for _, key := range st.Served {
			held[key], taken[key] = true, true
		}
		for _, g := range st.Guests {
			if g.Running != "" {
				taken[g.Running] = true
			}
		}
	}

	named := d.settle(now, status, queued, blocked, taken, rooms, &r)

	maps.DeleteFunc(d.state.Passed, func(key, _ string) bool {
		_, ok := queued[key]
		return !ok
	})

	if !blocked && !d.unproven(&r) {
		takes := func(host string, q queuedJob) bool {
			return !skewed[host] && accepted[lease{host, status[host].Boot, q.owner}] && lists(status[host], q.owner, q.job.Repo)
		}
		d.offer(now, queued, order, held, rooms, named, takes)
	}

	type message struct {
		host     string
		raw, sig []byte
	}
	var out []message
	sent := map[lease]uint64{}
	for _, host := range d.cfg.hosts() {
		st, ok := status[host]
		if !ok || st.Boot == "" {
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(d.cfg.Owners)) {
			view, ok := demand[id]
			limit := rooms[host].limit[id]
			if !ok {
				if !d.awaits(id, host, now) {
					continue
				}
				limit = 0
			}
			d.state.Seq++
			l := supervisor.Lease{Owner: id, Host: host, Boot: st.Boot, Writer: d.cfg.Writer, Seq: d.state.Seq,
				Expires: now.Add(supervisor.MaxLease), Limit: limit, JobMemoryMiB: d.largest(), Withheld: view.Withheld}
			for _, key := range order {
				if o := d.state.Offers[key]; named[key] && o.Host == host && o.Owner == id {
					l.Jobs = append(l.Jobs, o.Job)
					o.Seq, o.Expires = l.Seq, l.Expires
				}
			}
			raw, sig, err := supervisor.SignLease(d.cfg.Owners[id].Key, l)
			if err != nil {
				return r, err
			}
			out = append(out, message{host, raw, sig})
			sent[lease{host, st.Boot, id}] = l.Seq
		}
	}
	if err := d.save(); err != nil {
		return r, fmt.Errorf("dispatch: nothing sent: %w", err)
	}
	d.sent = sent
	for _, m := range out {
		if err := d.link.Send(ctx, m.host, m.raw, m.sig); err != nil {
			r.alert("lease to %s unconfirmed: %v", m.host, err)
		}
	}
	r.Offers = map[string]string{}
	for key, o := range d.state.Offers {
		r.Offers[key] = o.Host
	}
	return r, nil
}

// awaits reports a lapsed offer of the owner on the host.
func (d *Dispatcher) awaits(owner int64, host string, now time.Time) bool {
	for _, o := range d.state.Offers {
		if o.Owner == owner && o.Host == host && o.lapsed(now) {
			return true
		}
	}
	return false
}

// observe reads each host and reports those whose clock is too far from now,
// which the Tick began at. A host that has accepted a lease this state never
// issued means the state was restored from an old copy, or a second writer runs.
func (d *Dispatcher) observe(ctx context.Context, now, began time.Time, r *Report) (map[string]supervisor.Status, map[string]bool, error) {
	status, skewed := map[string]supervisor.Status{}, map[string]bool{}
	d.guests = 0
	for _, host := range d.cfg.hosts() {
		asked := time.Since(began)
		st, err := d.link.Status(ctx, host)
		answered := time.Since(began)
		if err == nil && st.Host != host {
			err = fmt.Errorf("answered as %q", st.Host)
		}
		if err != nil {
			r.alert("%s is unreadable: %v", host, err)
			continue
		}
		for id := range d.cfg.Owners {
			if st.Seq[id] > d.state.Seq {
				d.unreachable = len(d.cfg.hosts())
				return nil, nil, fmt.Errorf("dispatch: state is older than the lease %s holds for owner %d; nothing sent", host, id)
			}
		}
		status[host], d.guests = st, d.guests+len(st.Guests)+st.Strays
		if st.Strays > 0 {
			r.alert("%s has %d guests outside its ledger", host, st.Strays)
		}
		// The host read its clock at some point between the question and the answer.
		if st.Now.Before(now.Add(asked-supervisor.ClockSkew)) || st.Now.After(now.Add(answered+supervisor.ClockSkew)) {
			skewed[host] = true
			r.alert("%s's clock is more than %v from the controller's, so nothing new goes there until both are synchronized", host, supervisor.ClockSkew)
		}
	}
	d.unreachable = len(d.cfg.hosts()) - len(status)
	for _, host := range d.cfg.hosts() {
		if status[host].Unverified {
			d.unreachable++
			r.alert("%s has no current complete inventory", host)
		}
	}
	return status, skewed, nil
}

// accepted reports which of the previous Tick's leases the hosts now show as
// accepted. A send that failed may still show, and one that seemed to work may
// not.
func (d *Dispatcher) accepted(status map[string]supervisor.Status, r *Report) map[lease]bool {
	accepted := map[lease]bool{}
	for _, host := range d.cfg.hosts() {
		st, ok := status[host]
		if !ok {
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(d.cfg.Owners)) {
			l := lease{host, st.Boot, id}
			switch seq, sent := d.sent[l]; {
			case !sent:
			case st.Seq[id] >= seq:
				accepted[l] = true
			default:
				r.alert("%s did not accept owner %d's last lease, so nothing new of theirs goes there", host, id)
			}
		}
	}
	return accepted
}

// lists reports that the host accepts leases naming the owner's repository.
func lists(st supervisor.Status, owner, repo int64) bool {
	return slices.Contains(st.Repos[owner], repo)
}

// unlisted alerts once for each repository with queued work that a readable host
// does not list.
func (d *Dispatcher) unlisted(status map[string]supervisor.Status, queued map[string]queuedJob, order []string, r *Report) {
	for _, host := range d.cfg.hosts() {
		st, ok := status[host]
		seen := map[int64]bool{}
		for _, key := range order {
			q := queued[key]
			if ok && !seen[q.job.Repo] && !lists(st, q.owner, q.job.Repo) {
				seen[q.job.Repo] = true
				r.alert("%s does not list repository %d for owner %d, so none of its jobs goes there", host, q.job.Repo, q.owner)
			}
		}
	}
}

// queued keeps the demand inside each owner's scope and enrolled profiles. The
// order runs oldest first within each owner.
func (d *Dispatcher) queued(demand map[int64]Demand, r *Report) (map[string]queuedJob, []string) {
	queued, order := map[string]queuedJob{}, []string(nil)
	for _, id := range slices.Sorted(maps.Keys(d.cfg.Owners)) {
		for _, j := range demand[id].Jobs {
			if _, ok := d.cfg.Needs[j.Profile]; !ok || !slices.Contains(d.cfg.Owners[id].Repos, j.Repo) || j.Run <= 0 || j.ID <= 0 || j.Attempt <= 0 {
				r.alert("owner %d demand outside scope: %+v", id, j)
				continue
			}
			if slices.Contains(demand[id].Withheld, j.Repo) {
				continue
			}
			key := j.Key(id)
			if _, seen := queued[key]; !seen {
				queued[key], order = queuedJob{id, j}, append(order, key)
			}
		}
	}
	return queued, order
}

// largest is the memory every guest on the shared label must get, since any
// listener there can take any enrolled job.
func (d *Dispatcher) largest() int {
	return slices.Max(slices.Collect(maps.Values(d.cfg.Needs)))
}

// unsafe reports a readable host that cannot run the shared label with every
// slot full, and records what each readable host showed.
func (d *Dispatcher) unsafe(status map[string]supervisor.Status, r *Report) (unsafe bool) {
	largest := d.largest()
	for _, host := range d.cfg.hosts() {
		st, ok := status[host]
		if !ok {
			continue
		}
		fits := true
		for _, profile := range slices.Sorted(maps.Keys(d.cfg.Needs)) {
			if st.Guaranteed[profile] < largest || host == Casa && (st.SharedMiB <= 0 || st.SharedMiB > casaMiB) {
				fits = false
				r.alert("%s cannot guarantee %d MiB to profile %s at full concurrency", host, largest, profile)
			}
		}
		// Without a boot session the host has not sampled since its agent started.
		d.proven[host] = fits && st.Boot != ""
		unsafe = unsafe || !fits
	}
	return unsafe
}

// unproven reports that some host has not shown the guarantee. It only holds
// back new offers, so a restart costs no listener or job on the other host.
func (d *Dispatcher) unproven(r *Report) (unproven bool) {
	for _, host := range d.cfg.hosts() {
		if !d.proven[host] {
			unproven = true
			r.alert("no current proof that %s guarantees the shared label at full concurrency, so nothing new is offered", host)
		}
	}
	return unproven
}

// besideInfrastructure reports that Casa is configured with a single slot, open
// now, within half the ceiling. The other half is then taken to belong to the
// infrastructure runner outside the supervisor, so the first infrastructure job
// costs the managed slot nothing. The status cannot show that this runner
// exists, is capped or takes only infrastructure jobs; docs/controller.md makes
// that the operator's to provide.
func besideInfrastructure(st supervisor.Status) bool {
	return st.ConfiguredSlots == 1 && st.Slots == 1 && st.SharedMiB > 0 && st.SharedMiB <= casaMiB/casaSlots
}

// room counts a host's guests against its slots. Running jobs and guests being
// removed come first, then unused listeners while room remains. A listener left
// out of the limit is withdrawn by the host.
func room(host string, st supervisor.Status, reserved int, blocked bool) *capacity {
	bound := studioSlots
	if host == Casa {
		bound = casaSlots
	}
	room := &capacity{limit: map[int64]int{}, present: map[string]bool{}, covered: map[string]bool{}}
	if st.Boot != "" && st.Closed == "" {
		room.free = min(st.Slots, bound) - reserved
	}
	var listening []supervisor.Commitment
	retiring, shed := map[int64]int{}, map[int64]bool{}
	for _, g := range st.Guests {
		if key := cmp.Or(g.Running, g.Listening); key != "" {
			room.present[key] = true
		}
		switch {
		case !g.Live:
			retiring[g.Owner]++
		case g.Running != "":
			room.limit[g.Owner]++
		default:
			listening = append(listening, g)
			continue
		}
		if !g.MacOS {
			room.free--
		}
	}
	for _, g := range listening {
		switch {
		case g.MacOS: // not dispatched here, so left to the host
		case room.free <= 0 || blocked:
			shed[g.Owner] = true
			continue
		default:
			room.free--
		}
		room.limit[g.Owner]++
		room.covered[g.Listening] = true
	}
	// A host that cannot account for its guests gets nothing new. The listeners
	// counted above stay.
	if st.Unverified || st.Strays > 0 {
		room.free = min(room.free, 0)
	}
	// A guest being removed counts against the host's limit, but must not keep a
	// listener beyond the reservation alive.
	for owner, n := range retiring {
		if !shed[owner] {
			room.limit[owner] += n
		}
	}
	return room
}

// settle decides which offers the next leases still name and releases those
// their host proves free. It returns the named ones.
func (d *Dispatcher) settle(now time.Time, status map[string]supervisor.Status, queued map[string]queuedJob, blocked bool, taken map[string]bool, rooms map[string]*capacity, r *Report) map[string]bool {
	keys := slices.SortedFunc(maps.Keys(d.state.Offers), func(a, b string) int {
		return cmp.Or(d.state.Offers[a].Since.Compare(d.state.Offers[b].Since), cmp.Compare(a, b))
	})
	named, wanted, proven := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var eligible []string
	for _, key := range keys {
		o := d.state.Offers[key]
		if o.Since.After(now) {
			o.Since = now // a clock set back must not stretch patience
		}
		st, ok := status[o.Host]
		if !ok {
			r.alert("attempt %s stays with %s until it can be read", key, o.Host)
			continue
		}
		room := rooms[o.Host]
		q, ok := queued[key]
		wanted[key] = ok && q.job == o.Job
		// The host accepted a later lease without the attempt, so it refuses
		// every earlier one.
		proven[key] = st.Seq[o.Owner] > o.Seq
		if room.present[key] {
			o.Since = now
		}
		switch {
		case wanted[key] && !taken[key] && !blocked && st.Closed == "" && st.Boot != "" && now.Sub(o.Since) < patience && lists(st, o.Owner, o.Job.Repo):
			eligible = append(eligible, key)
		case !room.present[key] && !proven[key]:
			room.free-- // it may still start, whatever this Tick decides
		}
	}
	for _, key := range eligible {
		o := d.state.Offers[key]
		switch room := rooms[o.Host]; {
		case room.present[key]:
			named[key] = room.covered[key]
		case room.free > 0:
			room.free--
			room.limit[o.Owner]++
			named[key] = true
		}
	}
	for _, key := range keys {
		o := d.state.Offers[key]
		if named[key] || !proven[key] || rooms[o.Host].present[key] || taken[key] && wanted[key] {
			continue
		}
		delete(d.state.Offers, key)
		if wanted[key] && !d.state.Frozen {
			d.state.Passed[key] = o.Host
		}
	}
	return named
}

// offer gives unheld attempts the free slots of the hosts that take them. Those
// a host gave up wait behind the rest and try the other host first.
func (d *Dispatcher) offer(now time.Time, queued map[string]queuedJob, order []string, held map[string]bool, rooms map[string]*capacity, named map[string]bool, takes func(string, queuedJob) bool) {
	free := map[string]int{}
	for host, room := range rooms {
		free[host] = max(0, room.free)
	}
	var jobs []policy.ShadowJob
	for _, gaveUp := range []bool{false, true} {
		for _, key := range order {
			q, last := queued[key], d.state.Passed[key]
			if d.state.Offers[key] != nil || held[key] || (last != "") != gaveUp {
				continue
			}
			studio, casa := takes(Studio, q), takes(Casa, q)
			jobs = append(jobs, policy.ShadowJob{Owner: strconv.FormatInt(q.owner, 10), Key: key,
				Studio: studio && (last != Studio || !casa || free[Casa] == 0),
				Casa:   casa && (last != Casa || !studio || free[Studio] == 0)})
		}
	}
	for _, p := range policy.ProjectBurst(jobs, nil, free[Studio], free[Casa], strconv.FormatInt(d.state.LastOwner, 10)) {
		q := queued[p.Job.Key]
		d.state.Offers[p.Job.Key] = &offer{Owner: q.owner, Job: q.job, Host: p.Host, Since: now}
		d.state.LastOwner = q.owner
		rooms[p.Host].limit[q.owner]++
		named[p.Job.Key] = true
	}
}
