// Command zerobill keeps GitHub Actions jobs on free runners.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/config"
	dynamic "github.com/morhaf-ko/zerobill/internal/controller"
	"github.com/morhaf-ko/zerobill/internal/discover"
	"github.com/morhaf-ko/zerobill/internal/github"
	pauses "github.com/morhaf-ko/zerobill/internal/pause"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

// version is set at release build time; go install builds report the module version.
var version = "dev"

func buildVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && version == "dev" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

const usage = `zerobill keeps GitHub Actions jobs on free runners.

usage:
  zerobill init                         create a config with guided prompts
  zerobill [status]                     saved free minutes and last applied runners
  zerobill status --refresh             check live usage, access and workflow setup
  zerobill run [--apply | --apply-hosted-variables] [--health :8080]
                                        keep CI_RUNNER on available free capacity;
                                        without either apply flag it
                                        only logs; --health serves /healthz
  zerobill pause runner|shared|blacksmith|github [duration]
  zerobill resume runner|shared|blacksmith|github
  zerobill controller init|run CONFIG   separate, disabled by default; offers verified
                                        queued jobs to your own hosts
  zerobill host init|run|watchdog CONFIG
                                        separate, disabled by default; run refuses
                                        unless the config sets start_guests
  zerobill host control init|serve UNIT STATE
                                        privileged end of one system unit; serve
                                        answers one connection passed by systemd
  zerobill drain acquire studio|casa SOCKET KEY HOLDER [TIMEOUT]
  zerobill drain resume studio|casa SOCKET KEY HOLDER
                                        for a local launcher or operator: take that
                                        host from CI and give it back
  zerobill version

Config: ~/.config/zerobill/config.yaml; run zerobill init for commented options.
Optional: self_hosted_label, self_hosted_name_prefix, blacksmith, github_reserve_percent,
blacksmith_reserve_percent, alert_remaining_percent, check_interval, queue_timeout and notify.
Hosted-first opt-in: hosted_first_repositories, hosted_first_label, hosted_first_controller,
spending_blocked_providers, hosted_job_minutes.
Containers can use matching ZEROBILL_* environment variables.
GitHub access: GITHUB_TOKEN, else the GitHub CLI login (gh auth token).`

func main() {
	cmd, args := "status", os.Args[1:]
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "init":
		err = initConfig(args, os.Stdin, os.Stdout)
	case "status":
		err = status(args)
	case "run":
		err = run(args)
	case "controller", "host", "drain":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		// A second signal ends the process at once.
		context.AfterFunc(ctx, stop)
		command := controllerCommand
		switch cmd {
		case "host":
			command = hostCommand
		case "drain":
			command = drainCommand
		}
		err = command(ctx, args, os.Stdout)
		stop()
	case "pause":
		err = pause(args, time.Now().UTC())
	case "resume":
		err = resume(args)
	case "version", "--version":
		fmt.Println(buildVersion())
	case "help", "-h", "--help":
		fmt.Println(usage)
	default:
		fmt.Fprintf(os.Stderr, "zerobill: unknown command %q (version %s).\nRun zerobill help for available commands.\n", cmd, buildVersion())
		os.Exit(2)
	}
	if err != nil {
		if !errors.Is(err, errStatusIncomplete) {
			fmt.Fprintln(os.Stderr, "zerobill:", err)
		}
		os.Exit(1)
	}
}

// app is what every command needs: the config and the providers and routes it
// implies, plus GitHub access for commands that read GitHub.
type app struct {
	cfg       *config.Config
	stateDir  string
	providers []policy.Provider
	routes    []policy.Route
	// pool is the controller's enrollment for hosted-first repositories as read
	// at start, and poolErr why that read refuses them all.
	pool       collect.QueueScope
	poolErr    error
	gh         *github.Client
	col        *collect.Collector
	org        bool
	login      string
	authSource string
}

