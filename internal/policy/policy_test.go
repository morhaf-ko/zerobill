package policy

import (
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	runner     = Provider{Name: "runner", Label: "home-ci", Kind: SelfHosted}
	blacksmith = Provider{Name: "blacksmith", Label: "blacksmith-2vcpu-ubuntu-2404", Kind: Metered, Monthly: 3000, ReservePercent: 10}
	github     = Provider{Name: "github", Label: "ubuntu-latest", Kind: Metered, Monthly: 2000, ReservePercent: 10}
	fallback   = Provider{Name: "fallback", Label: "spare-ci", Kind: SelfHosted, LastResort: true}
	ci         = Route{Variable: "CI_RUNNER", Providers: []Provider{runner, blacksmith, github}, Fallback: Provider{Name: "waiting", Label: "zerobill-wait"}}
)

func TestUsable(t *testing.T) {
	tests := []struct {
		name   string
		p      Provider
		s      State
		usable bool
		why    string
	}{
		{"online runner", runner, State{Online: true, Registered: true}, true, "online"},
		{"registered but offline", runner, State{Registered: true}, false, "offline"},
		{"unregistered pool", runner, State{}, false, "no matching runner registered"},
		{"queue stall", runner, State{Online: true, Registered: true, OldestQueued: 11 * time.Minute}, false, "a job waited 11m0s"},
		{"last resort keeps a long queue", fallback, State{Online: true, Registered: true, OldestQueued: 2 * time.Hour}, true, "online"},
		{"last resort offline", fallback, State{Registered: true, OldestQueued: 2 * time.Hour}, false, "a job waited"},
		{"unregistered after stall", runner, State{Stalled: true}, false, "no matching runner registered"},
		{"paused", runner, State{Online: true, Paused: "paused"}, false, "paused"},
		{"free minutes left", github, State{UsedMinutes: 1000}, true, "800 free minutes left"},
		{"exhausted without a reserve", Provider{Name: "github", Kind: Metered, Monthly: 2000}, State{UsedMinutes: 2000}, false, "no free minutes left"},
		{"at the 10% reserve", github, State{UsedMinutes: 1800}, false, "reserve"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ok, why := Usable(tt.p, tt.s)
			if ok != tt.usable || !strings.Contains(why, tt.why) {
				t.Fatalf("got %v %q, want %v %q", ok, why, tt.usable, tt.why)
			}
		})
	}
}

