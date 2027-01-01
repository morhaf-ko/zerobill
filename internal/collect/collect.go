// Package collect reads live provider state from GitHub for the routing policy.
package collect

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/config"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

// linuxSKU is the billing usage SKU for GitHub-hosted Linux minutes, the only SKU
// the free minute allowance counts at a 1x rate.
const linuxSKU = "Actions Linux"

// Collector observes providers for one GitHub owner, either an organization or a user.
type Collector struct {
	GH    *github.Client
	Owner string
	Org   bool
	// Repositories, as owner/name, are scanned for queued self-hosted jobs, and for
	// a user owner also for self-hosted runners.
	Repositories []string
	// StatePath caches this month's jobs between runs.
	StatePath string
	// Cache, when set, keeps that cache in memory and leaves StatePath unwritten.
	Cache *Cache
	Now   func() time.Time
	// Inventory can share a check's owner repository listing with discovery.
	Inventory func() ([]github.Repo, error)
	// Reads shares one check's queue reads between pools. Nil reads every time.
	Reads *QueueReads
	// JobMinutes, when positive, accounts unfinished hosted jobs for enrolled
	// routes and claims at least this many minutes for each.
	JobMinutes float64
	// PlanUnknown marks an owner whose own included GitHub minutes are unproven.
	PlanUnknown bool
	// HostedFirst reports whether a repository's hosted jobs are reported.
	HostedFirst func(repo string) bool
}

// HostedJob is a hosted-first repository's job on a hosted label that no runner
// has taken.
type HostedJob struct {
	Repo    string `json:"repo"`
	RunID   int64  `json:"run"`
	Attempt int    `json:"attempt"`
	// Name and Label are empty for a run that failed without listing a job.
	Name  string `json:"name,omitempty"`
	Label string `json:"label,omitempty"`
	// Conclusion is empty while the job is queued. The jobs API gives no cause
	// for a job that finished without a runner.
	Conclusion string    `json:"conclusion,omitempty"`
	At         time.Time `json:"at,omitzero"`
}

// runLifetime is how long after its creation a run can still bill: GitHub cancels
// a run after 35 days, approval waits included, and allows a rerun for 30.
const runLifetime = 65 * 24 * time.Hour

// hostedReportWindow bounds how old a failure can be and still be reported, so
// enrolling does not replay a month of them.
const hostedReportWindow = 48 * time.Hour

// Result holds the state of every provider that was observed and the error of
// every provider that was not.
type Result struct {
	States        map[string]policy.State
	Errors        map[string]string
	AccessProblem bool
	RateLimited   bool
	// Candidates lists runs to assess for recovery when a self-hosted pool is unavailable.
	Candidates map[string][]Run
	Queues     map[string]QueueDiagnostics
	// Hosted lists hosted-first jobs on hosted labels without a runner.
	Hosted []HostedJob
}

type QueueDiagnostics struct {
	Pool   string         `json:"pool"`
	Causes map[string]int `json:"causes,omitempty"`
}

// Run identifies one attempt of a workflow run.
type Run struct {
	Repo    string `json:"repo"`
	ID      int64  `json:"id"`
	Attempt int    `json:"attempt"`
	Label   string `json:"label,omitempty"`
	// Created is when the run was created, so a rollback can tell older runs apart.
	Created time.Time `json:"created,omitzero"`
	// HostedOnly keeps a run off other self-hosted pools: its own pool is online and
	// working through a queue, so only free hosted minutes would start it sooner. It
	// does not apply once the run is cancelled.
	HostedOnly bool `json:"-"`
}

// QueueReads holds one check's queue reads, which every self-hosted pool and the
// waiting label share.
type QueueReads struct {
	runs map[string]listing
	jobs map[string][]job
}

// listing is one runs query; short reports fewer runs than GitHub counts.
type listing struct {
	runs  []workflowRun
	short bool
}

func NewQueueReads() *QueueReads {
	return &QueueReads{runs: map[string]listing{}, jobs: map[string][]job{}}
}

func (c *Collector) queueRuns(repo, status string) (listing, error) {
	key := repo + " " + status
	if c.Reads != nil {
		if list, ok := c.Reads.runs[key]; ok {
			return list, nil
		}
	}
	list, err := c.runs("/repos/" + repo + "/actions/runs?status=" + status + "&per_page=100")
	if err == nil && c.Reads != nil {
		c.Reads.runs[key] = list
	}
	return list, err
}

func (c *Collector) queueJobs(repo string, runID int64) ([]job, error) {
	key := fmt.Sprintf("%s %d", repo, runID)
	if c.Reads != nil {
		if jobs, ok := c.Reads.jobs[key]; ok {
			return jobs, nil
		}
	}
	jobs, err := c.jobs(repo, runID, "latest")
	if err == nil && c.Reads != nil {
		c.Reads.jobs[key] = jobs
	}
	return jobs, err
}