// load connects to GitHub only when the command supplies a request log.
func load(requests *requestLog, progress func(string)) (*app, error) {
	cfg, err := loadConfig()
	if err != nil {
		return nil, err
	}
	stateDir, err := config.StateDir()
	if err != nil {
		return nil, err
	}
	a := &app{cfg: cfg, stateDir: stateDir}
	if requests == nil {
		a.providers, a.routes = build(cfg, 0)
		return a, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	token, err := githubToken(ctx)
	cancel()
	if err != nil {
		return nil, err
	}
	a.gh = github.New(token)
	a.gh.Progress = progress
	a.gh.ObserveRequest = requests.record
	a.authSource = credentialSource()
	if err := a.connect(); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *app) connect() error {
	cfg := a.cfg
	var acct struct {
		Login string `json:"login"`
		Plan  struct {
			Name string `json:"name"`
		} `json:"plan"`
	}
	if err := a.gh.Get("/user", &acct); err != nil {
		return connectionProblem("verify the GitHub login", a.authSource, cfg.Owner, false, err)
	}
	if acct.Login == "" {
		return errors.New("GitHub did not return an account identity; check the credential with gh auth status --hostname github.com")
	}
	a.login = acct.Login
	var err error
	if a.org, err = collect.IsOrg(a.gh, cfg.Owner); err != nil {
		return connectionProblem("read owner "+cfg.Owner, a.authSource, cfg.Owner, false, err)
	}
	if a.org {
		// The plan is best effort: only organization owners can read it.
		acct.Plan.Name = ""
		_ = a.gh.Get("/orgs/"+cfg.Owner, &acct)
	} else {
		if !strings.EqualFold(acct.Login, cfg.Owner) {
			return fmt.Errorf("signed in as %s using %s, but owner %s is a personal account; use that account's credential or change owner in the config", acct.Login, a.authSource, cfg.Owner)
		}
	}
	a.col = &collect.Collector{GH: a.gh, Owner: cfg.Owner, Org: a.org, StatePath: filepath.Join(a.stateDir, "cache.json")}
	if a.hostedFirst() {
		// Only an applied run, which holds the state lock, saves the cache.
		a.col.Cache = &collect.Cache{}
		a.col.JobMinutes = float64(cfg.HostedJobMinutes)
		a.col.PlanUnknown = !ownAllowance(acct.Plan.Name)
		a.col.HostedFirst = a.enrolled
		a.pool, a.poolErr = a.enrollment()
	}
	a.providers, a.routes = build(cfg, includedMinutes(acct.Plan.Name))
	return nil
}

// enrollment reads what the controller config enrolls for this owner now. It
// opens none of the keys or tokens the config names.
func (a *app) enrollment() (collect.QueueScope, error) {
	scope, err := dynamic.EnrolledScope(a.cfg.HostedFirstController, a.cfg.Owner)
	if err == nil && !strings.EqualFold(scope.Label, a.cfg.HostedFirstLabel) {
		err = fmt.Errorf("the controller's label is %q, not hosted_first_label %q", scope.Label, a.cfg.HostedFirstLabel)
	}
	return scope, err
}

// recheckPool says why pool authorizes nothing now. Only an enrollment unchanged
// since start does: no edit, wider or narrower, is adopted without a restart.
func (a *app) recheckPool() error {
	if a.poolErr != nil {
		return a.poolErr
	}
	current, err := a.enrollment()
	if err == nil && !reflect.DeepEqual(current, a.pool) {
		err = errors.New("the controller's enrollment for this owner changed since start; restart the controller and run")
	}
	return err
}

// loadConfig prefers ZEROBILL_* environment variables and falls back to the file.
func loadConfig() (*config.Config, error) {
	if cfg, ok, err := config.FromEnv(); ok {
		return cfg, err
	}
	path, err := config.Path()
	if err != nil {
		return nil, err
	}
	return config.Load(path)
}

// githubToken prefers GITHUB_TOKEN and falls back to the GitHub CLI's login.
func githubToken(ctx context.Context) (string, error) {
	if t := os.Getenv("GITHUB_TOKEN"); t != "" {
		return t, nil
	}
	if t := os.Getenv("GH_TOKEN"); t != "" {
		return t, nil
	}
	cmd := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", errors.New("GitHub CLI credential lookup timed out. Check for a keychain prompt, then run gh auth status --hostname github.com before retrying zerobill status --refresh")
	}
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("GitHub CLI is not installed. Install it from https://cli.github.com, then run:\n  gh auth login --hostname github.com\n  zerobill status --refresh\nFor token-based setup, see https://github.com/morhaf-ko/zerobill/blob/main/SECURITY.md")
	}
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return "", errors.New("no GitHub login available. Run:\n  gh auth login --hostname github.com\n  zerobill status --refresh\nIf GH_TOKEN is set, it overrides the stored GitHub CLI login")
	}
	return strings.TrimSpace(string(out)), nil
}

