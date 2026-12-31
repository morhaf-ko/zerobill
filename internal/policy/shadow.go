package policy

import "time"

// HostSample contains headroom after OS, service and local-work reserves.
// Pending, running and uncertain commitments must be subtracted exactly once.
type HostSample struct {
	At                               time.Time
	FreeMiB, GrowthMiB, CommittedMiB int
	CPUs, CommittedCPUs              int
	Exclusive, Pressure              bool
	ServiceLatency, ServiceLimit     time.Duration
}

// ShadowLimit explains a snapshot. It never grants a lease or changes routing.
func ShadowLimit(now time.Time, h HostSample, ramMiB, cpus, slots int) (int, string) {
	switch {
	case h.Exclusive:
		return 0, "exclusive"
	case h.At.IsZero() || now.Before(h.At) || now.Sub(h.At) >= 15*time.Second:
		return 0, "stale"
	case h.Pressure:
		return 0, "pressure"
	case ramMiB <= 0 || cpus <= 0 || slots <= 0 || h.ServiceLimit <= 0 || h.ServiceLatency <= 0 ||
		h.FreeMiB < 0 || h.GrowthMiB < 0 || h.CommittedMiB < 0 || h.CPUs < 0 || h.CommittedCPUs < 0:
		return 0, "unverified"
	case h.ServiceLatency > h.ServiceLimit:
		return 0, "service"
	case h.GrowthMiB >= h.FreeMiB || h.CommittedMiB >= h.FreeMiB-h.GrowthMiB:
		return 0, "memory"
	}
	ram := (h.FreeMiB - h.GrowthMiB - h.CommittedMiB) / ramMiB
	cpu := (h.CPUs - h.CommittedCPUs) / cpus
	if ram == 0 {
		return 0, "memory"
	}
	if cpu <= 0 {
		return 0, "cpu"
	}
	return min(slots, ram, cpu), "eligible"
}

// Assigned includes running work. Idle and starting are disjoint from running.
// The reported limit covers the entire pool, never one copy per host.
func ShadowStarts(assigned, running, starting, idle, limit int) int {
	if running < 0 || starting < 0 || idle < 0 || assigned < running || limit <= running {
		return 0
	}
	remaining := min(assigned, limit) - running
	if starting >= remaining {
		return 0
	}
	return max(0, remaining-starting-idle)
}

// ShadowJob is a verified request in oldest-first order. Key includes owner,
// repository, run, attempt and job. Pools supply only their compatible hosts.
type ShadowJob struct {
	Owner, Key     string
	Infrastructure bool
	Studio, Casa   bool
}

type Projection struct {
	Job  ShadowJob
	Host string
}

// ProjectBurst consumes a single snapshot of free slots across both hosts.
// Existing assignments and pending starts remain claimed until reconciled.
func ProjectBurst(jobs []ShadowJob, claimed map[string]bool, studio, casa int, lastOwner string) []Projection {
	var out []Projection
	used := map[string]bool{}
	for studio > 0 || casa > 0 {
		var pick ShadowJob
		for _, j := range jobs {
			if j.Key == "" || j.Owner == "" || claimed[j.Key] || used[j.Key] {
				continue
			}
			if j.Infrastructure {
				if j.Casa && casa > 0 {
					pick = j
					break
				}
				continue
			}
			if !(j.Studio && studio > 0 || j.Casa && casa > 0) {
				continue
			}
			if pick.Key == "" || (pick.Owner == lastOwner && j.Owner != lastOwner) {
				pick = j
			}
		}
		if pick.Key == "" {
			break
		}
		host := "casa"
		if !pick.Infrastructure && pick.Studio && studio > 0 {
			studio--
			host = "studio"
		} else {
			casa--
		}
		used[pick.Key] = true
		out = append(out, Projection{Job: pick, Host: host})
		if !pick.Infrastructure {
			lastOwner = pick.Owner
		}
	}
	return out
}

// ScopeEvidence contains opaque resource identities, never credential values.
// An incomplete owner must not block an unrelated, independently verified owner.
type ScopeEvidence struct {
	Owner, Credential, APIBudget, State, Journal, Notification, Billing string
	Ready                                                               bool
}

// ScopeReady rejects ambiguous writers and overlapping resources. Shared
// subscriptions require coordinated accounting before either can claim them.
func ScopeReady(s ScopeEvidence, inventory []ScopeEvidence) bool {
	if !s.Ready || s.Owner == "" || s.Credential == "" || s.APIBudget == "" || s.State == "" || s.Journal == "" || s.Notification == "" || s.Billing == "" || s.State == s.Journal {
		return false
	}
	found := false
	for _, other := range inventory {
		if other == s && !found {
			found = true
			continue
		}
		if s.Owner == other.Owner || s.Credential == other.Credential || s.APIBudget == other.APIBudget || s.State == other.State || s.State == other.Journal || s.Journal == other.State || s.Journal == other.Journal || s.Notification == other.Notification || s.Billing == other.Billing {
			return false
		}
	}
	return found
}

// CanSwitchPool is a shadow checkpoint, never an instruction to start a writer.
func CanSwitchPool(verified, frozen, fenced, spendingBlocked bool, outstanding, uncertain int) bool {
	return verified && frozen && fenced && spendingBlocked && outstanding == 0 && uncertain == 0
}

type PollingListener struct{ Requested, Actual string }

// PollingClaims reconciles one compatible owner pool before ProjectBurst.
// Each listener contributes its actual assignment, its pending request or
// one idle slot, never more than one of those. Keys include the attempt.
func PollingClaims(queued []string, listeners []PollingListener) map[string]bool {
	covered := map[string]bool{}
	for _, l := range listeners {
		if l.Actual != "" {
			covered[l.Actual] = true
		}
	}
	idle := 0
	for _, l := range listeners {
		switch {
		case l.Actual != "":
		case l.Requested != "" && !covered[l.Requested]:
			covered[l.Requested] = true
		default:
			// Its requested job went elsewhere, so it can take another one.
			idle++
		}
	}
	for _, key := range queued {
		if idle == 0 {
			break
		}
		if key != "" && !covered[key] {
			covered[key] = true
			idle--
		}
	}
	return covered
}