// Observe collects state for each provider. A failed provider is reported in
// Result.Errors and left out of Result.States, so the policy skips it.
func (c *Collector) Observe(providers []policy.Provider) Result {
	r := Result{States: map[string]policy.State{}, Errors: map[string]string{}, Candidates: map[string][]Run{}, Queues: map[string]QueueDiagnostics{}}
	month := c.now().Format("2006-01")
	// Both metered providers share one scan, started after any faster runner read.
	history := sync.OnceValues(func() (*usage, error) {
		u, err := c.monthUsage()
		if err == nil {
			r.Hosted = u.hosted
		}
		return u, err
	})
	// Blacksmith's job history also gives GitHub's minutes without the report's delay.
	hasHistory := slices.ContainsFunc(providers, func(p policy.Provider) bool { return p.Name == "blacksmith" })
	for _, p := range providers {
		var s policy.State
		var err error
		switch p.Name {
		case "runner", "fallback":
			var candidates []Run
			var diagnostic QueueDiagnostics
			s, candidates, diagnostic, err = c.selfHosted(p.Label, p.NamePrefix, p.QueueTimeout)
			if err == nil {
				r.Queues[p.Name] = diagnostic
			}
			if len(candidates) > 0 {
				r.Candidates[p.Name] = candidates
			}
		case "shared":
			// Jobs wait there for a listener the controller starts, whatever this
			// reads. Reading nothing also keeps its runs out of recovery.
		case "blacksmith":
			var u *usage
			if u, err = history(); err == nil {
				s.UsedMinutes = u.blacksmith()
				if c.JobMinutes > 0 {
					billed := u.finished(blacksmithMinutes)
					s.Claims = &policy.Claims{Minutes: billed + u.claimedBlacksmith - s.UsedMinutes, Unverified: u.unverified(u.unpricedBlacksmith)}
				}
			}
		case "github":
			var report billed
			s, report, err = c.gitHubHosted()
			if err == nil && (hasHistory || c.JobMinutes > 0) {
				reported := s.UsedMinutes
				switch u, historyErr := history(); {
				case historyErr != nil:
					// With Blacksmith the failed scan is reported once, as its error.
					if !hasHistory {
						err = historyErr
					}
				default:
					if hasHistory {
						s.UsedMinutes = max(s.UsedMinutes, u.gitHub())
					}
					if c.JobMinutes > 0 {
						// The report bills finished jobs, so unfinished ones add to it.
						total := max(reported, u.finished(gitHubMinutes)) + u.claimedGitHub
						unverified := u.unverified(u.unpricedGitHub)
						switch {
						case c.PlanUnknown:
							unverified = "included minutes unknown because the plan cannot be read or its allowance may be shared"
						case report.charged:
							unverified = "the billing report charges for Actions minutes, so the spending block is unproven"
						case report.otherThan(u.public):
							unverified = "the billing report lists hosted minutes other than standard Linux"
						}
						s.Claims = &policy.Claims{Minutes: total - s.UsedMinutes, Unverified: unverified}
					}
				}
			}
		default:
			err = fmt.Errorf("no collector for provider %q", p.Name)
		}
		if err == nil && p.Kind == policy.Metered && c.now().Format("2006-01") != month {
			err = fmt.Errorf("billing month changed during collection")
		}
		if err != nil {
			r.Errors[p.Name] = err.Error()
			r.AccessProblem = r.AccessProblem || github.IsAccessDenied(err)
			r.RateLimited = r.RateLimited || github.IsRateLimited(err)
			continue
		}
		r.States[p.Name] = s
	}
	return r
}

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

// IsOrg reports whether owner is an organization rather than a user.
func IsOrg(gh *github.Client, owner string) (bool, error) {
	var u struct {
		Type string `json:"type"`
	}
	if err := gh.Get("/users/"+url.PathEscape(owner), &u); err != nil {
		return false, err
	}
	return u.Type == "Organization", nil
}

type runner struct {
	Name   string        `json:"name"`
	Status string        `json:"status"`
	Busy   bool          `json:"busy"`
	Labels []runnerLabel `json:"labels"`
}

type runnerLabel struct {
	Name string `json:"name"`
}