func TestDecide(t *testing.T) {
	tests := []struct {
		name   string
		states map[string]State
		want   string
		reason string
	}{
		{"runner first", map[string]State{"runner": {Online: true}, "blacksmith": {}, "github": {}}, "runner", "online"},
		{"least used free tier", map[string]State{"runner": {Registered: true}, "blacksmith": {UsedMinutes: 900}, "github": {UsedMinutes: 700}}, "blacksmith", "blacksmith 33%, github 39%"},
		{"tier at reserve is skipped", map[string]State{"runner": {Registered: true}, "blacksmith": {UsedMinutes: 2700}, "github": {UsedMinutes: 100}}, "github", "1700 free minutes left"},
		{"nothing usable queues on the reserved label", map[string]State{"runner": {Registered: true}, "blacksmith": {UsedMinutes: 2700}, "github": {UsedMinutes: 1800}}, "waiting", "jobs queue on zerobill-wait"},
		{"unobserved provider is skipped", map[string]State{"github": {}}, "github", "runner: not observed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(ci, tt.states)
			if got.Provider != tt.want || !strings.Contains(got.Reason, tt.reason) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestHold(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	onBlacksmith := Applied{Provider: "blacksmith", Label: blacksmith.Label, Since: now.Add(-5 * time.Minute)}
	back := map[string]State{"runner": {Online: true}, "blacksmith": {}, "github": {}}
	tests := []struct {
		name    string
		applied Applied
		states  map[string]State
		want    string
		held    bool
	}{
		{"nothing applied", Applied{}, back, "runner", false},
		{"runner back inside the hold", onBlacksmith, back, "runner", false},
		{"runner back after the hold", Applied{Provider: "blacksmith", Label: blacksmith.Label, Since: now.Add(-MinHold)}, back, "runner", false},
		{"applied tier at reserve moves at once", onBlacksmith, map[string]State{"runner": {Online: true}, "blacksmith": {UsedMinutes: 2800}}, "runner", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, held := Hold(Decide(ci, tt.states), tt.applied, ci, tt.states, now)
			if got.Provider != tt.want || held != tt.held {
				t.Fatalf("got %s held=%v (%s)", got.Provider, held, got.Reason)
			}
		})
	}
}

func TestConfiguredQueueTimeout(t *testing.T) {
	p := runner
	p.QueueTimeout = 2 * time.Minute
	for _, tt := range []struct {
		wait   time.Duration
		usable bool
	}{
		{time.Minute, true}, {2 * time.Minute, true}, {2*time.Minute + time.Second, false},
	} {
		got, _ := Usable(p, State{Online: true, OldestQueued: tt.wait})
		if got != tt.usable {
			t.Fatalf("wait %s usable %v", tt.wait, got)
		}
	}
}

func TestHostedHoldAndNoCapacity(t *testing.T) {
	rt := Route{Variable: "CI_RUNNER", Providers: []Provider{blacksmith, github}, Fallback: Provider{Name: "waiting", Label: "zerobill-wait"}}
	now := time.Now()
	applied := Applied{Provider: "github", Label: github.Label, Since: now}
	states := map[string]State{"blacksmith": {}, "github": {UsedMinutes: 1000}}
	d, held := Hold(Decide(rt, states), applied, rt, states, now)
	if !held || d.Provider != "github" {
		t.Fatalf("hosted churn: %+v held %v", d, held)
	}
	states["github"] = State{UsedMinutes: 1800}
	d, held = Hold(Decide(rt, states), applied, rt, states, now)
	if held || d.Provider != "blacksmith" {
		t.Fatalf("exhausted hold: %+v held %v", d, held)
	}
	states["blacksmith"] = State{UsedMinutes: 2700}
	d, held = Hold(Decide(rt, states), applied, rt, states, now)
	if held || d.Label != "zerobill-wait" {
		t.Fatalf("paid fallback: %+v held %v", d, held)
	}
}

// A paused fallback must not collect jobs that its online runner would start.
func TestJobsWaitOnTheFallbackUnlessItIsPaused(t *testing.T) {
	rt := Route{Variable: "CI_RUNNER", Providers: []Provider{runner, fallback}, Fallback: Provider{Name: "waiting", Label: "zerobill-wait"}}
	for state, want := range map[State]string{{}: "spare-ci", {Registered: true}: "spare-ci", {Online: true, Paused: "paused"}: "zerobill-wait"} {
		if d := Decide(rt, map[string]State{"runner": {}, "fallback": state}); d.Label != want {
			t.Fatalf("%+v: %+v", state, d)
		}
	}
}

// enrolled mirrors the route build gives a hosted-first repository.
func enrolled(blocked ...string) Route {
	rt := Route{Variable: "CI_RUNNER", Repository: "acme/app", Fallback: Provider{Name: "waiting", Label: "zerobill-wait"}}
	for _, p := range []Provider{blacksmith, github, runner} {
		p.Enrolled, p.SpendingBlocked = true, slices.Contains(blocked, p.Name)
		rt.Providers = append(rt.Providers, p)
	}
	return rt
}

func accounted(used, claimed float64) State {
	return State{UsedMinutes: used, Claims: &Claims{Minutes: claimed}}
}

func TestEnrolledRouteSpendsOnlyProvenFreeMinutes(t *testing.T) {
	zero := enrolled("blacksmith", "github")
	zero.Providers[0].ReservePercent, zero.Providers[1].ReservePercent = 0, 0
	for _, tt := range []struct {
		name   string
		rt     Route
		states map[string]State
		want   string
		reason string
	}{
		{"hosted before the local pool", enrolled("blacksmith", "github"), map[string]State{"runner": {Online: true}, "blacksmith": accounted(900, 0), "github": accounted(700, 0)}, "blacksmith", "blacksmith 33%, github 39%"},
		{"claims change the least used tier", enrolled("blacksmith", "github"), map[string]State{"blacksmith": accounted(900, 600), "github": accounted(700, 0), "runner": {}}, "github", "blacksmith 56%, github 39%"},
		{"no spending block", enrolled("github"), map[string]State{"blacksmith": accounted(0, 0), "github": accounted(700, 0), "runner": {}}, "github", "spending block not confirmed"},
		{"no accounting", enrolled("github"), map[string]State{"github": {}, "runner": {}}, "runner", "unfinished jobs are not accounted"},
		{"unverified usage", enrolled("github"), map[string]State{"github": {Claims: &Claims{Unverified: "plan unknown"}}, "runner": {}}, "runner", "plan unknown"},
		{"failed read", enrolled("blacksmith", "github"), map[string]State{"runner": {}}, "runner", "github: not observed"},
		{"last minute under a zero reserve", zero, map[string]State{"blacksmith": accounted(3000, 0), "github": accounted(1989, 10), "runner": {}}, "github", "1 free minutes left"},
		{"claims take the last minute", zero, map[string]State{"blacksmith": accounted(3000, 0), "github": accounted(1990, 10), "runner": {}}, "runner", "no free minutes left"},
		{"no listener registered", enrolled(), map[string]State{"runner": {}}, "runner", "wait on the shared pool"},
		{"sleeping and stalled listeners", enrolled(), map[string]State{"runner": {Registered: true, Stalled: true, OldestQueued: time.Hour}}, "runner", "wait on the shared pool"},
		{"prohibited local pool", enrolled(), map[string]State{"runner": {Online: true, Paused: "paused"}}, "waiting", "zerobill-wait"},
		{"paused hosted tier", enrolled("github"), map[string]State{"github": {Paused: "paused", Claims: &Claims{}}, "runner": {}}, "runner", "github: paused"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(tt.rt, tt.states)
			if got.Provider != tt.want || !strings.Contains(got.Reason, tt.reason) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

// Claims are an enrolled route's deduction; the existing routes keep their numbers.
func TestClaimsLeaveLegacyRoutesAlone(t *testing.T) {
	states := map[string]State{"runner": {Registered: true}, "blacksmith": {UsedMinutes: 900, Claims: &Claims{Minutes: 3000}}, "github": {UsedMinutes: 700, Claims: &Claims{Unverified: "plan unknown"}}}
	if d := Decide(ci, states); d.Provider != "blacksmith" || !strings.Contains(d.Reason, "blacksmith 33%, github 39%") {
		t.Fatalf("%+v", d)
	}
}

func TestEnrolledRouteHold(t *testing.T) {
	now := time.Date(2026, 11, 30, 23, 55, 0, 0, time.UTC)
	rt := enrolled("blacksmith", "github")
	applied := Applied{Provider: "github", Label: github.Label, Since: now.Add(-5 * time.Minute)}
	states := map[string]State{"runner": {}, "blacksmith": accounted(0, 0), "github": accounted(1000, 0)}
	if d, held := Hold(Decide(rt, states), applied, rt, states, now); !held || d.Provider != "github" {
		t.Fatalf("hosted churn: %+v held %v", d, held)
	}
	for name, s := range map[string]State{
		"claims exhaust it": accounted(1000, 800),
		"usage unverified":  {Claims: &Claims{Unverified: "stale"}},
		"not observed":      {},
	} {
		states["github"] = s
		if d, held := Hold(Decide(rt, states), applied, rt, states, now); held || d.Provider != "blacksmith" {
			t.Fatalf("%s: %+v held %v", name, d, held)
		}
	}
	// The local pool is never held once a hosted tier is free again.
	states = map[string]State{"runner": {}, "blacksmith": accounted(0, 0), "github": accounted(0, 0)}
	onLocal := Applied{Provider: "runner", Label: runner.Label, Since: now}
	if d, held := Hold(Decide(rt, states), onLocal, rt, states, now); held || d.Provider != "blacksmith" {
		t.Fatalf("local held: %+v held %v", d, held)
	}
}