// Labels zerobill writes for the hosted tiers.
const (
	githubLabel     = "ubuntu-latest"
	blacksmithLabel = "blacksmith-2vcpu-ubuntu-2404"
	blacksmithFree  = 3000
)

// BOT_RUNNER is optional hosted-first routing. Exhausted tiers never fall back to paid capacity.
func build(cfg *config.Config, githubMinutes float64) ([]policy.Provider, []policy.Route) {
	var hosted []policy.Provider
	if cfg.Blacksmith {
		hosted = append(hosted, policy.Provider{Name: "blacksmith", Label: blacksmithLabel, Kind: policy.Metered, Monthly: blacksmithFree, ReservePercent: cfg.BlacksmithReservePercent})
	}
	github := policy.Provider{Name: "github", Label: githubLabel, Kind: policy.Metered, Monthly: githubMinutes, ReservePercent: cfg.GitHubReservePercent}
	hosted = append(hosted, github)
	waiting := policy.Provider{Name: "waiting", Label: config.WaitingLabel}
	ci, bot := hosted, hosted
	if cfg.SelfHostedLabel != "" {
		runner := policy.Provider{Name: "runner", Label: cfg.SelfHostedLabel, Kind: policy.SelfHosted, NamePrefix: cfg.SelfHostedNamePrefix, QueueTimeout: cfg.QueueTimeout, OnDemand: cfg.SelfHostedOnDemand}
		ci = append([]policy.Provider{runner}, hosted...)
		bot = append(slices.Clone(hosted), runner)
	}
	var fallback policy.Provider
	if cfg.SelfHostedFallbackLabel != "" {
		fallback = policy.Provider{Name: "fallback", Label: cfg.SelfHostedFallbackLabel, Kind: policy.SelfHosted, NamePrefix: cfg.SelfHostedFallbackNamePrefix, QueueTimeout: cfg.QueueTimeout, LastResort: true}
		ci = append(slices.Clone(ci), fallback)
		bot = append(slices.Clone(bot), fallback)
	}
	routes := []policy.Route{
		{Variable: "CI_RUNNER", Providers: ci, Fallback: waiting},
		{Variable: "BOT_RUNNER", Providers: bot, Fallback: waiting},
		{Variable: discover.HostedVMRunner, Providers: hosted, Fallback: waiting},
	}
	for _, name := range cfg.HostedOnlyRepositories {
		routes = append(routes, policy.Route{
			Variable: "CI_RUNNER", Repository: strings.ToLower(cfg.Owner + "/" + name),
			Providers: hosted, Fallback: waiting,
		})
	}
	for _, name := range cfg.FallbackOnlyRepositories {
		routes = append(routes, policy.Route{
			Variable: "CI_RUNNER", Repository: strings.ToLower(cfg.Owner + "/" + name),
			Providers: []policy.Provider{fallback}, Fallback: waiting,
		})
	}
	if len(cfg.HostedFirstRepositories) != 0 {
		// The dynamic pool has its own label, so no other route reaches it and the
		// existing pools keep theirs.
		shared := policy.Provider{Name: "shared", Label: cfg.HostedFirstLabel, Kind: policy.SelfHosted, Enrolled: true}
		first := append(slices.Clone(hosted), shared)
		for i := range first {
			first[i].Enrolled = true
			first[i].SpendingBlocked = slices.Contains(cfg.SpendingBlockedProviders, first[i].Name)
		}
		for _, name := range cfg.HostedFirstRepositories {
			routes = append(routes, policy.Route{
				Variable: "CI_RUNNER", Repository: strings.ToLower(cfg.Owner + "/" + name),
				Providers: first, Fallback: waiting,
			})
		}
		ci = append(slices.Clone(ci), shared)
	}
	return ci, routes
}

