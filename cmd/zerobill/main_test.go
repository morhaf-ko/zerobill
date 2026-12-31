package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/apply"
	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/config"
	"github.com/morhaf-ko/zerobill/internal/discover"
	"github.com/morhaf-ko/zerobill/internal/github"
	pauses "github.com/morhaf-ko/zerobill/internal/pause"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

var now = time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)

func TestBuild(t *testing.T) {
	providers, routes := build(&config.Config{GitHubReservePercent: 10, BlacksmithReservePercent: 10, Owner: "acme"}, 2000)
	if len(providers) != 1 || routes[0].Fallback.Name != "waiting" || len(routes[1].Providers) != 1 {
		t.Fatalf("GitHub only: %+v %+v", providers, routes)
	}
	providers, routes = build(&config.Config{GitHubReservePercent: 10, BlacksmithReservePercent: 10, Owner: "acme", SelfHostedLabel: "home-ci", Blacksmith: true}, 3000)
	var names []string
	for _, p := range routes[0].Providers {
		names = append(names, p.Name)
	}
	if !slices.Equal(names, []string{"runner", "blacksmith", "github"}) || len(providers) != 3 ||
		routes[1].Variable != "BOT_RUNNER" || len(routes[1].Providers) != 3 || routes[1].Providers[2].Name != "runner" || routes[1].Fallback.Name != "waiting" || providers[2].Monthly != 3000 {
		t.Fatalf("full: %+v %+v", providers, routes)
	}
}

func TestUnavailableRunnerAtHostedReserve(t *testing.T) {
	c, _ := newTestController(t, false)
	r := result(policy.State{Registered: true})
	r.States["github"] = policy.State{UsedMinutes: 2000}
	r.States["blacksmith"] = policy.State{UsedMinutes: 3000}
	for _, route := range step(t, c, 0, r).Routes {
		if route.Label != config.WaitingLabel {
			t.Errorf("%s selected unavailable runner: %+v", route.Variable, route)
		}
	}
	r.States["runner"] = policy.State{Registered: true, Online: true}
	for _, route := range step(t, c, time.Minute, r).Routes {
		if route.Variable != discover.HostedVMRunner && route.Label != "home-ci" {
			t.Errorf("%s skipped usable runner: %+v", route.Variable, route)
		}
	}
	r.States["github"] = policy.State{}
	if route := step(t, c, 2*time.Minute, r).Routes[1]; route.Provider != "github" || route.Held {
		t.Errorf("BOT_RUNNER held self-hosted after hosted capacity returned: %+v", route)
	}
}

func TestRecoveryAlertRetriesFailedDeliveryAndSurvivesRestart(t *testing.T) {
	c, vars := newTestController(t, true)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/actions/runs/42" {
			fmt.Fprint(w, "{\"status\":\"queued\",\"run_attempt\":1}")
			return
		}
		vars.ServeHTTP(w, r)
	}))
	defer gh.Close()
	c.a.gh.BaseURL = gh.URL
	attempts := 0
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "recovery needs attention") {
			attempts++
			if attempts == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hook.Close()
	c.a.cfg.Notify = hook.URL
	c.state.Cancelled = map[string]apply.Moved{"acme/app#42": {
		Run: collect.Run{Repo: "acme/app", ID: 42, Attempt: 1}, At: now,
		Stage: "needs_attention", Problem: "force cancellation did not complete",
	}}
	l := step(t, c, 0, result(policy.State{}))
	if attempts != 1 || l.Errors["notify recovery acme/app#42"] == "" || c.state.Cancelled["acme/app#42"].Alerted {
		t.Fatalf("failed delivery: %d %+v", attempts, l)
	}
	l = step(t, c, time.Minute, result(policy.State{}))
	if attempts != 2 || !c.state.Cancelled["acme/app#42"].Alerted || !strings.Contains(l.Recovery["acme/app#42"], "https://github.com/acme/app/actions/runs/42") {
		t.Fatalf("successful delivery: %d %+v", attempts, l)
	}
	restarted, err := newController(c.a, true)
	if err != nil {
		t.Fatal(err)
	}
	restarted.repos = c.repos
	step(t, restarted, 2*time.Minute, result(policy.State{}))
	if attempts != 2 {
		t.Fatalf("restart duplicated alert: %d", attempts)
	}
	preview, err := newController(c.a, false)
	if err != nil {
		t.Fatal(err)
	}
	m := preview.state.Cancelled["acme/app#42"]
	m.Alerted = false
	preview.state.Cancelled["acme/app#42"] = m
	step(t, preview, 3*time.Minute, result(policy.State{}))
	if attempts != 2 {
		t.Fatal("log-only mode sent a recovery alert")
	}
}

func TestRecoveryJourneyWritesTargetsBeforeCancelAndVerifiesRerun(t *testing.T) {
	t.Run("stalled self-hosted", func(t *testing.T) { testRecoveryJourney(t, "home-ci", blacksmithLabel) })
	t.Run("scoped waiting", func(t *testing.T) { testRecoveryJourney(t, config.WaitingLabel, blacksmithLabel) })
	t.Run("fallback-only waiting", func(t *testing.T) { testRecoveryJourney(t, config.WaitingLabel, "spare-ci") })
}

