// Package policy picks the runner label that keeps CI inside free capacity.
package policy

import (
	"fmt"
	"strings"
	"time"
)

// Conventions every user shares.
const (
	// MaxQueueWait marks a self-hosted runner down when a job has waited longer.
	MaxQueueWait = 10 * time.Minute
	// RetryAfter is when a stalled pool that never shows idle runners is tried
	// again, since it only registers a runner once a job arrives.
	RetryAfter = time.Hour
	// WarmRetryAfter is the same for a pool that keeps idle runners, whose
	// return is normally seen first; it bounds a mistaken warm mark.
	WarmRetryAfter = 6 * time.Hour
	// MinHold is how long an applied label stays while it is still usable.
	MinHold = 15 * time.Minute
)

// Kind distinguishes hardware you own from providers that meter minutes.
type Kind string

const (
	SelfHosted Kind = "self-hosted"
	Metered    Kind = "metered"
)

// Provider is one place jobs can run.
type Provider struct {
	Name  string
	Label string
	Kind  Kind
	// Monthly is a metered provider's free minutes a month.
	Monthly        float64
	ReservePercent int
	QueueTimeout   time.Duration
	// NamePrefix also matches registered runners by name, as ARC scale sets need.
	NamePrefix string
	OnDemand   bool
	// LastResort marks a self-hosted pool tried only after every other provider.
	// A long queue on it beats the waiting label, so only an outage rules it out.
	LastResort bool
	// Enrolled marks a hosted-first route's own copy of a provider. A metered one
	// needs SpendingBlocked and accounted claims. A self-hosted one is the shared
	// pool, where jobs wait even when no listener is registered.
	Enrolled bool
	// SpendingBlocked records the operator's confirmation that the provider
	// rejects paid usage.
	SpendingBlocked bool
}

// Limit is the metered minutes usable before the reserve.
func (p Provider) Limit() float64 { return p.Monthly * float64(100-p.ReservePercent) / 100 }

// State is what collectors observed about one provider, plus what the
// controller remembers.
type State struct {
	Online, Registered bool
	// Idle is set when an online runner with the label has no job.
	Idle bool
	// UsedMinutes is a metered provider's billed minutes this month.
	UsedMinutes  float64
	OldestQueued time.Duration
	// Stalled is set after a queue stall until a runner with the label is online,
	// or until it is retried.
	Stalled bool
	// Paused holds why the user took the provider out of rotation.
	Paused string
	// Claims is what enrolled routes deduct on top of UsedMinutes. Nil means
	// nothing was accounted.
	Claims *Claims `json:",omitempty"`
}

// Claims covers minutes a metered provider has not billed yet.
type Claims struct {
	// Minutes is what unfinished jobs and unreported completed jobs will bill.
	Minutes float64
	// Unverified says why the total cannot support a hosted decision.
	Unverified string
}

// used is the metered minutes a route counts against p.
func used(p Provider, s State) float64 {
	if p.Enrolled && s.Claims != nil {
		return s.UsedMinutes + s.Claims.Minutes
	}
	return s.UsedMinutes
}

// Decision is the label to write and why.
type Decision struct {
	Provider string
	Label    string
	Reason   string
}

// Usable reports whether p can take jobs in state s and why.
func Usable(p Provider, s State) (bool, string) {
	queueTimeout := p.QueueTimeout
	if queueTimeout == 0 {
		queueTimeout = MaxQueueWait
	}
	switch {
	case s.Paused != "":
		return false, s.Paused
	case p.Enrolled && p.Kind == SelfHosted:
		if s.Online {
			return true, "online"
		}
		return true, "jobs wait on the shared pool for a listener"
	case p.Enrolled && !p.SpendingBlocked:
		return false, "spending block not confirmed"
	case p.Enrolled && s.Claims == nil:
		return false, "unfinished jobs are not accounted"
	case p.Enrolled && s.Claims.Unverified != "":
		return false, s.Claims.Unverified
	case p.Kind == Metered:
		left := p.Limit() - used(p, s)
		if left <= 0 {
			if p.ReservePercent == 0 {
				return false, "no free minutes left"
			}
			return false, "free minutes at reserve"
		}
		return true, fmt.Sprintf("%.0f free minutes left", left)
	case s.OldestQueued > queueTimeout && !(p.LastResort && s.Online):
		return false, fmt.Sprintf("a job waited %s", s.OldestQueued.Round(time.Second))
	case s.Online:
		return true, "online"
	case s.Registered:
		return false, "offline"
	case !p.OnDemand:
		return false, "no matching runner registered"
	case s.Stalled:
		return false, "no runner since a job stalled"
	default:
		return true, "no runner registered; expecting runners per job"
	}
}