// hostedFirst reports an enrolled config. Without an apply flag its checks are a
// shadow of the applied controller: they write no file and send no message.
func (a *app) hostedFirst() bool { return len(a.cfg.HostedFirstRepositories) != 0 }

// enrolled reports whether repo, owner/name, opted into hosted-first routing.
func (a *app) enrolled(repo string) bool {
	return slices.ContainsFunc(a.cfg.HostedFirstRepositories, func(name string) bool {
		return strings.EqualFold(a.cfg.Owner+"/"+name, repo)
	})
}

// Each repository variable has a single owner, even when a default route exists.
func (a *app) routeApplies(rt policy.Route, repo discover.Repo) bool {
	if !reads(repo, rt.Variable) {
		return false
	}
	if rt.Repository != "" {
		return strings.EqualFold(rt.Repository, repo.Name)
	}
	return !slices.ContainsFunc(a.routes, func(scoped policy.Route) bool {
		return scoped.Variable == rt.Variable && scoped.Repository != "" && strings.EqualFold(scoped.Repository, repo.Name)
	})
}

// ownAllowance reports a plan whose included minutes are taken to belong to this
// account alone. An enterprise or unrecognized plan may share them.
func ownAllowance(plan string) bool {
	return slices.Contains([]string{"free", "pro", "team"}, strings.ToLower(plan))
}

// includedMinutes returns a plan's included Linux minutes: GitHub Free $12, Pro
// and Team $18, at $0.006 a minute. Unknown plans assume Free.
func includedMinutes(plan string) float64 {
	switch strings.ToLower(plan) {
	case "pro", "team":
		return 3000
	default:
		return 2000
	}
}

func (a *app) pausePath() string   { return filepath.Join(a.stateDir, "paused.json") }
func (a *app) appliedPath() string { return filepath.Join(a.stateDir, "applied.json") }

// providerArg returns the provider args[0] names, if the config has it.
func providerArg(a *app, args []string) (string, error) {
	if len(args) == 0 {
		return "", errors.New("name a provider: runner, shared, blacksmith, github or fallback")
	}
	for _, p := range a.providers {
		if p.Name == args[0] {
			return p.Name, nil
		}
	}
	return "", fmt.Errorf("%s is not configured; providers are runner (with self_hosted_label: set), shared (with hosted_first_repositories: set), blacksmith (with blacksmith: true), github and fallback (with self_hosted_fallback_label: set)", args[0])
}

func pause(args []string, now time.Time) error {
	a, err := load(nil, nil)
	if err != nil {
		return err
	}
	name, err := providerArg(a, args)
	if err != nil {
		return err
	}
	var until time.Time
	if len(args) > 1 {
		d, err := parseDuration(args[1])
		if err != nil {
			return err
		}
		until = now.Add(d)
	}
	set, err := pauses.Load(a.pausePath())
	if err != nil {
		return err
	}
	set[name] = until
	if err := set.Save(a.pausePath()); err != nil {
		return err
	}
	fmt.Printf("%s: %s\n", name, set.Active(now)[name])
	return nil
}

func resume(args []string) error {
	a, err := load(nil, nil)
	if err != nil {
		return err
	}
	name, err := providerArg(a, args)
	if err != nil {
		return err
	}
	set, err := pauses.Load(a.pausePath())
	if err != nil {
		return err
	}
	delete(set, name)
	if err := set.Save(a.pausePath()); err != nil {
		return err
	}
	fmt.Printf("%s: resumed\n", name)
	return nil
}

// parseDuration accepts Go durations and whole days such as 7d.
func parseDuration(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err == nil && n > 0 {
			return time.Duration(n) * 24 * time.Hour, nil
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("duration %q: use for example 72h or 7d", s)
	}
	return d, nil
}