func testRecoveryJourney(t *testing.T, source, target string) {
	c, vars := newTestController(t, true)
	switch target {
	case "spare-ci":
		c.a.cfg.FallbackOnlyRepositories = []string{"App"}
		c.a.cfg.SelfHostedFallbackLabel = target
	case blacksmithLabel:
		if source == config.WaitingLabel {
			c.a.cfg.HostedOnlyRepositories = []string{"app"}
		}
	}
	c.a.providers, c.a.routes = build(c.a.cfg, 2000)
	c, err := newController(c.a, true)
	if err != nil {
		t.Fatal(err)
	}
	c.repos = []discover.Repo{{Name: "acme/app", Vars: []string{"CI_RUNNER"}}}
	attempt, status, conclusion := 1, "queued", ""
	var posts []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/actions/variables") {
			vars.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/repos/acme/app/contents/.github/workflows/ci.yml" {
			if r.URL.Query().Get("ref") != "0123456789012345678901234567890123456789" {
				t.Errorf("workflow lookup was not pinned: %s", r.URL)
			}
			raw := []byte("jobs:\n  build:\n    runs-on: ${{ vars.CI_RUNNER }}\n")
			_ = json.NewEncoder(w).Encode(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString(raw)})
			return
		}
		if r.Method == http.MethodPost {
			action := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			posts = append(posts, action)
			if vars.values["acme/app/CI_RUNNER"] != target {
				t.Error("cancelled before updating the route")
			}
			switch action {
			case "cancel":
			case "force-cancel":
				status, conclusion = "completed", "cancelled"
			case "rerun-failed-jobs":
				attempt++
				status, conclusion = "queued", ""
			default:
				t.Errorf("unexpected POST %s", r.URL.Path)
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/jobs") {
			label := source
			if attempt == 2 {
				label = target
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []any{map[string]any{
				"id": attempt, "name": "build", "status": status, "conclusion": conclusion, "labels": []string{label}, "runner_id": 0, "steps": []any{},
			}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": status, "conclusion": conclusion, "run_attempt": attempt, "path": ".github/workflows/ci.yml", "event": "push", "head_sha": "0123456789012345678901234567890123456789"})
	}))
	defer gh.Close()
	c.a.gh.BaseURL = gh.URL
	r := result(policy.State{Registered: true, OldestQueued: 20 * time.Minute})
	run := collect.Run{Repo: "acme/app", ID: 1, Attempt: 1, Label: source}
	var scanWaiting func([]string) ([]collect.Run, error)
	if source == config.WaitingLabel {
		r.States["runner"] = policy.State{Online: true, Registered: true}
		scanWaiting = func([]string) ([]collect.Run, error) { return []collect.Run{run}, nil }
	} else {
		r.Candidates = map[string][]collect.Run{"runner": {run}}
	}
	if target == "spare-ci" {
		r.States["fallback"] = policy.State{Registered: true}
		l := stepWithWaiting(t, c, -time.Minute, r, func([]string) ([]collect.Run, error) {
			t.Error("scanned waiting jobs without a startable route")
			return []collect.Run{run}, nil
		})
		if len(l.Cancelled) != 0 || vars.values["acme/app/CI_RUNNER"] != target {
			t.Fatalf("offline fallback: %+v, variables %v", l, vars.values)
		}
		r.States["fallback"] = policy.State{Online: true, Registered: true}
	}
	l := stepWithWaiting(t, c, 0, r, scanWaiting)
	if len(l.Cancelled) != 1 {
		t.Fatalf("first check: %+v", l)
	}
	restart := func() {
		next, err := newController(c.a, true)
		if err != nil {
			t.Fatal(err)
		}
		next.repos = c.repos
		c = next
	}
	restart()
	if l = step(t, c, 4*time.Minute, r); len(l.Forced) != 0 {
		t.Fatal("forced before grace")
	}
	if l = step(t, c, 5*time.Minute, r); len(l.Forced) != 1 {
		t.Fatalf("force: %+v", l)
	}
	restart()
	if l = step(t, c, 6*time.Minute, r); len(l.Rerun) != 0 {
		t.Fatal("rerun not yet verified")
	}
	if l = step(t, c, 7*time.Minute, r); len(l.Rerun) != 1 || len(l.Errors) != 0 {
		t.Fatalf("verification: %+v", l)
	}
	if !slices.Equal(posts, []string{"cancel", "force-cancel", "rerun-failed-jobs"}) {
		t.Fatal(posts)
	}
}

func TestProviderReserves(t *testing.T) {
	for _, tt := range []struct {
		name, yaml, legacy, github, blacksmith string
		wantGitHub, wantBlacksmith             int
	}{
		{name: "defaults", wantGitHub: 5},
		{name: "legacy", yaml: "reserve_percent: 10\n", legacy: "10", wantGitHub: 10, wantBlacksmith: 10},
		{name: "override legacy with zero", yaml: "reserve_percent: 10\ngithub_reserve_percent: 0\n", legacy: "10", github: "0", wantBlacksmith: 10},
		{name: "override Blacksmith only", yaml: "blacksmith_reserve_percent: 25\n", blacksmith: "25", wantGitHub: 5, wantBlacksmith: 25},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte("owner: acme\nblacksmith: true\n"+tt.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("ZEROBILL_OWNER", "acme")
			t.Setenv("ZEROBILL_BLACKSMITH", "true")
			t.Setenv("ZEROBILL_RESERVE_PERCENT", tt.legacy)
			t.Setenv("ZEROBILL_GITHUB_RESERVE_PERCENT", tt.github)
			t.Setenv("ZEROBILL_BLACKSMITH_RESERVE_PERCENT", tt.blacksmith)
			env, _, err := config.FromEnv()
			if err != nil {
				t.Fatal(err)
			}
			for _, cfg := range []*config.Config{file, env} {
				providers, _ := build(cfg, 2000)
				if providers[0].ReservePercent != tt.wantBlacksmith || providers[1].ReservePercent != tt.wantGitHub {
					t.Fatalf("got Blacksmith %d%% and GitHub %d%%, want %d%% and %d%%", providers[0].ReservePercent, providers[1].ReservePercent, tt.wantBlacksmith, tt.wantGitHub)
				}
			}
		})
	}
}

func TestConfiguredReserveRoutesAndHolds(t *testing.T) {
	for _, reserve := range []int{0, 25, 99} {
		_, routes := build(&config.Config{Owner: "acme", SelfHostedLabel: "home-ci", Blacksmith: true, GitHubReservePercent: 99 - reserve, BlacksmithReservePercent: reserve}, 2000)
		for _, rt := range routes {
			states := map[string]policy.State{"runner": {Registered: true, Online: true}}
			for _, p := range rt.Providers {
				if p.Kind == policy.Metered {
					percent := reserve
					if p.Name == "github" {
						percent = 99 - reserve
					}
					want := p.Monthly * float64(100-percent) / 100
					if p.Limit() != want {
						t.Fatalf("reserve %d, provider %s limit %v, want %v", reserve, p.Name, p.Limit(), want)
					}
					states[p.Name] = policy.State{UsedMinutes: want}
				}
			}
			wantProvider := "runner"
			if rt.Variable == "HOSTED_VM_RUNNER" {
				wantProvider = "waiting"
			}
			d := policy.Decide(rt, states)
			if d.Provider != wantProvider {
				t.Fatalf("reserve %d, variable %s: %+v", reserve, rt.Variable, d)
			}
			held, ok := policy.Hold(d, policy.Applied{Provider: "blacksmith", Label: blacksmithLabel, Since: now}, rt, states, now)
			if ok || held.Provider != wantProvider {
				t.Fatalf("reserve %d held exhausted provider: %+v", reserve, held)
			}
		}
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "72h": 72 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := parseDuration(in); err != nil || got != want {
			t.Errorf("%s: got %v %v", in, got, err)
		}
	}
	for _, in := range []string{"0d", "-1h", "soon"} {
		if _, err := parseDuration(in); err == nil {
			t.Errorf("%s: want an error", in)
		}
	}
}