// Route selects providers for a variable across the owner or in one repository.
type Route struct {
	Variable   string
	Repository string
	Providers  []Provider
	// Fallback is chosen when nothing is usable, so jobs queue instead of costing money.
	Fallback Provider
}

func (rt Route) Key() string {
	if rt.Repository != "" {
		return rt.Repository + "/" + rt.Variable
	}
	return rt.Variable
}

// Decide returns the first usable provider of the route. Among usable metered
// providers it takes the one with the smallest share of its limit used, so every
// free tier lasts the month.
func Decide(rt Route, states map[string]State) Decision {
	var skipped []string
	for _, p := range rt.Providers {
		s, ok := states[p.Name]
		if !ok {
			skipped = append(skipped, p.Name+": not observed")
			continue
		}
		ok, why := Usable(p, s)
		if !ok {
			skipped = append(skipped, p.Name+": "+why)
			continue
		}
		if p.Kind == Metered {
			p, why = paced(rt.Providers, states)
		}
		return Decision{Provider: p.Name, Label: p.Label, Reason: reason(why, skipped)}
	}
	// Jobs keep the label they queue with, so waiting on a machine that will return
	// beats a label no runner serves.
	for _, p := range rt.Providers {
		if s, ok := states[p.Name]; ok && p.LastResort && s.Paused == "" {
			return Decision{Provider: p.Name, Label: p.Label, Reason: reason("no free capacity, jobs wait for a fallback runner", skipped)}
		}
	}
	return Decision{Provider: rt.Fallback.Name, Label: rt.Fallback.Label, Reason: reason("no free capacity, jobs queue on zerobill-wait; never assign this label to a runner", skipped)}
}

func paced(providers []Provider, states map[string]State) (Provider, string) {
	var best Provider
	bestShare := -1.0
	var shares []string
	for _, p := range providers {
		s, ok := states[p.Name]
		if !ok || p.Kind != Metered {
			continue
		}
		if usable, _ := Usable(p, s); !usable {
			continue
		}
		share := used(p, s) / p.Limit()
		shares = append(shares, fmt.Sprintf("%s %.0f%%", p.Name, share*100))
		if bestShare < 0 || share < bestShare {
			best, bestShare = p, share
		}
	}
	if len(shares) == 1 {
		return best, fmt.Sprintf("%.0f free minutes left", best.Limit()-used(best, states[best.Name]))
	}
	return best, "least used free tier: " + strings.Join(shares, ", ")
}

func reason(chosen string, skipped []string) string {
	if len(skipped) == 0 {
		return chosen
	}
	return chosen + " (skipped " + strings.Join(skipped, "; ") + ")"
}

// Applied is the label last written for a route.
type Applied struct {
	Owner    string    `json:"owner,omitempty"`
	Provider string    `json:"provider"`
	Label    string    `json:"label"`
	Since    time.Time `json:"since"`
}

// Hold keeps the applied label for MinHold while its provider stays usable, so a
// flapping runner does not bounce every queued job. It returns the decision to
// apply and whether it was held.
func Hold(d Decision, applied Applied, rt Route, states map[string]State, now time.Time) (Decision, bool) {
	if applied.Label == "" || applied.Label == d.Label || now.Sub(applied.Since) >= MinHold {
		return d, false
	}
	for _, p := range rt.Providers {
		if p.Name == d.Provider && p.Kind == SelfHosted {
			if s, ok := states[p.Name]; ok {
				if usable, _ := Usable(p, s); usable {
					return d, false
				}
			}
		}
	}
	for _, p := range rt.Providers {
		if p.Kind != Metered || p.Name != applied.Provider || p.Label != applied.Label {
			continue
		}
		s, ok := states[p.Name]
		if !ok {
			return d, false
		}
		if usable, why := Usable(p, s); usable {
			wait := (MinHold - now.Sub(applied.Since)).Round(time.Second)
			return Decision{Provider: p.Name, Label: p.Label, Reason: fmt.Sprintf("held %s for %s more; %s preferred: %s", why, wait, d.Provider, d.Reason)}, true
		}
		return d, false
	}
	return d, false
}