type workflowRun struct {
	ID         int64     `json:"id"`
	RunAttempt int       `json:"run_attempt"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// What VerifiedQueue checks before a run may have a shared listener.
	Event          string        `json:"event"`
	Path           string        `json:"path"`
	HeadSHA        string        `json:"head_sha"`
	HeadRepository repositoryRef `json:"head_repository"`
	Referenced     []struct{}    `json:"referenced_workflows"`
}

type repositoryRef struct {
	ID int64 `json:"id"`
}

type job struct {
	Name        string     `json:"name"`
	ID          int64      `json:"id"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	Labels      []string   `json:"labels"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	// RunnerName is empty for a job that never reached a runner, such as one
	// cancelled while queued; its started_at still records queue time.
	RunnerName string `json:"runner_name"`
	RunnerID   int64  `json:"runner_id"`
	GroupID    int64  `json:"runner_group_id"`
	GroupName  string `json:"runner_group_name"`
	RunAttempt int    `json:"run_attempt"`
}

// Stalled runs reach recovery assessment even when a sibling pins them.
func (c *Collector) selfHosted(label, prefix string, timeout time.Duration) (policy.State, []Run, QueueDiagnostics, error) {
	if timeout == 0 {
		timeout = policy.MaxQueueWait
	}
	owners := c.Repositories
	base := "/repos/"
	if c.Org {
		owners, base = []string{url.PathEscape(c.Owner)}, "/orgs/"
	}
	inventory := map[string][]runner{}
	var s policy.State
	for _, owner := range owners {
		err := c.GH.ConditionalPaginate(base+owner+"/actions/runners?per_page=100", func(body []byte) error {
			var page struct {
				Runners []runner `json:"runners"`
			}
			if err := json.Unmarshal(body, &page); err != nil {
				return err
			}
			for _, r := range page.Runners {
				if hasLabel(r, label) || matchesRunnerName(r, prefix) {
					inventory[owner] = append(inventory[owner], r)
					s.Registered = true
					s.Online = s.Online || r.Status == "online"
					s.Idle = s.Idle || (r.Status == "online" && !r.Busy)
				}
			}
			return nil
		})
		if err != nil {
			return policy.State{}, nil, QueueDiagnostics{}, err
		}
	}

	diagnostic := QueueDiagnostics{Causes: map[string]int{}}
	switch {
	case s.Idle:
		diagnostic.Pool = "matching runner online and idle"
	case s.Online:
		diagnostic.Pool = "matching online runners busy"
	case s.Registered:
		diagnostic.Pool = "matching runners registered but none online"
	default:
		diagnostic.Pool = "no matching runner registered"
	}

	oldest, candidates, err := c.queued(c.Repositories, label, prefix, timeout, inventory, diagnostic.Causes)
	if err != nil {
		return policy.State{}, nil, QueueDiagnostics{}, err
	}
	s.OldestQueued = oldest
	return s, candidates, diagnostic, nil
}

// Waiting finds unstarted jobs on the reserved label in the requested repositories.
func (c *Collector) Waiting(repos []string) ([]Run, error) {
	_, runs, err := c.queued(repos, config.WaitingLabel, "", policy.MaxQueueWait, nil, map[string]int{})
	return runs, err
}

func (c *Collector) queued(repos []string, label, prefix string, timeout time.Duration, inventory map[string][]runner, causes map[string]int) (time.Duration, []Run, error) {
	var candidates []Run
	var oldest time.Duration
	now := c.now()
	for _, repo := range repos {
		runners := inventory[repo]
		if c.Org {
			runners = inventory[url.PathEscape(c.Owner)]
		}
		seen := map[int64]bool{}
		for _, status := range []string{"queued", "in_progress"} {
			list, err := c.queueRuns(repo, status)
			if err != nil {
				return 0, nil, err
			}
			for _, run := range list.runs {
				if seen[run.ID] {
					continue
				}
				seen[run.ID] = true
				if run.Status != "queued" && run.Status != "in_progress" {
					causes["run left runner-queue view; GitHub approvals, concurrency or other state possible"]++
					continue
				}
				jobs, err := c.queueJobs(repo, run.ID)
				if github.IsNotFound(err) {
					causes["GitHub cannot list a run's jobs"]++
					continue
				}
				if err != nil {
					return 0, nil, err
				}
				onLabel, stalled, pinned := false, false, false
				for _, j := range jobs {
					switch {
					case j.Status == "queued" && slices.Contains(j.Labels, label):
						if j.RunnerName != "" || j.RunnerID != 0 {
							causes["runner assigned; execution unverified"]++
							pinned = true
							continue
						}
						if j.GroupID != 0 || c.Org {
							causes["runner group access unverified"]++
						}
						age, issue := queueAge(j, run, now)
						if issue != "" {
							causes[issue]++
							pinned = true
						} else {
							onLabel = true
							stalled = stalled || age > timeout
							oldest = max(oldest, age)
						}
						causes[queueCause(runners, j.Labels, label, prefix, age, timeout)]++
					case j.Status == "completed" && (j.Conclusion == "success" || j.Conclusion == "skipped" || j.Conclusion == "neutral"):
					case j.Status == "waiting" || j.Status == "pending" || j.Status == "requested":
						causes["job waiting on GitHub; inspect approvals or concurrency"]++
						pinned = true
					default:
						pinned = true
					}
				}
				if onLabel && (!pinned || (stalled && label != config.WaitingLabel)) {
					candidates = append(candidates, Run{Repo: repo, ID: run.ID, Attempt: run.RunAttempt, Label: label, Created: run.CreatedAt})
				}
			}
		}
	}
	return oldest, candidates, nil
}

func matchesRunnerName(r runner, prefix string) bool {
	return prefix != "" && strings.HasPrefix(r.Name, prefix)
}

func hasLabel(r runner, label string) bool {
	return slices.ContainsFunc(r.Labels, func(l runnerLabel) bool { return l.Name == label })
}

func queueAge(j job, run workflowRun, now time.Time) (time.Duration, string) {
	switch {
	case j.RunAttempt != 0 && j.RunAttempt != run.RunAttempt:
		return 0, "queue observation is stale; job attempt changed"
	case j.CreatedAt.IsZero():
		return 0, "queue age unknown; job creation time missing"
	case j.CreatedAt.After(now):
		return 0, "queue age unknown; job creation time is in the future"
	case j.CreatedAt.Before(run.CreatedAt):
		return 0, "queue age unknown; job creation time predates the run"
	default:
		return now.Sub(j.CreatedAt), ""
	}
}

func queueCause(runners []runner, labels []string, routeLabel, prefix string, age, timeout time.Duration) string {
	if len(runners) == 0 {
		switch {
		case age > timeout:
			return "queue timeout with no registered runner; cold start or pool outage"
		case age > 0:
			return "no registered runner yet; cold start possible"
		default:
			return "no registered runner; cause unknown"
		}
	}
	matches, online := false, false
	for _, r := range runners {
		missing := slices.ContainsFunc(labels, func(label string) bool {
			return !hasLabel(r, label) && !(label == routeLabel && matchesRunnerName(r, prefix))
		})
		if !missing {
			matches = true
			if r.Status == "online" {
				online = true
				if !r.Busy {
					return "idle runner has all labels; queue cause unknown"
				}
			}
		}
	}
	switch {
	case online:
		return "online runners with all labels are busy"
	case matches:
		return "runners with all labels are registered but none online"
	default:
		return "no visible runner has all extra labels"
	}
}

// billed is what the usage report shows beyond standard Linux minutes. Only
// hosted-first routes use it.
type billed struct {
	// charged is set when any Actions minutes carry a net amount.
	charged bool
	// other names the repositories with minutes under another SKU.
	other []string
}

// otherThan reports other minutes outside the public repositories, whose
// standard runners are free.
func (b billed) otherThan(public map[string]bool) bool {
	return slices.ContainsFunc(b.other, func(repo string) bool { return !public[strings.ToLower(repo)] })
}

// gitHubHosted sums this month's GitHub-hosted Linux minutes from the billing
// usage report.
func (c *Collector) gitHubHosted() (policy.State, billed, error) {
	now := c.now()
	base := "/users/"
	if c.Org {
		base = "/organizations/"
	}
	path := fmt.Sprintf("%s%s/settings/billing/usage?year=%d&month=%d", base, url.PathEscape(c.Owner), now.Year(), int(now.Month()))
	var report struct {
		UsageItems []struct {
			Product  string  `json:"product"`
			SKU      string  `json:"sku"`
			Quantity float64 `json:"quantity"`
			UnitType string  `json:"unitType"`
			Net      float64 `json:"netAmount"`
			// Repository is empty for usage no repository owns.
			Repository string `json:"repositoryName"`
		} `json:"usageItems"`
	}
	if err := c.GH.Get(path, &report); err != nil {
		return policy.State{}, billed{}, err
	}
	if report.UsageItems == nil {
		return policy.State{}, billed{}, fmt.Errorf("billing report is missing usage items")
	}
	var s policy.State
	var b billed
	for _, it := range report.UsageItems {
		if !strings.EqualFold(it.Product, "actions") || !strings.EqualFold(it.UnitType, "minutes") {
			continue
		}
		b.charged = b.charged || it.Net > 0
		switch {
		case it.SKU == linuxSKU:
			s.UsedMinutes += it.Quantity
		case it.Quantity > 0:
			b.other = append(b.other, it.Repository)
		}
	}
	return s, b, nil
}

var blacksmithVCPU = regexp.MustCompile(`^blacksmith-(\d+)vcpu-`)

// isBlacksmith reports whether a runs-on label targets a Blacksmith runner.
func isBlacksmith(label string) bool {
	return strings.HasPrefix(label, "blacksmith-")
}

// blacksmithMultiplier converts wall-clock minutes on a label into billed
// 2-vCPU minutes. Labels without a vCPU count bill as 2 vCPU.
func blacksmithMultiplier(label string) float64 {
	m := blacksmithVCPU.FindStringSubmatch(label)
	if m == nil {
		return 1
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 1
	}
	return float64(n) / 2
}

// ranMinutes is a job's wall-clock duration rounded up to whole minutes, zero
// for a job that never reached a runner.
func ranMinutes(j job, end time.Time) float64 {
	if j.RunnerName == "" || j.StartedAt == nil {
		return 0
	}
	d := end.Sub(*j.StartedAt)
	if d <= 0 {
		return 0
	}
	return math.Ceil(d.Minutes())
}

// usage holds this month's jobs that ran on a runner.
type usage struct {
	done    map[string]jobRecord
	running []jobRecord
	// claimedGitHub and claimedBlacksmith are what unfinished jobs are expected
	// to bill in total.
	claimedGitHub, claimedBlacksmith float64
	// unlisted, partial and the unpriced flags say why a total cannot be proven.
	unlisted, partial, unpricedGitHub, unpricedBlacksmith bool
	// public names the public repositories, with and without the owner.
	public map[string]bool
	// carried is last month's runs' jobs that finished this month.
	carried map[string]jobRecord
	hosted  []HostedJob
}

const (
	unlistedReason = "usage incomplete because GitHub cannot list a run's jobs"
	partialReason  = "usage incomplete because GitHub listed fewer runs or jobs than it counts"
	unpricedReason = "a job used a hosted runner whose cost is unknown"
)

// Only Blacksmith's Linux price per vCPU is known.
var blacksmithUnpriced = regexp.MustCompile(`^blacksmith-.*-(windows|macos)(-|$)`)

// unverified is why a provider's total cannot support a hosted decision, if so.
func (u *usage) unverified(unpriced bool) string {
	switch {
	case u.unlisted:
		return unlistedReason
	case u.partial:
		return partialReason
	case unpriced:
		return unpricedReason
	}
	return ""
}

// blacksmithMinutes is a job's billed Blacksmith minutes, scaled by vCPU/2.
func blacksmithMinutes(r jobRecord) float64 {
	for _, l := range r.Labels {
		if isBlacksmith(l) {
			return r.Minutes * blacksmithMultiplier(l)
		}
	}
	return 0
}

func (u *usage) blacksmith() float64 { return u.sum(blacksmithMinutes) }

// claim adds what an unfinished job is expected to bill.
func (u *usage) claim(j job, private bool, minutes float64) {
	// A running job without a start has no known elapsed time.
	unknownStart := j.Status == "in_progress" && j.StartedAt == nil
	if i := slices.IndexFunc(j.Labels, isBlacksmith); i >= 0 {
		u.unpricedBlacksmith = u.unpricedBlacksmith || unknownStart || blacksmithUnpriced.MatchString(j.Labels[i])
		u.claimedBlacksmith += minutes * blacksmithMultiplier(j.Labels[i])
		return
	}
	// GitHub-hosted runners are free for public repositories, and a self-hosted
	// runner can carry a hosted label.
	if !private || slices.Contains(j.Labels, "self-hosted") || (j.RunnerName != "" && j.GroupName != "GitHub Actions") {
		return
	}
	switch {
	case slices.ContainsFunc(j.Labels, gitHubLinux.MatchString):
		u.claimedGitHub += minutes
		u.unpricedGitHub = u.unpricedGitHub || unknownStart
	case slices.ContainsFunc(j.Labels, config.HostedRunnerLabel):
		u.unpricedGitHub = true
	}
}

var gitHubLinux = regexp.MustCompile(`(?i)^ubuntu-(latest|\d+\.\d+)$`)

// billedByGitHub reports whether a private repository's job ran on a standard
// runner that linuxSKU bills. The group excludes self-hosted runners with an Ubuntu label.
func billedByGitHub(j job) bool {
	return j.GroupName == "GitHub Actions" && slices.ContainsFunc(j.Labels, gitHubLinux.MatchString)
}

// gitHubMinutes is a job's minutes on GitHub's allowance.
func gitHubMinutes(r jobRecord) float64 {
	if r.GitHub {
		return r.Minutes
	}
	return 0
}

func (u *usage) gitHub() float64 { return u.sum(gitHubMinutes) }

// finishedRecord prices a completed job.
func finishedRecord(j job, private bool) jobRecord {
	if j.CompletedAt == nil {
		return jobRecord{Labels: j.Labels, Unpriced: j.RunnerName != "" && (private || slices.ContainsFunc(j.Labels, isBlacksmith))}
	}
	rec := jobRecord{Labels: j.Labels, Minutes: ranMinutes(j, *j.CompletedAt), GitHub: private && billedByGitHub(j)}
	switch {
	case j.RunnerName == "":
		// It never reached a runner, so it cost nothing.
	case j.StartedAt == nil:
		rec.Unpriced = private || slices.ContainsFunc(j.Labels, isBlacksmith)
	default:
		rec.Unpriced = private && j.GroupName == "GitHub Actions" && !billedByGitHub(j) && rec.Minutes > 0
	}
	return rec
}

// unran describes a job on a hosted label that is queued, or finished without
// ever reaching a runner for a cause other than being skipped or cancelled.
func unran(repo string, run workflowRun, j job) (HostedJob, bool) {
	i := slices.IndexFunc(j.Labels, config.HostedRunnerLabel)
	if i < 0 || j.RunnerName != "" || j.RunnerID != 0 || slices.Contains(j.Labels, "self-hosted") {
		return HostedJob{}, false
	}
	h := HostedJob{Repo: repo, RunID: run.ID, Attempt: cmp.Or(j.RunAttempt, run.RunAttempt), Name: j.Name, Label: j.Labels[i]}
	switch {
	case j.Status == "queued":
		return h, true
	case j.Status == "completed" && j.Conclusion != "success" && j.Conclusion != "skipped" && j.Conclusion != "neutral" && j.Conclusion != "cancelled":
		h.Conclusion, h.At = j.Conclusion, run.CreatedAt
		if j.CompletedAt != nil {
			h.At = *j.CompletedAt
		}
		return h, true
	}
	return HostedJob{}, false
}

func (u *usage) sumDone(minutes func(jobRecord) float64) float64 {
	var total float64
	for _, r := range u.done {
		total += minutes(r)
	}
	return total
}

// finished is every finished job an enrolled route counts this month.
func (u *usage) finished(minutes func(jobRecord) float64) float64 {
	total := u.sumDone(minutes)
	for _, r := range u.carried {
		total += minutes(r)
	}
	return total
}

// flag marks a job whose cost is unknown against the allowance it draws on.
func (u *usage) flag(r jobRecord) {
	if slices.ContainsFunc(r.Labels, isBlacksmith) {
		u.unpricedBlacksmith = u.unpricedBlacksmith || r.Unpriced || (r.Minutes > 0 && slices.ContainsFunc(r.Labels, blacksmithUnpriced.MatchString))
		return
	}
	u.unpricedGitHub = u.unpricedGitHub || r.Unpriced
}

func (u *usage) sum(minutes func(jobRecord) float64) float64 {
	total := u.sumDone(minutes)
	for _, r := range u.running {
		total += minutes(r)
	}
	return total
}

// monthUsage reads the jobs of runs created this month in every repository the
// owner has, caching completed jobs in StatePath.
func (c *Collector) monthUsage() (_ *usage, resultErr error) {
	now := c.now()
	st, err := c.loadState(now.Format("2006-01"))
	if err != nil {
		return nil, err
	}
	inventory := c.Inventory
	if inventory == nil {
		inventory = func() ([]github.Repo, error) { return c.GH.Repos(c.Owner, c.Org) }
	}
	repos, err := inventory()
	if err != nil {
		return nil, err
	}
	private := 0
	public := map[string]bool{}
	for _, repo := range repos {
		if repo.Private {
			private++
			continue
		}
		full := strings.ToLower(repo.Name)
		_, name, _ := strings.Cut(full, "/")
		public[full], public[name] = true, true
	}
	if private == 0 {
		return nil, fmt.Errorf("no private repositories visible; hosted job usage is unknown")
	}
	u := &usage{done: st.Jobs, public: public}
	changed := false
	defer func() {
		if changed {
			resultErr = errors.Join(resultErr, c.saveState(st))
		}
	}()
	enrolled := c.JobMinutes > 0
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	lastMonth, nextMonth := monthStart.AddDate(0, -1, 0), monthStart.AddDate(0, 1, 0)
	u.carried = st.Carried
	if u.carried == nil {
		u.carried = map[string]jobRecord{}
		st.Carried = u.carried
	}
	if st.Failed == nil {
		st.Failed = map[string]HostedJob{}
	}
	var queued []HostedJob
	// read counts one run's jobs. carried marks a run created before this month,
	// which only hosted-first routes count.
	read := func(r github.Repo, run workflowRun, carried bool) error {
		key := fmt.Sprintf("%d/%d", run.ID, run.RunAttempt)
		if st.Runs[key] || (carried && st.Prior[key]) {
			return nil
		}
		jobs, total, err := c.jobsTotal(r.Name, run.ID, "all")
		if github.IsNotFound(err) {
			// GitHub lists the run but not its jobs. Later checks read it again.
			u.unlisted = true
			return nil
		}
		if err != nil {
			return err
		}
		report := r.Private && c.HostedFirst != nil && c.HostedFirst(r.Name)
		// A short listing is never cached as finished, so later checks read it again.
		short := len(jobs) < total
		u.partial = u.partial || short
		done := run.Status == "completed" && !short
		if report && done && len(jobs) == 0 && (run.Conclusion == "failure" || run.Conclusion == "startup_failure") {
			changed = true
			st.Failed["run "+key] = HostedJob{Repo: r.Name, RunID: run.ID, Attempt: run.RunAttempt, Conclusion: run.Conclusion, At: run.CreatedAt}
		}
		// Re-running failed jobs lists the attempt's other jobs again under new,
		// higher ids with their original runner and times. Only the first was billed.
		slices.SortFunc(jobs, func(a, b job) int { return cmp.Compare(a.ID, b.ID) })
		ran := map[string]bool{}
		for _, j := range jobs {
			// A check that started before midnight can read a job that ended after
			// it. It bills next month, so that month must read the run again.
			if j.CompletedAt != nil && !j.CompletedAt.Before(nextMonth) {
				done = false
			}
			id := strconv.FormatInt(j.ID, 10)
			if j.RunnerName != "" && j.StartedAt != nil {
				original := j.Name + "\x00" + j.RunnerName + "\x00" + j.StartedAt.String()
				if ran[original] {
					// A copy is neither billed again nor a job that never ran.
					j.RunnerName, j.Conclusion = "", "skipped"
				}
				ran[original] = true
			}
			if report {
				if h, ok := unran(r.Name, run, j); ok {
					if h.Conclusion == "" {
						queued = append(queued, h)
					} else {
						changed = true
						st.Failed[id] = h
					}
				}
			}
			if _, ok := st.Jobs[id]; ok {
				continue
			}
			if _, ok := st.Carried[id]; ok {
				continue
			}
			switch {
			case j.Status == "completed" && carried:
				// Earlier completions billed last month.
				if j.CompletedAt == nil || !j.CompletedAt.Before(monthStart) {
					changed = true
					st.Carried[id] = finishedRecord(j, r.Private)
				}
			case j.Status == "completed":
				changed = true
				st.Jobs[id] = finishedRecord(j, r.Private)
			default:
				done = false
				if !carried {
					u.running = append(u.running, jobRecord{Labels: j.Labels, Minutes: ranMinutes(j, now), GitHub: r.Private && billedByGitHub(j)})
				}
				u.claim(j, r.Private, max(ranMinutes(j, now), c.JobMinutes))
			}
		}
		if done {
			changed = true
			st.Runs[key] = true
		}
		return nil
	}
	for _, r := range repos {
		repo := r.Name
		runs, short, err := c.runsMatching(repo, ">="+monthStart.Format(time.DateOnly), monthStart, now)
		if err != nil {
			return nil, err
		}
		u.partial = u.partial || short
		listed := map[int64]bool{}
		for _, run := range runs {
			listed[run.ID] = true
			if err := read(r, run, false); err != nil {
				return nil, err
			}
		}
		if !enrolled {
			continue
		}
		// Last month's runs can finish, or be rerun, and bill this month.
		earlier, short, err := c.runsMatching(repo, ">="+lastMonth.Format(time.DateOnly), lastMonth, monthStart.AddDate(0, 0, -1))
		if err != nil {
			return nil, err
		}
		u.partial = u.partial || short
		for _, run := range earlier {
			if listed[run.ID] {
				continue
			}
			listed[run.ID] = true
			// A run created since the first listing belongs to this month.
			if err := read(r, run, run.CreatedAt.Before(monthStart)); err != nil {
				return nil, err
			}
		}
		// So can older runs within their lifetime, in any status. The closed range
		// rarely changes, so its conditional read is mostly free.
		from, to := monthStart.Add(-runLifetime), lastMonth.AddDate(0, 0, -1)
		older, short, err := c.runsMatching(repo, from.Format(time.DateOnly)+".."+to.Format(time.DateOnly), from, to)
		if err != nil {
			return nil, err
		}
		u.partial = u.partial || short
		for _, run := range older {
			// One that finished before the month cannot bill it, so its jobs are
			// not read. A recent finish still is, for the hosted report.
			finished := run.Status == "completed" && !run.UpdatedAt.IsZero() && run.UpdatedAt.Before(monthStart.Add(-hostedReportWindow))
			if listed[run.ID] || finished {
				continue
			}
			listed[run.ID] = true
			if err := read(r, run, run.CreatedAt.Before(monthStart)); err != nil {
				return nil, err
			}
		}
		// A run still queued or running past that lifetime stays claimed.
		for _, status := range []string{"queued", "in_progress"} {
			active, err := c.queueRuns(repo, status)
			if err != nil {
				return nil, err
			}
			u.partial = u.partial || active.short
			for _, run := range active.runs {
				if listed[run.ID] {
					continue
				}
				listed[run.ID] = true
				if err := read(r, run, run.CreatedAt.Before(monthStart)); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, rec := range u.done {
		u.flag(rec)
	}
	for _, rec := range u.carried {
		u.flag(rec)
	}
	for id, h := range st.Failed {
		switch {
		case now.Sub(h.At) >= hostedReportWindow:
			delete(st.Failed, id)
		case c.HostedFirst != nil && c.HostedFirst(h.Repo):
			queued = append(queued, h)
		}
	}
	slices.SortFunc(queued, func(a, b HostedJob) int {
		return cmp.Or(cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.RunID, b.RunID), cmp.Compare(a.Name, b.Name))
	})
	u.hosted = queued
	return u, nil
}

// runSearchCap is the most runs the API returns for a query filtered by created or status.
const runSearchCap = 1000

// runsMatching lists runs matching a created filter. When they exceed the search
// cap it lists start's day (UTC) through end instead, one query per day. short
// reports a query that returned fewer runs than it counts.
func (c *Collector) runsMatching(repo, created string, start, end time.Time) (_ []workflowRun, short bool, _ error) {
	runs, total, err := c.runsTotal("/repos/" + repo + "/actions/runs?per_page=100&created=" + url.QueryEscape(created))
	if err != nil || total <= runSearchCap {
		return runs, missing(runs, total), err
	}
	runs = runs[:0]
	for day := start; !day.After(end); day = day.AddDate(0, 0, 1) {
		page, total, err := c.runsTotal("/repos/" + repo + "/actions/runs?per_page=100&created=" + day.Format(time.DateOnly))
		if err != nil {
			return nil, false, err
		}
		if total > runSearchCap {
			return nil, false, fmt.Errorf("%s: %d runs on %s exceed the API's %d-result cap", repo, total, day.Format(time.DateOnly), runSearchCap)
		}
		short = short || missing(page, total)
		runs = append(runs, page...)
	}
	return runs, short, nil
}

// missing reports fewer distinct runs than GitHub counts. A repeated run must
// not make up for a skipped one.
func missing(runs []workflowRun, total int) bool {
	ids := make(map[int64]bool, len(runs))
	for _, run := range runs {
		ids[run.ID] = true
	}
	return len(ids) < total
}

func (c *Collector) runs(path string) (listing, error) {
	runs, total, err := c.runsTotal(path)
	if err == nil && total > runSearchCap {
		return listing{}, fmt.Errorf("%s: %d runs exceed the API's %d-result cap", path, total, runSearchCap)
	}
	return listing{runs, missing(runs, total)}, err
}

// runsTotal also returns the first page's total_count. A run that leaves the list
// between pages shifts the next one past the reader and lowers later counts.
func (c *Collector) runsTotal(path string) ([]workflowRun, int, error) {
	var runs []workflowRun
	var total int
	err := c.GH.ConditionalPaginate(path, func(body []byte) error {
		var page struct {
			TotalCount   int           `json:"total_count"`
			WorkflowRuns []workflowRun `json:"workflow_runs"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		if total == 0 || page.TotalCount > runSearchCap {
			total = page.TotalCount
		}
		if total > runSearchCap {
			// Callers reject or split a capped query, so later pages are wasted requests.
			return github.ErrStop
		}
		runs = append(runs, page.WorkflowRuns...)
		return nil
	})
	return runs, total, err
}

func (c *Collector) jobs(repo string, runID int64, filter string) ([]job, error) {
	jobs, _, err := c.jobsTotal(repo, runID, filter)
	return jobs, err
}

// jobsTotal also returns how many jobs GitHub says the run has.
func (c *Collector) jobsTotal(repo string, runID int64, filter string) ([]job, int, error) {
	var jobs []job
	var total int
	path := fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?filter=%s&per_page=100", repo, runID, filter)
	err := c.GH.ConditionalPaginate(path, func(body []byte) error {
		var page struct {
			TotalCount int   `json:"total_count"`
			Jobs       []job `json:"jobs"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		total = page.TotalCount
		jobs = append(jobs, page.Jobs...)
		return nil
	})
	return jobs, total, err
}