// variables fakes the repository variables API.
type variables struct{ values map[string]string }

func (v *variables) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/repos/")
	key = strings.Replace(key, "/actions/variables", "", 1)
	if r.Method == http.MethodGet {
		val, ok := v.values[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"value":%q}`, val)
		return
	}
	var in struct{ Name, Value string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	if !strings.HasSuffix(key, "/"+in.Name) {
		key += "/" + in.Name
	}
	v.values[key] = in.Value
	w.WriteHeader(http.StatusNoContent)
}

func newTestController(t *testing.T, write bool) (*controller, *variables) {
	t.Helper()
	vars := &variables{values: map[string]string{}}
	srv := httptest.NewServer(vars)
	t.Cleanup(srv.Close)
	gh := github.New("t")
	gh.BaseURL = srv.URL
	a := &app{cfg: &config.Config{GitHubReservePercent: 10, BlacksmithReservePercent: 10, Owner: "acme", SelfHostedLabel: "home-ci", Blacksmith: true}, gh: gh, stateDir: t.TempDir()}
	a.providers, a.routes = build(a.cfg, 2000)
	c, err := newController(a, write)
	if err != nil {
		t.Fatal(err)
	}
	c.repos = []discover.Repo{{Name: "acme/app", Vars: []string{"CI_RUNNER"}}, {Name: "acme/bots", Vars: []string{"BOT_RUNNER", "CI_RUNNER"}}}
	return c, vars
}

func step(t *testing.T, c *controller, at time.Duration, r collect.Result) line {
	t.Helper()
	return stepWithWaiting(t, c, at, r, nil)
}

func stepWithWaiting(t *testing.T, c *controller, at time.Duration, r collect.Result, scanWaiting func([]string) ([]collect.Run, error)) line {
	t.Helper()
	var buf bytes.Buffer
	if err := c.step(&buf, now.Add(at), r, scanWaiting); err != nil {
		t.Fatal(err)
	}
	var l line
	if err := json.Unmarshal(buf.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func result(runner policy.State) collect.Result {
	return collect.Result{States: map[string]policy.State{"runner": runner, "blacksmith": {UsedMinutes: 900}, "github": {UsedMinutes: 700}}}
}

func TestRunWritesOnlyVariablesEachRepositoryReads(t *testing.T) {
	c, vars := newTestController(t, true)
	l := step(t, c, 0, result(policy.State{Online: true, Registered: true}))
	if l.Errors != nil || l.Routes[0].Label != "home-ci" || l.Routes[1].Label != "blacksmith-2vcpu-ubuntu-2404" {
		t.Fatalf("line %+v", l)
	}
	want := map[string]string{"acme/app/CI_RUNNER": "home-ci", "acme/bots/CI_RUNNER": "home-ci", "acme/bots/BOT_RUNNER": "blacksmith-2vcpu-ubuntu-2404"}
	if fmt.Sprint(vars.values) != fmt.Sprint(want) {
		t.Fatalf("variables %v", vars.values)
	}

	// A failed collector writes nothing.
	r := result(policy.State{Registered: true})
	r.Errors = map[string]string{"github": "403"}
	l = step(t, c, 20*time.Minute, r)
	if l.Errors["write"] == "" || vars.values["acme/app/CI_RUNNER"] != "home-ci" {
		t.Fatalf("wrote despite a collector error: %+v %v", l, vars.values)
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	c, vars := newTestController(t, false)
	l := step(t, c, 0, result(policy.State{Registered: true}))
	if l.Apply || l.Routes[0].Written != nil || len(vars.values) != 0 || l.Routes[0].Provider != "blacksmith" {
		t.Fatalf("line %+v values %v", l, vars.values)
	}
	if _, err := os.Stat(c.a.appliedPath()); !os.IsNotExist(err) {
		t.Fatalf("dry run saved state: %v", err)
	}
}

func TestOnDemandQueueStallRecovery(t *testing.T) {
	type at struct {
		at    time.Duration
		s     policy.State
		label string
	}
	idle := policy.State{Online: true, Registered: true, Idle: true}
	stall := policy.State{OldestQueued: 11 * time.Minute}
	for name, steps := range map[string][]at{
		// Warm runners stay idle across checks, so the pool stays down until one is back.
		// The second check may come a little under an interval after a late first one.
		"warm pool": {
			{0, idle, "home-ci"},
			{4*time.Minute + 49*time.Second, idle, "home-ci"},
			{10 * time.Minute, stall, "blacksmith-2vcpu-ubuntu-2404"},
			{5 * time.Hour, policy.State{}, "blacksmith-2vcpu-ubuntu-2404"},
			{5*time.Hour + 5*time.Minute, idle, "home-ci"},
		},
		// Idle sightings far apart do not make a pool warm.
		"stale sighting": {
			{0, idle, "home-ci"},
			{30 * time.Minute, idle, "home-ci"},
			{35 * time.Minute, stall, "blacksmith-2vcpu-ubuntu-2404"},
			{96 * time.Minute, policy.State{}, "home-ci"},
		},
		// A warm pool still off is tried again after six hours.
		"warm pool retried": {
			{0, idle, "home-ci"},
			{5 * time.Minute, idle, "home-ci"},
			{10 * time.Minute, stall, "blacksmith-2vcpu-ubuntu-2404"},
			{5 * time.Hour, policy.State{}, "blacksmith-2vcpu-ubuntu-2404"},
			{6*time.Hour + 15*time.Minute, policy.State{}, "home-ci"},
		},
		// A per-job runner idle on a single check does not make the pool warm,
		// and a job stuck in the queue does not postpone the hourly retry.
		"per-job pool": {
			{0, idle, "home-ci"},
			{5 * time.Minute, stall, "blacksmith-2vcpu-ubuntu-2404"},
			{30 * time.Minute, stall, "blacksmith-2vcpu-ubuntu-2404"},
			{66 * time.Minute, policy.State{}, "home-ci"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := newTestController(t, false)
			c.a.cfg.SelfHostedOnDemand = true
			c.a.providers, c.a.routes = build(c.a.cfg, 2000)
			for _, s := range steps {
				if got := step(t, c, s.at, result(s.s)).Routes[0].Label; got != s.label {
					t.Fatalf("at %s: got %s", s.at, got)
				}
			}
		})
	}
}

// The order is runner, free hosted minutes, then the fallback, where jobs also wait.
func TestFallbackPoolIsTheLastResort(t *testing.T) {
	c, vars := newTestController(t, true)
	c.a.cfg.SelfHostedFallbackLabel = "spare-ci"
	c.a.cfg.HostedOnlyRepositories = []string{"hosted"}
	c.a.providers, c.a.routes = build(c.a.cfg, 2000)
	c.repos = append(c.repos, discover.Repo{Name: "acme/hosted", Vars: []string{"CI_RUNNER"}})
	online := policy.State{Online: true, Registered: true}
	observe := func(runner, fallback policy.State, used float64) collect.Result {
		return collect.Result{States: map[string]policy.State{"runner": runner, "fallback": fallback, "blacksmith": {UsedMinutes: used}, "github": {UsedMinutes: used}}}
	}
	for _, s := range []struct {
		name     string
		at       time.Duration
		r        collect.Result
		ci, only string
	}{
		{"runner online", 0, observe(online, online, 0), "home-ci", "blacksmith-2vcpu-ubuntu-2404"},
		{"hosted minutes before fallback", time.Minute, observe(policy.State{}, online, 0), "blacksmith-2vcpu-ubuntu-2404", "blacksmith-2vcpu-ubuntu-2404"},
		{"nothing else left", 30 * time.Minute, observe(policy.State{}, online, 3000), "spare-ci", "zerobill-wait"},
		{"long fallback queue", 31 * time.Minute, observe(policy.State{}, policy.State{Online: true, Registered: true, OldestQueued: 2 * time.Hour}, 3000), "spare-ci", "zerobill-wait"},
		{"between one-job runners", 33 * time.Minute, observe(policy.State{}, policy.State{}, 3000), "spare-ci", "zerobill-wait"},
		{"fallback gone, jobs wait for it", 45 * time.Minute, observe(policy.State{}, policy.State{}, 3000), "spare-ci", "zerobill-wait"},
		{"runner back", 46 * time.Minute, observe(online, online, 3000), "home-ci", "zerobill-wait"},
	} {
		l := step(t, c, s.at, s.r)
		if l.Errors != nil || vars.values["acme/app/CI_RUNNER"] != s.ci || vars.values["acme/hosted/CI_RUNNER"] != s.only {
			t.Fatalf("%s: errors %v, variables %v", s.name, l.Errors, vars.values)
		}
	}
}

func TestRecoveryTargetsOnlyPoolsThatCanRunJobs(t *testing.T) {
	c, _ := newTestController(t, true)
	c.a.cfg.SelfHostedFallbackLabel = "spare-ci"
	c.a.providers, c.a.routes = build(c.a.cfg, 2000)
	c.a.providers[0].OnDemand = true
	states := map[string]policy.State{"runner": {}, "fallback": {Online: true}, "github": {}}
	for provider, want := range map[string]bool{"runner": false, "fallback": true, "github": true} {
		label := map[string]string{"runner": "home-ci", "fallback": "spare-ci", "github": "ubuntu-latest"}[provider]
		usable, startable := c.replacement(routeLine{Provider: provider, Label: label}, states)
		if !usable || startable != want {
			t.Fatalf("%s usable %t, startable %t, want %t", provider, usable, startable, want)
		}
	}
}

// Runs leave a dead pool for any usable one, but a working pool only for hosted minutes,
// even in the moments between its one-job runners.
func TestStuckRunsOfAWorkingPoolMoveOnlyToHostedMinutes(t *testing.T) {
	for _, tt := range []struct {
		online     bool
		lastOnline time.Duration
		hostedOnly bool
	}{{true, 0, true}, {false, time.Minute, true}, {false, time.Hour, false}} {
		c, _ := newTestController(t, true)
		c.state.OnlineAt = map[string]time.Time{"runner": now.Add(-tt.lastOnline)}
		runs := c.stuck(now, map[string]policy.State{"runner": {Online: tt.online, Registered: true, OldestQueued: time.Hour}},
			collect.Result{Candidates: map[string][]collect.Run{"runner": {{Repo: "acme/app", ID: 1}}}})
		if len(runs) != 1 || runs[0].HostedOnly != tt.hostedOnly {
			t.Fatalf("%+v: %+v", tt, runs)
		}
	}
}

func TestPauseTakesTheRunnerOut(t *testing.T) {
	c, _ := newTestController(t, false)
	if err := (pauses.Set{"runner": now.Add(time.Hour)}).Save(c.a.pausePath()); err != nil {
		t.Fatal(err)
	}
	l := step(t, c, 0, result(policy.State{Online: true, Registered: true}))
	if l.Routes[0].Provider != "blacksmith" || !strings.Contains(l.Paused["runner"], "paused until") {
		t.Fatalf("line %+v", l)
	}
}

func TestNotifiesOnlyWhenTheChoiceChanges(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, string(b))
	}))
	defer srv.Close()
	c, _ := newTestController(t, false)
	c.a.cfg.Notify = srv.URL + "/topic"
	step(t, c, 0, result(policy.State{Online: true, Registered: true}))
	step(t, c, 5*time.Minute, result(policy.State{Online: true, Registered: true}))
	step(t, c, 20*time.Minute, result(policy.State{Registered: true}))
	if len(got) != 2 || !strings.HasPrefix(got[0], "zerobill: CI_RUNNER → home-ci (online); BOT_RUNNER → blacksmith") ||
		!strings.HasPrefix(got[1], "zerobill: CI_RUNNER → blacksmith-2vcpu-ubuntu-2404") || !strings.HasSuffix(got[1], "[log only]") {
		t.Fatalf("messages %q", got)
	}
}

func TestApplyNotifiesOnlyWhatItWrote(t *testing.T) {
	var got []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, string(b))
	}))
	defer hook.Close()
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer denied.Close()

	c, _ := newTestController(t, true)
	c.a.cfg.Notify = hook.URL + "/topic"
	c.writer.GH.BaseURL = denied.URL
	l := step(t, c, 0, result(policy.State{Online: true, Registered: true}))
	if len(got) != 0 || l.Errors == nil {
		t.Fatalf("notified %q although every write failed: %+v", got, l.Errors)
	}

	c, _ = newTestController(t, true)
	c.a.cfg.Notify = hook.URL + "/topic"
	step(t, c, 0, result(policy.State{Online: true, Registered: true}))
	if len(got) != 1 || strings.HasSuffix(got[0], "[log only]") {
		t.Fatalf("messages %q", got)
	}

	c.a.cfg.Notify = denied.URL + "/secret-hook"
	l = step(t, c, 20*time.Minute, result(policy.State{Registered: true}))
	if l.Errors["notify"] == "" || strings.Contains(l.Errors["notify"], "secret-hook") {
		t.Fatalf("notify error %q", l.Errors["notify"])
	}
}

func TestHealth(t *testing.T) {
	h := &heartbeat{}
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	h.mark(time.Now().Add(-time.Minute))
	if code, body := get("/healthz"); code != http.StatusOK || !strings.HasPrefix(body, "ok, last check 1m0s ago") {
		t.Fatalf("fresh: %d %q", code, body)
	}
	h.mark(time.Now().Add(-staleAfter - time.Minute))
	if code, body := get("/healthz"); code != http.StatusServiceUnavailable || !strings.Contains(body, "no check for 16m0s") {
		t.Fatalf("stale: %d %q", code, body)
	}
	if code, _ := get("/"); code != http.StatusNotFound {
		t.Fatalf("other paths: %d", code)
	}
}

func TestRender(t *testing.T) {
	a := &app{cfg: &config.Config{GitHubReservePercent: 5, BlacksmithReservePercent: 10, Owner: "acme", SelfHostedLabel: "home-ci", Blacksmith: true}}
	a.providers, a.routes = build(a.cfg, 2000)
	states := map[string]policy.State{"runner": {Online: true}, "blacksmith": {UsedMinutes: 1200}, "github": {UsedMinutes: 200}}
	found := discover.Result{Repos: []discover.Repo{{Name: "acme/app"}}, Fixed: []string{"acme/app .github/workflows/ci.yml:5: ubuntu-latest"}}
	var out bytes.Buffer
	if err := render(&out, time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC), a, nil, states, found, collect.Result{}); err != nil {
		t.Fatal(err)
	}
	// 6 of 30 days gone: Blacksmith's 1200 minutes project to 6000, past its 2700 on 14 Nov.
	if strings.Contains(out.String(), "\nBOT_RUNNER") {
		t.Fatalf("unused bot route shown: %s", out.String())
	}
	for _, want := range []string{"20% of the month", "6000 min, runs out 14 Nov", "RESERVE", "1500 min", "1700 min", "CI_RUNNER  home-ci", "fixed runner, change to ${{ vars.CI_RUNNER }}: acme/app"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestCapacityAlertsPersistAndReset(t *testing.T) {
	var messages []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "monthly free allowance") {
			messages = append(messages, string(body))
		}
	}))
	defer hook.Close()
	c, _ := newTestController(t, true)
	c.a.cfg.Notify, c.a.cfg.AlertRemainingPercent = hook.URL, 20
	r := result(policy.State{Registered: true})
	r.States["github"] = policy.State{UsedMinutes: 1600}
	r.States["blacksmith"] = policy.State{UsedMinutes: 2400}
	l := step(t, c, 0, r)
	if len(messages) != 2 || len(l.Alerts) != 2 || l.Errors != nil {
		t.Fatalf("initial: %q %+v", messages, l)
	}
	restarted, err := newController(c.a, true)
	if err != nil {
		t.Fatal(err)
	}
	restarted.repos = c.repos
	step(t, restarted, time.Minute, r)
	if len(messages) != 2 {
		t.Fatalf("restart duplicated alerts: %q", messages)
	}
	// Owner changes and the next UTC month must not inherit another allowance's warning.
	restarted.a.cfg.Owner = "other"
	restarted.repos = []discover.Repo{{Name: "other/app", Vars: []string{"CI_RUNNER"}}}
	step(t, restarted, 2*time.Minute, r)
	if len(messages) != 4 {
		t.Fatalf("owner reset: %q", messages)
	}
	step(t, restarted, 32*24*time.Hour, r)
	if len(messages) != 6 {
		t.Fatalf("month reset: %q", messages)
	}
}

func TestCapacityAlertsRetryAndReadFailures(t *testing.T) {
	sends := 0
	fail := true
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "monthly free allowance") {
			sends++
			if fail {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}
	}))
	defer hook.Close()
	c, _ := newTestController(t, true)
	c.a.cfg.Notify, c.a.cfg.AlertRemainingPercent = hook.URL, 5
	r := result(policy.State{Registered: true})
	r.States["github"] = policy.State{UsedMinutes: 1900}
	l := step(t, c, 0, r)
	if sends != 1 || l.Errors["notify capacity github"] == "" || c.state.Alerts["github"] {
		t.Fatalf("failed send: %d %+v", sends, l)
	}
	fail = false
	l = step(t, c, time.Minute, r)
	if sends != 2 || !c.state.Alerts["github"] || l.Errors != nil {
		t.Fatalf("retry: %d %+v", sends, l)
	}
	c.state.Alerts = map[string]bool{}
	r.Errors = map[string]string{"blacksmith": "unavailable"}
	l = step(t, c, 2*time.Minute, r)
	if sends != 2 || len(l.Alerts) != 0 {
		t.Fatalf("read failure sent warning: %d %+v", sends, l)
	}
	c.apply = false
	r.Errors = nil
	l = step(t, c, 3*time.Minute, r)
	if sends != 2 || len(l.Alerts) != 1 {
		t.Fatalf("preview sent capacity warning: %d %+v", sends, l)
	}
	c.a.cfg.AlertRemainingPercent = 0
	l = step(t, c, 4*time.Minute, r)
	if len(l.Alerts) != 0 {
		t.Fatalf("disabled warnings: %+v", l)
	}
}

func TestHostedOnlyExhaustionWaits(t *testing.T) {
	c, vars := newTestController(t, true)
	c.a.cfg.SelfHostedLabel = ""
	c.a.providers, c.a.routes = build(c.a.cfg, 2000)
	r := collect.Result{States: map[string]policy.State{"github": {UsedMinutes: 1800}, "blacksmith": {UsedMinutes: 2700}}}
	l := step(t, c, 0, r)
	if l.Errors != nil {
		t.Fatal(l.Errors)
	}
	for key, value := range vars.values {
		if value != config.WaitingLabel {
			t.Fatalf("%s selected paid capacity %s", key, value)
		}
	}
}

func TestConfiguredQueueTimeoutLatchesAndRecovers(t *testing.T) {
	c, _ := newTestController(t, false)
	c.a.cfg.SelfHostedOnDemand = true
	c.a.cfg.QueueTimeout = 7 * time.Minute
	c.a.cfg.CheckInterval = time.Minute
	c.a.providers, c.a.routes = build(c.a.cfg, 2000)
	if l := step(t, c, 0, result(policy.State{OldestQueued: 3 * time.Minute})); l.Routes[0].Provider != "runner" {
		t.Fatalf("queued job exceeded the default but is still within the override: %+v", l)
	}
	stall := policy.State{OldestQueued: 8 * time.Minute}
	if l := step(t, c, time.Minute, result(stall)); l.Routes[0].Provider != "blacksmith" {
		t.Fatalf("stall not detected: %+v", l)
	}
	if l := step(t, c, 2*time.Minute, result(policy.State{})); l.Routes[0].Provider != "blacksmith" {
		t.Fatalf("stall not remembered: %+v", l)
	}
	if l := step(t, c, 3*time.Minute, result(policy.State{Online: true})); l.Routes[0].Provider != "runner" || l.Routes[0].Held {
		t.Fatalf("recovery held: %+v", l)
	}
}

func TestHealthUsesConfiguredInterval(t *testing.T) {
	h := &heartbeat{staleAfter: 3 * time.Hour}
	h.mark(time.Now().Add(-time.Hour))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("hourly loop considered stale: %d", rec.Code)
	}
	h.mark(time.Now().Add(-4 * time.Hour))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("stalled loop considered healthy: %d", rec.Code)
	}
}

func TestStatusWithoutCredentials(t *testing.T) {
	t.Setenv("ZEROBILL_OWNER", "acme")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	if err := status(nil); err != nil {
		t.Fatalf("local status needs no GitHub credentials: %v", err)
	}
}

func TestLocalStatusSnapshot(t *testing.T) {
	cfg := config.Defaults()
	cfg.Owner, cfg.Blacksmith = "acme", true
	a := &app{cfg: &cfg, stateDir: t.TempDir()}
	a.providers, _ = build(&cfg, 2000)
	now := time.Date(2026, 11, 30, 23, 30, 0, 0, time.UTC)
	repos := []discover.Repo{{Vars: []string{"CI_RUNNER"}}}
	states := map[string]policy.State{"github": {UsedMinutes: 820}, "blacksmith": {UsedMinutes: 2280}}
	applied := apply.State{Routes: map[string]policy.Applied{
		"CI_RUNNER": {Owner: "other-owner", Label: "other-owner-runner"},
	}}
	if err := apply.SaveState(a.appliedPath(), applied); err != nil {
		t.Fatal(err)
	}
	if err := (&controller{a: a, repos: repos}).saveStatus(now, states, false); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, want, absent string
		at                 time.Time
	}{
		{"fresh", "720 min", "BOT_RUNNER", now.Add(time.Minute)},
		{"new month", "Unavailable", "2280 min", now.Add(30 * time.Minute)},
		{"stale", "Run zerobill status --refresh", "least used free tier", now.Add(20 * time.Minute)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := localStatus(&out, a, tt.at); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tt.want) || strings.Contains(out.String(), tt.absent) ||
				!strings.Contains(out.String(), "LAST APPLIED") || !strings.Contains(out.String(), "No assignment") || strings.Contains(out.String(), "other-owner-runner") {
				t.Fatal(out.String())
			}
		})
	}
}

func TestLocalStatusDiscardsRunnerStateAfterPrefixChange(t *testing.T) {
	cfg := config.Defaults()
	cfg.Owner, cfg.SelfHostedLabel = "acme", "home-ci"
	cfg.SelfHostedNamePrefix = "old-runner-"
	a := &app{cfg: &cfg, stateDir: t.TempDir()}
	a.providers, _ = build(&cfg, 2000)
	now := time.Now().UTC()
	states := map[string]policy.State{"runner": {Registered: true, Online: true}, "github": {}}
	if err := saveStatus(a.statusPath(), a.snapshot(now, nil, states)); err != nil {
		t.Fatal(err)
	}
	cfg.SelfHostedNamePrefix = "home-ci-runner-"
	var out bytes.Buffer
	if err := localStatus(&out, a, now); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "online") || !strings.Contains(out.String(), "Unavailable") {
		t.Fatalf("status reused old runner observation:\n%s", out.String())
	}
	if err := saveStatus(a.refreshPath(), a.snapshot(now.Add(time.Second), nil, states)); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := localStatus(&out, a, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "online") {
		t.Fatalf("status discarded refreshed runner observation:\n%s", out.String())
	}
}

func TestLocalStatusUsesFreshUsageAndControllerAssignments(t *testing.T) {
	cfg := config.Defaults()
	cfg.Owner = "acme"
	a := &app{cfg: &cfg, stateDir: t.TempDir()}
	a.providers, _ = build(&cfg, 2000)
	now := time.Now().UTC()
	repos := []discover.Repo{{Vars: []string{"CI_RUNNER"}}}
	controller := a.snapshot(now, repos, map[string]policy.State{"github": {UsedMinutes: 800}})
	controller.Incomplete = true
	controller.Applied = map[string]policy.Applied{"CI_RUNNER": {Owner: cfg.Owner, Label: githubLabel}}
	if err := saveStatus(a.statusPath(), controller); err != nil {
		t.Fatal(err)
	}
	refresh := a.snapshot(now.Add(-time.Second), nil, map[string]policy.State{"github": {UsedMinutes: 600}})
	for _, tt := range []struct {
		at   time.Time
		want string
	}{
		{now.Add(-time.Second), "1100 min"},
		{now.Add(time.Second), "1300 min"},
	} {
		refresh.Checked = tt.at
		if err := saveStatus(a.refreshPath(), refresh); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := localStatus(&out, a, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{tt.want, "CI_RUNNER  " + githubLabel, "last controller check reported problems"} {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("missing %q in %s", want, out.String())
			}
		}
	}
	controller.Checked = now.Add(-4 * cfg.CheckInterval)
	controller.Incomplete = false
	controller.Applied = nil
	if err := saveStatus(a.statusPath(), controller); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := localStatus(&out, a, now.Add(time.Second)); err != nil || strings.Contains(out.String(), "1300 free minutes left") {
		t.Fatalf("recommendation with stale controller coverage: %v\n%s", err, out.String())
	}
}

func TestLocalStatusFallsBackAfterControllerSnapshotError(t *testing.T) {
	cfg := config.Defaults()
	cfg.Owner = "acme"
	a := &app{cfg: &cfg, stateDir: t.TempDir()}
	a.providers, _ = build(&cfg, 2000)
	now := time.Now().UTC()
	if err := os.WriteFile(a.statusPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	refresh := a.snapshot(now, nil, map[string]policy.State{"github": {UsedMinutes: 600}})
	if err := saveStatus(a.refreshPath(), refresh); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := localStatus(&out, a, now); err != nil || !strings.Contains(out.String(), "1300 min") ||
		!strings.Contains(out.String(), "Controller assignments unavailable") {
		t.Fatalf("refresh fallback: %v\n%s", err, out.String())
	}
}

func TestOwnedRecoveryObservedWhenRouteWorkFails(t *testing.T) {
	for _, kind := range []string{"provider read", "total discovery", "partial discovery", "variable write"} {
		t.Run(kind, func(t *testing.T) {
			c, vars := newTestController(t, true)
			var checked, posts int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.Contains(r.URL.Path, "/actions/runs/") && r.Method == http.MethodPost:
					posts++
					w.WriteHeader(http.StatusAccepted)
				case strings.HasSuffix(r.URL.Path, "/actions/runs/42"):
					checked++
					fmt.Fprint(w, `{"status":"completed","conclusion":"success","run_attempt":2}`)
				case strings.HasSuffix(r.URL.Path, "/actions/runs/43"):
					checked++
					fmt.Fprint(w, `{"status":"completed","conclusion":"cancelled","run_attempt":1}`)
				case strings.HasSuffix(r.URL.Path, "/attempts/1/jobs"):
					fmt.Fprint(w, `{"total_count":1,"jobs":[{"name":"build","id":10,"status":"completed","conclusion":"cancelled","labels":["home-ci"]}]}`)
				case kind == "variable write" && strings.Contains(r.URL.Path, "/acme/app/actions/variables"):
					w.WriteHeader(http.StatusBadGateway)
				default:
					vars.ServeHTTP(w, r)
				}
			}))
			defer server.Close()
			c.a.gh.BaseURL = server.URL
			c.state.Cancelled = map[string]apply.Moved{}
			for _, id := range []int64{42, 43} {
				k := fmt.Sprintf("acme/app#%d", id)
				c.state.Cancelled[k] = apply.Moved{
					Run: collect.Run{Repo: "acme/app", ID: id, Attempt: 1, Label: "home-ci"},
					At:  now, Jobs: []apply.MigratedJob{{ID: 10, Name: "build", Variable: "CI_RUNNER", Label: blacksmithLabel}},
				}
			}
			r := result(policy.State{Registered: true})
			switch kind {
			case "provider read":
				r.Errors = map[string]string{"github": "quota read failed"}
			case "total discovery":
				c.discoverErr = "repository listing failed"
			case "partial discovery":
				c.repos = c.repos[1:]
				c.workflowErrors = []string{"acme/app: workflow read failed"}
			}
			l := step(t, c, time.Minute, r)
			if checked != 2 || posts != 0 || len(c.state.Rerun) != 1 || l.Recovery["acme/app#43"] == "" {
				t.Fatalf("reads=%d posts=%d log=%+v state=%+v", checked, posts, l, c.state)
			}
		})
	}
}

func TestInterruptedDiscoveryPreventsApply(t *testing.T) {
	c, vars := newTestController(t, true)
	c.foundAt = now.Add(-time.Hour)
	c.discoverErr = "workflow discovery failed"
	l := step(t, c, 0, result(policy.State{Registered: true, Online: true}))
	if l.Errors["discover"] == "" || l.Errors["write"] == "" || len(vars.values) != 0 {
		t.Fatalf("discovery failure did not block apply: %+v, %v", l, vars.values)
	}
}

func TestLocalStatusRecognizesHostedVMOnlyWorkflows(t *testing.T) {
	cfg := config.Defaults()
	cfg.Owner = "acme"
	a := &app{cfg: &cfg, stateDir: t.TempDir()}
	a.providers, _ = build(&cfg, 2000)
	now := time.Now().UTC()
	repos := []discover.Repo{{Vars: []string{discover.HostedVMRunner}}}
	snapshot := a.snapshot(now, repos, map[string]policy.State{"github": {}})
	if err := saveStatus(a.statusPath(), snapshot); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := localStatus(&out, a, now); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, discover.HostedVMRunner) ||
		strings.Contains(got, "No connected workflows") || strings.Contains(got, "status --refresh") {
		t.Fatalf("unexpected status:\n%s", got)
	}
}

func TestFallbackOnlyRepositoryFromDiscoveryToStatus(t *testing.T) {
	c, vars := newTestController(t, true)
	c.a.cfg.SelfHostedFallbackLabel = "spare-ci"
	c.a.cfg.FallbackOnlyRepositories = []string{"example-infra", "example-missing"}
	c.a.cfg.HostedOnlyRepositories = []string{"example-app"}
	c.a.providers, c.a.routes = build(c.a.cfg, 2000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/contents/.github/workflows"):
			fmt.Fprint(w, `[{"name":"ci.yml","path":".github/workflows/ci.yml","type":"file","sha":"workflow"}]`)
		case strings.HasSuffix(r.URL.Path, "/contents/.github/workflows/ci.yml"):
			workflow := "jobs:\n  build:\n    runs-on: ${{ vars.CI_RUNNER }}\n"
			if strings.Contains(r.URL.Path, "/Example-Infra/") {
				workflow += "  bot:\n    runs-on: ${{ vars.BOT_RUNNER }}\n  vm:\n    runs-on: ${{ vars.HOSTED_VM_RUNNER }}\n"
			}
			fmt.Fprintf(w, `{"encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(workflow)))
		case strings.Contains(r.URL.Path, "/actions/variables"):
			vars.ServeHTTP(w, r)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	c.a.gh.BaseURL = srv.URL
	c, err := newController(c.a, true)
	if err != nil {
		t.Fatal(err)
	}
	found, err := c.scanner.Scan(c.a.gh, []github.Repo{
		{Name: "acme/Example-Infra", Private: true},
		{Name: "acme/example-app", Private: true},
		{Name: "acme/example-shared", Private: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.updateDiscovery(now, found, nil)

	r := result(policy.State{Online: true, Registered: true})
	r.States["fallback"] = policy.State{Online: true, Registered: true}
	var live bytes.Buffer
	if err := render(&live, now, c.a, nil, r.States, found, r); err != nil {
		t.Fatal(err)
	}
	if err := saveStatus(c.a.refreshPath(), c.a.snapshot(now, found.Repos, r.States)); err != nil {
		t.Fatal(err)
	}
	var cached bytes.Buffer
	if err := localStatus(&cached, c.a, now); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{live.String(), cached.String()} {
		row := slices.IndexFunc(strings.Split(out, "\n"), func(line string) bool {
			return strings.HasPrefix(line, "acme/example-infra/CI_RUNNER") && strings.Contains(line, "spare-ci")
		})
		if row < 0 || strings.Contains(out, "\nacme/example-missing/CI_RUNNER  ") {
			t.Fatalf("unexpected status:\n%s", out)
		}
	}

	l := step(t, c, 0, r)
	want := map[string]string{
		"acme/Example-Infra/CI_RUNNER":        "spare-ci",
		"acme/Example-Infra/BOT_RUNNER":       blacksmithLabel,
		"acme/Example-Infra/HOSTED_VM_RUNNER": blacksmithLabel,
		"acme/example-app/CI_RUNNER":          blacksmithLabel,
		"acme/example-shared/CI_RUNNER":       "home-ci",
	}
	if len(l.Errors) != 0 || !slices.Equal(l.Routes[0].Written, []string{"acme/example-shared"}) ||
		fmt.Sprint(vars.values) != fmt.Sprint(want) ||
		!slices.Contains(l.Warnings, "acme/example-missing/CI_RUNNER has no discovered workflow caller") {
		t.Fatalf("routes %+v, warnings %v, errors %v, variables %v", l.Routes, l.Warnings, l.Errors, vars.values)
	}

	r.States["fallback"] = policy.State{Registered: true}
	step(t, c, 15*time.Minute, r)
	if got := vars.values["acme/Example-Infra/CI_RUNNER"]; got != "spare-ci" {
		t.Fatalf("offline route = %q, want spare-ci", got)
	}
	if err := (pauses.Set{"fallback": {}}).Save(c.a.pausePath()); err != nil {
		t.Fatal(err)
	}
	step(t, c, 16*time.Minute, r)
	want["acme/Example-Infra/CI_RUNNER"] = config.WaitingLabel
	if fmt.Sprint(vars.values) != fmt.Sprint(want) {
		t.Fatalf("paused fallback: variables %v, want %v", vars.values, want)
	}
}

func TestOwnerIsolationOnFailureAndRestart(t *testing.T) {
	healthy, hv := newTestController(t, true)
	failed, fv := newTestController(t, true)
	failed.a.cfg.Owner = "second"
	var deliveries []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveries = append(deliveries, r.URL.Path)
	}))
	defer hook.Close()
	healthy.a.cfg.Notify = hook.URL + "/healthy"
	failed.a.cfg.Notify = hook.URL + "/failed"
	failed.repos = []discover.Repo{{Name: "second/app", Vars: []string{"CI_RUNNER"}}}
	bad := result(policy.State{Registered: true})
	bad.Errors = map[string]string{"github": "403"}
	if step(t, failed, 0, bad).Errors["write"] == "" || len(fv.values) != 0 {
		t.Fatal("failed owner wrote variables")
	}
	good := result(policy.State{Online: true, Registered: true})
	if step(t, healthy, 0, good).Errors != nil || hv.values["acme/app/CI_RUNNER"] != "home-ci" {
		t.Fatal("healthy owner stalled")
	}
	failed.repos = healthy.repos
	unexpected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected GitHub read %s", r.URL.Path)
	}))
	defer unexpected.Close()
	failed.a.gh.BaseURL = unexpected.URL
	failed.a.col = &collect.Collector{Owner: "second", GH: failed.a.gh}
	if err := failed.check(io.Discard, now); err == nil || len(fv.values) != 0 {
		t.Fatal("accepted foreign inventory")
	}
	if !slices.Equal(deliveries, []string{"/healthy"}) {
		t.Fatalf("unexpected owner notifications %v", deliveries)
	}
	for _, rerun := range []bool{false, true} {
		moves := map[string]apply.Moved{"acme/app#1": {Run: collect.Run{Repo: "acme/app", ID: 1, Attempt: 1}}}
		st := apply.State{Cancelled: moves}
		if rerun {
			st = apply.State{Rerun: moves}
		}
		if err := apply.SaveState(failed.a.appliedPath(), st); err != nil {
			t.Fatal(err)
		}
		if _, err := newController(failed.a, true); err == nil {
			t.Fatal("accepted foreign journal")
		}
		if _, err := newController(healthy.a, true); err != nil {
			t.Fatal(err)
		}
	}
}
