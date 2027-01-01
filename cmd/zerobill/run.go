package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/morhaf-ko/zerobill/internal/apply"
	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/config"
	dynamic "github.com/morhaf-ko/zerobill/internal/controller"
	"github.com/morhaf-ko/zerobill/internal/discover"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/notify"
	pauses "github.com/morhaf-ko/zerobill/internal/pause"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

const (
	// awaitingDiscovery is the expected read failure of a controller's first check.
	awaitingDiscovery = "waiting for initial workflow discovery"
	// rediscover is how often run rescans workflows; every interval would spend
	// the API rate limit on large organizations.
	rediscover = time.Hour
)

func run(args []string) error {
	write, variablesOnly, healthAddr := false, false, ""
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--apply":
			write = true
		case args[i] == "--apply-hosted-variables":
			variablesOnly = true
		case args[i] == "--health":
			if i+1 == len(args) || args[i+1] == "" {
				return errors.New("--health needs an address, such as :8080")
			}
			i++
			healthAddr = args[i]
		default:
			return fmt.Errorf("unknown argument %q; run takes --apply or --apply-hosted-variables and --health ADDRESS", args[i])
		}
	}
	if write && variablesOnly {
		return errors.New("choose only one apply mode")
	}
	token := strings.TrimSpace(os.Getenv("ZEROBILL_VARIABLES_TOKEN"))
	if variablesOnly && token == "" {
		return errors.New("--apply-hosted-variables requires ZEROBILL_VARIABLES_TOKEN")
	}
	if write || variablesOnly {
		stateDir, err := config.StateDir()
		if err != nil {
			return err
		}
		lock, err := lockState(stateDir)
		if err != nil {
			return err
		}
		defer lock.Close()
	}
	var requests requestLog
	defer requests.flushOnSignal(os.Stderr)()
	a, err := load(&requests, nil)
	if err != nil {
		return err
	}
	a.gh.EnableBackoff()
	a.gh.EnableConditionalReads()
	c, err := newController(a, write || variablesOnly)
	if err != nil {
		return err
	}
	if variablesOnly {
		if !a.hostedFirst() || len(c.state.Cancelled)+len(c.state.Rerun) > 0 {
			return errors.New("--apply-hosted-variables needs hosted-first enrollment and no recovery journal")
		}
		c.variables = github.New(token).WithoutRedirects()
	}
	beat := &heartbeat{staleAfter: max(3*a.cfg.CheckInterval, staleAfter)}
	beat.mark(time.Now())
	if healthAddr != "" {
		// Bind before the first check, so a bad address fails before anything is written.
		ln, err := net.Listen("tcp", healthAddr)
		if err != nil {
			return fmt.Errorf("--health: %w", err)
		}
		srv := &http.Server{Handler: beat, ReadHeaderTimeout: 5 * time.Second}
		go func() {
			// A failed probe endpoint must not stop routing.
			fmt.Fprintln(os.Stderr, "zerobill: health:", srv.Serve(ln))
		}()
	}
	tick := time.NewTicker(a.cfg.CheckInterval)
	defer tick.Stop()
	for {
		if err := c.check(os.Stdout, time.Now().UTC()); err != nil {
			return err
		}
		beat.mark(time.Now())
		requests.flush(os.Stderr)
		<-tick.C
	}
}

// heartbeat answers /healthz with whether the loop finished a check recently.
// It reports the loop, not GitHub: a GitHub outage is logged, and restarting
// zerobill would not fix it.
type heartbeat struct {
	last       atomic.Int64
	staleAfter time.Duration
}

// staleAfter allows a slow first check, such as a cold month of Blacksmith jobs.
const staleAfter = 3 * config.DefaultCheckInterval

func (h *heartbeat) mark(t time.Time) { h.last.Store(t.UnixNano()) }

