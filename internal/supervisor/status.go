package supervisor

import (
	"os"
	"slices"
	"time"
)

// Status is what a controller may rely on when it decides which host an attempt
// belongs to. It carries no credential. Whatever transports it must
// authenticate the host and read it afresh for every request.
type Status struct {
	Host, Boot string // Boot is empty until the first valid sample
	// Now is the host's clock as it answered, the one it judges leases by.
	// Whatever transports the status sets it; zero means unknown.
	Now time.Time
	// Repos lists each owner's repository IDs. A lease naming a job outside them
	// is refused whole.
	Repos  map[int64][]int64
	Closed string // why admission is shut, empty while open
	Slots  int    // Linux guests permitted now
	// ConfiguredSlots is the host's own Linux cap, which recovery does not
	// lower. Zero means unknown, as from a host that does not report it.
	ConfiguredSlots int
	SharedMiB       int
	// Guaranteed is the memory each Linux profile's guest gets with every slot
	// full. Uncalibrated profiles are absent.
	Guaranteed map[string]int
	Guests     []Commitment
	Served     []string         // recent attempts a guest here was given
	Seq        map[int64]uint64 // newest lease accepted from each owner
	// Strays counts guests the last inventory listed that the ledger does not
	// hold. Unverified means no complete, recent inventory stands behind this
	// status, so the host may hold more than Guests and Strays show. A Tick also
	// refuses an inventory older than an earlier start, shutdown or drain, but
	// one since that Tick does not set Unverified.
	Strays     int
	Unverified bool
}

// Commitment is one charged guest.
type Commitment struct {
	Owner int64
	MacOS bool
	// Live guests count against a lease's limit when the host decides which
	// unused listeners to withdraw.
	Live bool
	// Listening is the attempt an unused listener was started for, while that
	// listener can still take a job. Running is the attempt an assigned guest
	// holds. Both are empty once a guest can do neither.
	Listening, Running string
}

// Status reads the ledger and what the last observation showed beside it. It
// changes nothing and does not wait for the host.
func (s *Supervisor) Status() (Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return Status{}, os.ErrClosed
	}
	st := Status{Host: s.cfg.Host, Boot: s.boot, Closed: s.closed, Slots: s.cfg.Linux, ConfiguredSlots: s.cfg.Linux, SharedMiB: s.cfg.SharedMiB,
		Repos: map[int64][]int64{}, Guaranteed: map[string]int{}, Served: slices.Clone(s.state.Served), Seq: map[int64]uint64{},
		Strays: s.strays, Unverified: s.inventoried.IsZero() || s.since(s.inventoried) >= sampleFresh}
	for id, o := range s.cfg.Owners {
		st.Repos[id] = slices.Clone(o.Repos)
	}
	if len(s.state.Holders) > 0 {
		st.Closed = "exclusive"
	}
	if s.state.Recovering {
		st.Slots = min(st.Slots, s.state.Ceiling)
	}
	for name, p := range s.cfg.Profiles {
		if !p.MacOS && p.RAMMiB > 0 && p.CPUs > 0 && p.OverheadMiB > 0 && p.OverheadCPUs >= 0 {
			st.Guaranteed[name] = p.RAMMiB
		}
	}
	for _, g := range s.state.Guests {
		c := Commitment{Owner: g.Owner, MacOS: g.MacOS, Live: g.live()}
		switch {
		case g.Phase == assigned && g.Actual != nil:
			c.Running = g.Actual.Key(g.Owner)
		case g.Phase == assigned:
			// It has a job the host has not identified yet.
			c.Running = g.Want.Key(g.Owner)
		case g.Actual == nil && (g.unassigned() || g.Phase == draining):
			c.Listening = g.Want.Key(g.Owner)
		}
		st.Guests = append(st.Guests, c)
	}
	for owner, w := range s.state.Writers {
		st.Seq[owner] = w.Seq
	}
	return st, nil
}