func (h *heartbeat) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/healthz" {
		http.NotFound(w, r)
		return
	}
	since := time.Since(time.Unix(0, h.last.Load())).Round(time.Second)
	limit := h.staleAfter
	if limit == 0 {
		limit = staleAfter
	}
	if since > limit {
		http.Error(w, fmt.Sprintf("no check for %s", since), http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintf(w, "ok, last check %s ago\n", since)
}

func names(repos []discover.Repo) []string {
	out := make([]string, len(repos))
	for i, r := range repos {
		out[i] = r.Name
	}
	return out
}

// controller decides each interval and, with apply set, writes the decision.
type controller struct {
	a              *app
	apply          bool
	writer         *apply.Writer
	variables      *github.Client
	state          apply.State
	repos          []discover.Repo
	discoverErr    string
	workflowErrors []string
	coverage       discoveryCoverage
	lastCheck      time.Time
	foundAt        time.Time
	scanner        discover.Scanner
	// refused says why a hosted-first repository gets no CI_RUNNER write this check.
	refused map[string]string
}

func newController(a *app, write bool) (*controller, error) {
	st, err := apply.LoadState(a.appliedPath())
	if err != nil {
		return nil, err
	}
	for _, journal := range []map[string]apply.Moved{st.Cancelled, st.Rerun} {
		for _, move := range journal {
			if !github.InOwnerScope(a.cfg.Owner, move.Repo) {
				return nil, errors.New("recovery journal outside configured owner; check XDG_STATE_HOME")
			}
		}
	}
	for repo := range st.HostedVariables {
		if !github.InOwnerScope(a.cfg.Owner, repo) {
			return nil, errors.New("hosted-first record outside configured owner; check XDG_STATE_HOME")
		}
	}
	c := &controller{a: a, apply: write, state: st}
	if write {
		if a.col != nil {
			a.col.Cache = nil
		}
		c.writer = &apply.Writer{GH: a.gh}
		c.writer.Admit = c.admit
		c.writer.Keep = func(r collect.Run) bool { return c.poolLabel(r.Label) }
		for _, p := range a.providers {
			if p.Kind == policy.SelfHosted {
				c.writer.SelfHosted = append(c.writer.SelfHosted, p.Label)
			}
		}
		// A rerun sent to the pool before a rollback still completes its journal.
		c.writer.SelfHosted = append(c.writer.SelfHosted, slices.Sorted(maps.Keys(st.PoolLabels))...)
	}
	return c, nil
}

func (c *controller) check(w io.Writer, now time.Time) error {
	for _, repo := range c.repos {
		if !github.InOwnerScope(c.a.cfg.Owner, repo.Name) {
			return errors.New("repository outside configured owner")
		}
	}
	interval := c.a.cfg.CheckInterval
	if interval == 0 {
		interval = config.DefaultCheckInterval
	}
	ctx, cancel := context.WithTimeout(context.Background(), interval)
	defer cancel()
	gh := c.a.gh.WithContext(ctx)
	collector := *c.a.col
	collector.GH = gh
	if c.a.hostedFirst() {
		path := "/user"
		if c.a.org {
			path = "/orgs/" + c.a.cfg.Owner
		}
		var account struct {
			Login string
			Plan  struct{ Name string }
		}
		if err := gh.Get(path, &account); err != nil || (!c.a.org && !strings.EqualFold(account.Login, c.a.cfg.Owner)) {
			account.Plan.Name = ""
		}
		collector.PlanUnknown = !ownAllowance(account.Plan.Name)
		c.a.providers, c.a.routes = build(c.a.cfg, includedMinutes(account.Plan.Name))
	}
	collector.Repositories = names(c.repos)
	collector.Reads = collect.NewQueueReads()
	collector.Inventory = sync.OnceValues(func() ([]github.Repo, error) {
		return gh.Repos(c.a.cfg.Owner, c.a.org)
	})
	providers := c.a.providers
	if c.foundAt.IsZero() {
		if c.discoverErr == "" {
			c.discoverErr = awaitingDiscovery
		}
		// Discovery supplies the repository set before the first routing decision.
		providers = nil
		for _, provider := range c.a.providers {
			if provider.Kind == policy.SelfHosted {
				providers = append(providers, provider)
			}
		}
	}
	if c.writer != nil {
		utc := now.UTC()
		nextMonth := time.Date(utc.Year(), utc.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		writeCtx, cancelWrites := context.WithTimeout(ctx, nextMonth.Sub(now))
		defer cancelWrites()
		c.writer.GH = cmp.Or(c.variables, gh).WithContext(writeCtx)
	}
	result := collector.Observe(providers)
	c.refused = c.a.refusals(&collector, c.repos)
	if err := c.step(w, now, result, collector.Waiting); err != nil {
		return err
	}
	if (c.foundAt.IsZero() || now.Sub(c.foundAt) >= rediscover) && ctx.Err() == nil {
		repos, err := collector.Inventory()
		var found discover.Result
		if err == nil {
			found, err = c.scanner.Scan(gh, repos)
		}
		c.updateDiscovery(now, found, err)
	}
	return nil
}

func (c *controller) updateDiscovery(now time.Time, found discover.Result, err error) {
	c.discoverErr = ""
	c.workflowErrors = found.Errors
	c.coverage = discoveryCoverage{Private: found.PrivateRepos, Scanned: found.Scanned, Failed: len(found.Errors), CheckedAt: now}
	switch {
	case err != nil:
		c.coverage.State = "incomplete"
		c.discoverErr = err.Error()
		return
	case len(found.Errors) > 0:
		c.coverage.State = "partial"
	default:
		c.coverage.State = "complete"
	}
	if c.writer != nil {
		next := make(map[string]discover.Repo, len(found.Repos))
		for _, repo := range found.Repos {
			next[repo.Name] = repo
		}
		for _, repo := range c.repos {
			for _, variable := range repo.Vars {
				if !reads(next[repo.Name], variable) {
					c.writer.Forget(repo.Name, variable)
				}
			}
		}
	}
	c.repos, c.foundAt = found.Repos, now
}

// line is one run log entry.
type line struct {
	Time         time.Time           `json:"time"`
	Apply        bool                `json:"apply"`
	Routes       []routeLine         `json:"routes"`
	Observed     map[string]observed `json:"observed"`
	Discovery    *discoveryCoverage  `json:"discovery,omitempty"`
	DelayedBy    string              `json:"check_delayed_by,omitempty"`
	Repositories int                 `json:"repositories"`
	Paused       map[string]string   `json:"paused,omitempty"`
	Errors       map[string]string   `json:"errors,omitempty"`
	Warnings     []string            `json:"warnings,omitempty"`
	Alerts       []capacityAlert     `json:"alerts,omitempty"`
	// Cancelled and Rerun list runs moved off a down runner, as owner/name#id.
	Cancelled []string          `json:"cancelled,omitempty"`
	Rerun     []string          `json:"rerun,omitempty"`
	Forced    []string          `json:"force_cancel_requested,omitempty"`
	Recovery  map[string]string `json:"recovery,omitempty"`
	// Hosted lists hosted-first jobs left on hosted labels, as owner/name#id job.
	Hosted map[string]string `json:"hosted_runs,omitempty"`
}

type discoveryCoverage struct {
	State     string    `json:"state"`
	CheckedAt time.Time `json:"checked_at"`
	Private   int       `json:"private_repositories"`
	Scanned   int       `json:"scanned"`
	Failed    int       `json:"failed"`
}

type routeLine struct {
	Variable   string `json:"variable"`
	Repository string `json:"repository,omitempty"`
	Provider   string `json:"provider"`
	Label      string `json:"label"`
	Reason     string `json:"reason"`
	Held       bool   `json:"held,omitempty"`
	// Written lists repositories whose variable changed; null without --apply.
	Written []string          `json:"written"`
	Failed  map[string]string `json:"failed,omitempty"`
}

// observed is one provider's state in a log line.
type observed struct {
	Online      *bool   `json:"online,omitempty"`
	UsedMinutes float64 `json:"used_minutes,omitempty"`
	// ClaimedMinutes is what hosted-first routes deduct on top of UsedMinutes;
	// absent when nothing was accounted.
	ClaimedMinutes *float64                  `json:"claimed_minutes,omitempty"`
	Queue          *collect.QueueDiagnostics `json:"queue,omitempty"`
	OldestQueued   string                    `json:"oldest_queued,omitempty"`
}

func (c *controller) step(w io.Writer, now time.Time, r collect.Result, scanWaiting func([]string) ([]collect.Run, error)) error {
	l := line{Time: now, Apply: c.apply, Observed: map[string]observed{}, Repositories: len(c.repos), Errors: map[string]string{}}
	if c.coverage.State != "" {
		l.Discovery = &c.coverage
		if c.coverage.State == "complete" {
			l.Warnings = c.a.routingWarnings(c.repos)
		}
	}
	interval := c.a.cfg.CheckInterval
	if interval == 0 {
		interval = config.DefaultCheckInterval
	}
	if late := now.Sub(c.lastCheck) - interval; !c.lastCheck.IsZero() && late >= time.Second {
		l.DelayedBy = late.Round(time.Second).String()
	}
	c.lastCheck = now
	for k, v := range r.Errors {
		l.Errors[k] = v
	}
	if c.discoverErr != "" {
		l.Errors["discover"] = c.discoverErr
	}
	states := adjust(c.a, &c.state, now, r.States, l.Errors)
	for _, p := range c.a.providers {
		s, ok := states[p.Name]
		if !ok {
			continue
		}
		o := observed{UsedMinutes: s.UsedMinutes}
		if s.Claims != nil {
			o.ClaimedMinutes = &s.Claims.Minutes
		}
		// Nothing is read about the dynamic pool.
		if p.Kind == policy.SelfHosted && p.Name != "shared" {
			o.Online = &s.Online
			if queue, ok := r.Queues[p.Name]; ok {
				o.Queue = &queue
			}
			if s.OldestQueued > 0 {
				o.OldestQueued = s.OldestQueued.Round(time.Second).String()
			}
		}
		l.Observed[p.Name] = o
		if s.Paused != "" {
			if l.Paused == nil {
				l.Paused = map[string]string{}
			}
			l.Paused[p.Name] = s.Paused
		}
	}
	if c.state.Routes == nil {
		c.state.Routes = map[string]policy.Applied{}
	}
	if c.apply {
		c.rememberPool(&l)
	}
	// An interval with a failed read writes nothing, so a transient error cannot
	// move jobs onto a metered provider.
	readsOK := len(l.Errors) == 0
	write := c.apply && readsOK
	if c.apply && !write {
		l.Errors["write"] = "skipped: a read failed"
	}
	for _, repo := range slices.Sorted(maps.Keys(c.refused)) {
		l.Warnings = append(l.Warnings, fmt.Sprintf("%s: hosted-first refused, CI_RUNNER left as it is: %s", repo, c.refused[repo]))
	}
	targets := apply.Targets{}
	stuck := c.stuck(now, states, r)
	recovery := make(map[string]bool)
	for _, run := range stuck {
		recovery[run.Repo] = true
	}
	for _, run := range c.state.Cancelled {
		recovery[run.Repo] = true
	}
	rerunTargets := apply.Targets{}
	var changes []string
	for _, rt := range c.a.routes {
		if c.variables != nil && (rt.Variable != "CI_RUNNER" || !c.a.enrolled(rt.Repository)) {
			continue
		}
		applied := c.state.Routes[rt.Key()]
		d, held := policy.Hold(policy.Decide(rt, states), applied, rt, states, now)
		rl := routeLine{Variable: rt.Variable, Repository: rt.Repository, Provider: d.Provider, Label: d.Label, Reason: d.Reason, Held: held}
		// Without --apply the decision counts as applied in memory, so the log
		// shows the holds a real run would make.
		took := !c.apply && readsOK
		if write {
			usable, startable := c.replacement(rl, states)
			rl.Written = []string{}
			for _, repo := range c.repos {
				if !c.a.routeApplies(rt, repo) {
					continue
				}
				if why := c.refused[repo.Name]; why != "" && rt.Variable == "CI_RUNNER" {
					if rl.Failed == nil {
						rl.Failed = map[string]string{}
					}
					rl.Failed[repo.Name] = "refused: " + why
					l.Errors["write "+repo.Name+"/"+rt.Variable] = rl.Failed[repo.Name]
					continue
				}
				changed, err := c.reconcile(&l, repo.Name, rt.Variable, d.Label, now, recovery[repo.Name])
				if err != nil {
					if rl.Failed == nil {
						rl.Failed = map[string]string{}
					}
					rl.Failed[repo.Name] = err.Error()
					l.Errors["write "+repo.Name+"/"+rt.Variable] = err.Error()
					continue
				}
				if targets[repo.Name] == nil {
					targets[repo.Name] = map[string]string{}
				}
				targets[repo.Name][rt.Variable] = ""
				if startable {
					targets[repo.Name][rt.Variable] = d.Label
				}
				if rerunTargets[repo.Name] == nil {
					rerunTargets[repo.Name] = map[string]string{}
				}
				rerunTargets[repo.Name][rt.Variable] = ""
				if usable {
					rerunTargets[repo.Name][rt.Variable] = d.Label
				}
				// A partial write still moves jobs, so it starts the hold.
				took = true
				if changed {
					rl.Written = append(rl.Written, repo.Name)
				}
			}
		}
		if took {
			if d.Label != applied.Label || d.Provider != applied.Provider {
				applied = policy.Applied{Provider: d.Provider, Label: d.Label, Since: now}
				destination := rt.Variable
				if rt.Repository != "" {
					destination = "repository-specific " + rt.Variable
				}
				changes = append(changes, fmt.Sprintf("%s → %s (%s)", destination, d.Label, d.Reason))
			}
			if write {
				applied.Owner = c.a.cfg.Owner
			}
			c.state.Routes[rt.Key()] = applied
		}
		if c.apply && c.discoverErr != awaitingDiscovery && c.a.enrolled(rt.Repository) {
			unverified := c.state.HostedVariables[rt.Repository].Unverified
			c.warnStale(&l, rt.Key(), c.state.Routes[rt.Key()], unverified, !readsOK || len(rl.Failed) > 0)
		}
		l.Routes = append(l.Routes, rl)
	}
	if write && c.variables == nil && scanWaiting != nil {
		var repos []string
		for _, repo := range c.repos {
			if slices.ContainsFunc(slices.Collect(maps.Values(targets[repo.Name])), func(label string) bool { return label != "" }) {
				repos = append(repos, repo.Name)
			}
		}
		if len(repos) != 0 {
			runs, err := scanWaiting(repos)
			if err != nil {
				l.Warnings = append(l.Warnings, "waiting recovery: "+err.Error())
			} else {
				stuck = append(stuck, runs...)
			}
		}
	}
	if c.apply && c.variables == nil {
		checkpoint := func() error { return apply.SaveState(c.a.appliedPath(), c.state) }
		moves, err := c.writer.Move(&c.state, stuck, targets, rerunTargets, now, checkpoint)
		l.Cancelled, l.Forced, l.Rerun, l.Recovery = moves.Cancelled, moves.Forced, moves.Rerun, moves.Recovery
		if err != nil {
			l.Errors["move"] = err.Error()
		}
	}
	attention := false
	for k, m := range c.state.Cancelled {
		if l.Recovery == nil {
			l.Recovery = map[string]string{}
		}
		if !m.NeedsAttention() {
			if _, exists := l.Recovery[k]; !exists {
				l.Recovery[k] = fmt.Sprintf("attempt %d: %s", m.Attempt, m.PendingStatus())
			}
			continue
		}
		attention = true
		message := fmt.Sprintf("zerobill: recovery needs attention: https://github.com/%s/actions/runs/%d attempt %d: %s", m.Repo, m.ID, m.Attempt, m.Problem)
		l.Recovery[k] = message
		if write && !m.Alerted && c.a.cfg.Notify != "" {
			if err := notify.Send(c.a.cfg.Notify, message); err != nil {
				l.Errors["notify recovery "+k] = err.Error()
			} else {
				m.Alerted = true
				c.state.Cancelled[k] = m
			}
		}
	}
	if c.apply && c.discoverErr != awaitingDiscovery {
		c.reportRollbacks(&l, write)
	}
	if len(changes) > 0 && c.a.cfg.Notify != "" && (c.apply || !c.a.hostedFirst()) {
		msg := "zerobill: " + strings.Join(changes, "; ")
		if !c.apply {
			msg += " [log only]"
		}
		if err := notify.Send(c.a.cfg.Notify, msg); err != nil {
			l.Errors["notify"] = err.Error()
		}
	}
	c.reportHosted(&l, now, states, r.Hosted)
	// Low-capacity warnings need complete reads; failed sends remain eligible next check.
	if readsOK {
		l.Alerts = c.capacityAlerts(now, states)
		if c.apply && c.a.cfg.Notify != "" {
			for _, alert := range l.Alerts {
				if c.state.Alerts[alert.Provider] {
					continue
				}
				if err := notify.Send(c.a.cfg.Notify, alert.Message); err != nil {
					l.Errors["notify capacity "+alert.Provider] = err.Error()
				} else {
					c.state.Alerts[alert.Provider] = true
				}
			}
		}
	}
	if c.apply {
		if err := apply.SaveState(c.a.appliedPath(), c.state); err != nil {
			l.Errors["state"] = err.Error()
		}
	}
	if len(c.workflowErrors) > 0 {
		l.Errors["workflows"] = strings.Join(c.workflowErrors, "; ")
	}
	if c.apply {
		if err := c.saveStatus(now, states, len(l.Errors) > 0 || attention); err != nil {
			l.Errors["status"] = err.Error()
		}
	}
	if len(l.Errors) == 0 {
		l.Errors = nil
	}
	return json.NewEncoder(w).Encode(l)
}

// reconcile writes one route's variable. A write to a hosted-first repository, and
// the first one after it leaves the list, succeed only once a fresh read returns
// the label: GitHub accepting the request is not that evidence.
//
// A repository that left the list resumes the usual route. Restoring the value
// recorded before hosted-first is separate: ZeroBill never writes it, and only
// reads whether it is back.
func (c *controller) reconcile(l *line, repo, variable, label string, now time.Time, force bool) (bool, error) {
	key := strings.ToLower(repo)
	record, recorded := c.state.HostedVariables[key]
	enrolled := variable == "CI_RUNNER" && c.a.enrolled(repo)
	leaving := variable == "CI_RUNNER" && !enrolled && recorded && !(record.Resumed && record.Restored)
	if !enrolled && !leaving {
		return c.writer.Reconcile(repo, variable, label, now, force)
	}
	if enrolled {
		// The value to roll back to is saved before the first write replaces it, and
		// only a verified restoration lets a later enrollment replace it.
		if !recorded || record.Restored {
			previous, err := c.writer.Read(repo, variable)
			if err == nil {
				if c.state.HostedVariables == nil {
					c.state.HostedVariables = map[string]apply.HostedVariable{}
				}
				c.state.HostedVariables[key] = apply.HostedVariable{Previous: previous}
				if err = apply.SaveState(c.a.appliedPath(), c.state); err != nil {
					if recorded {
						c.state.HostedVariables[key] = record
					} else {
						delete(c.state.HostedVariables, key)
					}
				}
			}
			if err != nil {
				return false, fmt.Errorf("nothing written, the current value is not recorded: %w", err)
			}
			record = c.state.HostedVariables[key]
		}
		record.Resumed, record.Restored, record.Notified = false, false, ""
	} else if record.Resumed {
		// Read before writing, so a value restored by hand is seen before the usual
		// route replaces it. Until the route has resumed, the value is hosted-first's.
		if c.restored(l, key, record) {
			record.Restored = true
			l.Warnings = append(l.Warnings, fmt.Sprintf("%s: CI_RUNNER read back as recorded before hosted-first; run keeps writing the usual route, %s", repo, label))
		}
	}
	verify := leaving && !record.Resumed
	changed, err := c.writer.Reconcile(repo, variable, label, now, force)
	if err == nil && (verify || enrolled && (changed || record.Unverified != "")) {
		if err = c.writer.Verify(repo, variable, label); err != nil {
			err = fmt.Errorf("write not verified: %w", err)
		}
	}
	record.Unverified = ""
	switch {
	case err != nil && (enrolled || verify):
		record.Unverified = label
	case err == nil && verify:
		record.Resumed = true
		if record.Previous != nil && *record.Previous == label {
			record.Restored = true
		}
	}
	c.state.HostedVariables[key] = record
	return changed, err
}

// restored reports whether fresh reads find CI_RUNNER as record.Previous left it.
func (c *controller) restored(l *line, repo string, record apply.HostedVariable) bool {
	current, err := c.writer.Read(repo, "CI_RUNNER")
	if err != nil {
		l.Warnings = append(l.Warnings, fmt.Sprintf("%s: cannot check the restoration: %v", repo, err))
		return false
	}
	if current == nil || record.Previous == nil {
		return current == nil && record.Previous == nil
	}
	return *current == *record.Previous
}

// reportRollbacks warns about every repository that left the hosted-first list
// until the usual route is confirmed and the recorded value has been seen again,
// and sends each of the two warnings once.
func (c *controller) reportRollbacks(l *line, write bool) {
	for _, key := range slices.Sorted(maps.Keys(c.state.HostedVariables)) {
		record := c.state.HostedVariables[key]
		if c.a.enrolled(key) {
			continue
		}
		// Without a workflow that reads it ZeroBill writes nothing, so reconcile
		// never looks for the recorded value.
		managed := slices.ContainsFunc(c.repos, func(repo discover.Repo) bool {
			return strings.EqualFold(repo.Name, key) && reads(repo, "CI_RUNNER")
		})
		if !managed && !record.Restored && write && c.coverage.State == "complete" {
			record.Restored = c.restored(l, key, record)
		}
		var message string
		switch {
		case managed && !record.Resumed:
			message = key + ": hosted-first rollback not verified, CI_RUNNER may still hold the pool or a hosted label"
		case record.Restored:
		case record.Previous == nil:
			message = key + ": hosted-first exact restoration pending: there was no CI_RUNNER before. ZeroBill does not delete it; keep it while a workflow reads it (docs/reference.md, Restoring a recorded value)"
		default:
			message = key + ": hosted-first exact restoration pending: CI_RUNNER has not been read back as the value under hosted_variables in applied.json. ZeroBill does not write that value; check that it is safe before restoring it with run stopped (docs/reference.md, Restoring a recorded value)"
		}
		if message == "" {
			record.Notified = ""
		} else {
			l.Warnings = append(l.Warnings, message)
			if c.a.cfg.Notify != "" && record.Notified != message {
				if err := notify.Send(c.a.cfg.Notify, "zerobill: "+message); err != nil {
					l.Errors["notify rollback "+key] = err.Error()
				} else {
					record.Notified = message
				}
			}
		}
		c.state.HostedVariables[key] = record
	}
}

// warnStale surfaces a hosted-first variable that is, or may be, on a hosted label
// after a check that could not update it: its jobs keep spending an allowance
// nothing verified. It notifies once until the route can be updated again.
func (c *controller) warnStale(l *line, key string, applied policy.Applied, unverified string, blocked bool) {
	mayRoute := unverified == githubLabel || unverified == blacksmithLabel
	if !blocked || (!mayRoute && applied.Provider != "github" && applied.Provider != "blacksmith") {
		delete(c.state.StaleRoutes, key)
		return
	}
	message := fmt.Sprintf("%s still routes to %s: this check could not update it", key, applied.Label)
	if mayRoute {
		message = fmt.Sprintf("%s may route to %s: the write was not verified", key, unverified)
	}
	l.Warnings = append(l.Warnings, message)
	if c.a.cfg.Notify == "" || c.state.StaleRoutes[key] {
		return
	}
	if err := notify.Send(c.a.cfg.Notify, "zerobill: "+message); err != nil {
		l.Errors["notify stale "+key] = err.Error()
		return
	}
	if c.state.StaleRoutes == nil {
		c.state.StaleRoutes = map[string]bool{}
	}
	c.state.StaleRoutes[key] = true
}

// maxListed caps the runs named in one notification.
const maxListed = 5

// reportHosted lists hosted-first jobs that stay where they are: queued for a
// provider that takes no new work, or finished without ever reaching a runner.
// It reports each once per attempt and never cancels or reruns them.
func (c *controller) reportHosted(l *line, now time.Time, states map[string]policy.State, jobs []collect.HostedJob) {
	type failure struct {
		key, why, listed string
		attempt          int
	}
	var unsent []failure
	for _, j := range jobs {
		var why string
		switch {
		case j.Conclusion == "":
			blocked := c.hostedBlock(j, states)
			if blocked == "" {
				continue
			}
			why = fmt.Sprintf("queued on %s, which takes no new work (%s); it keeps that label", j.Label, blocked)
		case j.Label == "":
			why = fmt.Sprintf("run finished %s without listing a job; cause unproven", j.Conclusion)
		default:
			why = fmt.Sprintf("finished %s on %s without reaching a runner; cause unproven: a spending block is one possibility, and nothing ZeroBill reads confirms it", j.Conclusion, j.Label)
		}
		why += "; not cancelled or rerun"
		key := fmt.Sprintf("%s#%d %s", j.Repo, j.RunID, cmp.Or(j.Name, "run"))
		if c.state.Reported(key, j.Attempt, why, now) {
			continue
		}
		if l.Hosted == nil {
			l.Hosted = map[string]string{}
		}
		l.Hosted[key] = fmt.Sprintf("attempt %d: %s", j.Attempt, why)
		if j.Conclusion != "" && c.apply && c.a.cfg.Notify != "" {
			listed := fmt.Sprintf("https://github.com/%s/actions/runs/%d (%s)", j.Repo, j.RunID, cmp.Or(j.Name, j.Conclusion))
			unsent = append(unsent, failure{key, why, listed, j.Attempt})
			continue
		}
		c.state.Record(key, j.Attempt, why, now)
	}
	if len(unsent) == 0 {
		return
	}
	var listed []string
	for _, f := range unsent[:min(len(unsent), maxListed)] {
		listed = append(listed, f.listed)
	}
	if more := len(unsent) - len(listed); more > 0 {
		listed = append(listed, fmt.Sprintf("and %d more in the log", more))
	}
	message := "zerobill: hosted jobs failed without reaching a runner, cause unproven, not rerun: " + strings.Join(listed, ", ")
	if err := notify.Send(c.a.cfg.Notify, message); err != nil {
		l.Errors["notify hosted"] = err.Error()
		return
	}
	for _, f := range unsent {
		c.state.Record(f.key, f.attempt, f.why, now)
	}
}

// hostedBlock is why the repository's hosted-first route gives the label's
// provider no new work, or empty when it would or the provider was not read.
func (c *controller) hostedBlock(j collect.HostedJob, states map[string]policy.State) string {
	name := "github"
	if strings.HasPrefix(j.Label, "blacksmith-") {
		name = "blacksmith"
	}
	for _, rt := range c.a.routes {
		if !strings.EqualFold(rt.Repository, j.Repo) || !c.a.enrolled(rt.Repository) {
			continue
		}
		for _, p := range rt.Providers {
			if p.Name != name {
				continue
			}
			if s, ok := states[name]; ok {
				if usable, why := policy.Usable(p, s); !usable {
					return name + ": " + why
				}
			}
			return ""
		}
		return name + " is not configured"
	}
	return ""
}

// replacement reports whether the route's pool is usable, and whether it can start a moved
// run now: moving needs a runner that exists, not one expected on demand.
func (c *controller) replacement(route routeLine, states map[string]policy.State) (usable, startable bool) {
	for _, p := range c.a.providers {
		if p.Name == route.Provider && p.Label == route.Label {
			if state, ok := states[p.Name]; ok {
				usable, _ = policy.Usable(p, state)
				// A job queued on the dynamic pool is what makes the controller start a
				// listener, so waiting for one online would never move a parked job.
				return usable, usable && (p.Kind == policy.Metered || p.Name == "shared" || state.Online)
			}
		}
	}
	return false, false
}

func (a *app) routingWarnings(repos []discover.Repo) []string {
	var warnings []string
	for _, rt := range a.routes {
		if rt.Repository != "" && !slices.ContainsFunc(repos, func(repo discover.Repo) bool {
			return a.routeApplies(rt, repo)
		}) {
			warnings = append(warnings, fmt.Sprintf("%s has no discovered workflow caller", rt.Key()))
		}
	}
	return warnings
}

func reads(r discover.Repo, variable string) bool {
	for _, v := range r.Vars {
		if v == variable {
			return true
		}
	}
	return false
}

// onlineGrace is how long after its last online runner a pool still counts as working.
const onlineGrace = 3 * time.Minute

// recentlyOnline reports whether the pool had a runner online within the grace period.
func recentlyOnline(a *app, st *apply.State, name string, now time.Time) bool {
	interval := a.cfg.CheckInterval
	if interval == 0 {
		interval = config.DefaultCheckInterval
	}
	at, ok := st.OnlineAt[name]
	return ok && now.Sub(at) < max(onlineGrace, 2*interval)
}

// adjust adds what zerobill remembers to the observed states: pauses, hosted
// providers another owner or nobody is designated to spend, and a queue stall
// that keeps the self-hosted runner down until a runner is online again, or
// until it is retried: after RetryAfter for a pool that only registers runners
// for jobs, after WarmRetryAfter for a warm pool, whose return shows up without
// a probe job. Problems are added to errs.
func adjust(a *app, st *apply.State, now time.Time, observed map[string]policy.State, errs map[string]string) map[string]policy.State {
	set, err := pauses.Load(a.pausePath())
	if err != nil {
		errs["pause"] = err.Error()
	}
	paused := set.Active(now)
	// Read on every check, so moving a designation needs no restart.
	var unbilled map[string]string
	if a.hostedFirst() {
		unbilled = dynamic.Unbilled(a.cfg.HostedFirstController, a.cfg.Owner)
	}
	if st.Stalled == nil {
		st.Stalled = map[string]time.Time{}
	}
	if st.IdleSince == nil {
		st.IdleSince = map[string]time.Time{}
	}
	if st.OnlineAt == nil {
		st.OnlineAt = map[string]time.Time{}
	}
	if st.Warm == nil {
		st.Warm = map[string]bool{}
	}
	checkInterval := a.cfg.CheckInterval
	if checkInterval == 0 {
		checkInterval = config.DefaultCheckInterval
	}
	queueTimeout := a.cfg.QueueTimeout
	if queueTimeout == 0 {
		queueTimeout = config.DefaultQueueTimeout
	}
	states := make(map[string]policy.State, len(observed))
	for _, p := range a.providers {
		s, ok := observed[p.Name]
		if !ok {
			continue
		}
		if p.Kind == policy.SelfHosted {
			// A per-job runner is idle only for moments, so a pool counts as warm
			// after an idle runner is seen on two consecutive checks. The window
			// allows for a late check; an older sighting starts over.
			since, ok := st.IdleSince[p.Label]
			switch d := now.Sub(since); {
			case !s.Idle:
				delete(st.IdleSince, p.Label)
			case ok && d >= checkInterval/2 && d < 2*checkInterval:
				st.Warm[p.Label] = true
			case !ok || d >= 2*checkInterval:
				st.IdleSince[p.Label] = now
			}
			// One-job runners leave a pool empty for moments between jobs. Routing a
			// last-resort pool to the waiting label then would strand the jobs that start.
			if s.Online {
				st.OnlineAt[p.Name] = now
			} else if p.LastResort && recentlyOnline(a, st, p.Name, now) {
				s.Online = true
			}
			_, stalled := st.Stalled[p.Name]
			switch {
			case s.Online:
				delete(st.Stalled, p.Name)
			case s.OldestQueued > queueTimeout && !stalled:
				st.Stalled[p.Name] = now
			}
			retry := policy.RetryAfter
			if st.Warm[p.Label] {
				retry = policy.WarmRetryAfter
			}
			if at, ok := st.Stalled[p.Name]; ok && now.Sub(at) >= retry {
				delete(st.Stalled, p.Name)
			}
			_, s.Stalled = st.Stalled[p.Name]
		}
		s.Paused = paused[p.Name]
		// Only enrolled routes read claims, so every other route keeps the provider.
		if why := unbilled[p.Name]; why != "" && s.Claims != nil {
			claims := *s.Claims
			claims.Unverified = why
			s.Claims = &claims
		}
		states[p.Name] = s
	}
	return states
}

// stuck returns candidate runs for an unusable self-hosted pool. A pool that just had a
// runner online may only be between one-job runners, so it still counts as online.
func (c *controller) stuck(now time.Time, states map[string]policy.State, r collect.Result) []collect.Run {
	var runs []collect.Run
	for _, p := range c.a.providers {
		if p.Kind != policy.SelfHosted {
			continue
		}
		if s, ok := states[p.Name]; ok {
			if usable, _ := policy.Usable(p, s); !usable {
				online := s.Online || recentlyOnline(c.a, &c.state, p.Name, now)
				for _, run := range r.Candidates[p.Name] {
					// A rollback can hand the pool's label to a pool this reads.
					if c.poolLabel(run.Label) {
						continue
					}
					run.HostedOnly = online
					runs = append(runs, run)
				}
			}
		}
	}
	return runs
}

// rememberPool saves the pool's label before any write can route a job to it,
// so a later rollback cannot expose that job to recovery. A failed save is an
// error like a failed read: nothing is written.
func (c *controller) rememberPool(l *line) {
	label := strings.ToLower(c.a.cfg.HostedFirstLabel)
	if label == "" || c.state.PoolLabels[label] {
		return
	}
	if c.state.PoolLabels == nil {
		c.state.PoolLabels = map[string]bool{}
	}
	c.state.PoolLabels[label] = true
	if err := apply.SaveState(c.a.appliedPath(), c.state); err != nil {
		delete(c.state.PoolLabels, label)
		l.Errors["state"] = err.Error()
	}
}

func (c *controller) poolLabel(label string) bool { return c.state.PoolLabels[strings.ToLower(label)] }

// refusals says why each discovered hosted-first repository may not be routed. A
// refused repository keeps its CI_RUNNER and no run of it is moved.
func (a *app) refusals(col *collect.Collector, repos []discover.Repo) map[string]string {
	refused := map[string]string{}
	if !a.hostedFirst() {
		return refused
	}
	poolErr := a.recheckPool()
	for _, repo := range repos {
		if !a.enrolled(repo.Name) || !reads(repo, "CI_RUNNER") {
			continue
		}
		why := ""
		if t, ok := a.trusted(repo.Name); poolErr != nil {
			why = poolErr.Error()
		} else if !ok {
			why = "the controller config does not enroll it"
		} else if reason, err := col.AdmitsRepository(a.pool, t); err != nil {
			why = "cannot verify it: " + err.Error()
		} else {
			why = reason
		}
		if why != "" {
			refused[repo.Name] = why
		}
	}
	return refused
}

// trusted finds repo in the controller's enrollment.
func (a *app) trusted(repo string) (collect.TrustedRepo, bool) {
	for _, t := range a.pool.Repos {
		if strings.EqualFold(t.Name, repo) {
			return t, true
		}
	}
	return collect.TrustedRepo{}, false
}

// admit keeps recovery from rerunning on the dynamic pool a run its controller
// would not verify.
func (c *controller) admit(r collect.Run, label string) error {
	if label != c.a.cfg.HostedFirstLabel {
		return nil
	}
	t, ok := c.a.trusted(r.Repo)
	if !ok {
		return fmt.Errorf("%s is not enrolled with the controller", r.Repo)
	}
	col := *c.a.col
	col.GH = c.writer.GH
	reason, err := col.AdmitsRun(t, r.ID)
	if err != nil {
		return fmt.Errorf("cannot verify the run for %s: %w", label, err)
	}
	if reason != "" {
		return fmt.Errorf("the controller would refuse it on %s: %s", label, reason)
	}
	return nil
}

type capacityAlert struct {
	Provider string `json:"provider"`
	Message  string `json:"message"`
}

func (c *controller) capacityAlerts(now time.Time, states map[string]policy.State) []capacityAlert {
	month := now.UTC().Format("2006-01")
	if c.state.AlertMonth != month || c.state.AlertOwner != c.a.cfg.Owner {
		c.state.AlertMonth, c.state.AlertOwner = month, c.a.cfg.Owner
		c.state.Alerts = map[string]bool{}
	}
	if c.state.Alerts == nil {
		c.state.Alerts = map[string]bool{}
	}
	threshold := c.a.cfg.AlertRemainingPercent
	if threshold == 0 {
		return nil
	}
	var alerts []capacityAlert
	for _, p := range c.a.providers {
		s, ok := states[p.Name]
		if !ok || p.Kind != policy.Metered || p.Monthly <= 0 {
			continue
		}
		remaining := max(0, p.Monthly-s.UsedMinutes)
		percent := remaining * 100 / p.Monthly
		if percent > float64(threshold) {
			continue
		}
		action := "Free capacity is running low."
		if c.a.cfg.SelfHostedLabel != "" {
			action = "Turn on your self-hosted runners if needed."
		}
		msg := fmt.Sprintf("zerobill: %s has %.0f%% of its monthly free allowance left (%.0f min); reserve %d%%. %s Provider spending limits are still required to prevent charges.", p.Name, percent, remaining, p.ReservePercent, action)
		if p.Name == "blacksmith" {
			msg += " Blacksmith usage is estimated."
		}
		alerts = append(alerts, capacityAlert{Provider: p.Name, Message: msg})
	}
	return alerts
}
