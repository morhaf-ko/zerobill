package collect

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/morhaf-ko/zerobill/internal/github"
)

// TrustedRepo is a repository the operator reviewed for the shared label.
type TrustedRepo struct {
	ID   int64
	Name string // owner/name
	// Workflows maps each reviewed workflow path to the Git blob SHAs reviewed
	// for it.
	Workflows map[string][]string
}

// QueueScope is what one owner enrolled.
type QueueScope struct {
	OwnerID int64
	Label   string // the shared label
	Repos   []TrustedRepo
	// InfraLabel, when set, counts this owner's Casa infrastructure jobs.
	InfraLabel string
}

// QueuedJob is a verified, unassigned attempt.
type QueuedJob struct {
	Repo, RunID, JobID int64
	Attempt            int
	CreatedAt          time.Time
}

// Queue is one poll of an owner's queue.
type Queue struct {
	Jobs []QueuedJob // oldest first
	// Infrastructure counts queued and running jobs on InfraLabel in the owner's
	// private repositories, -1 when it was not or could not be counted.
	Infrastructure int
	// Withheld says why an enrolled repository contributes no jobs.
	Withheld map[int64]string
	Alerts   []string
}

// Statuses in the order a run moves through them, so one that advances between
// reads is still seen. A run that is requested, or waiting on an approval or a
// concurrency group, can still hold queued and running jobs.
var liveStatuses = []string{"requested", "pending", "waiting", "queued", "in_progress"}

var jobStatuses = []string{"queued", "in_progress", "completed", "waiting", "pending", "requested"}

// A trial threshold for warning about a job that GitHub drops once it has been
// queued on self-hosted runners for 24 hours.
const queueWarnAge = 12 * time.Hour

// GitHub adds these to every self-hosted runner, so a shared listener has them.
var defaultLabels = []string{"self-hosted", "linux", "x64", "arm64"}

// VerifiedQueue reads the queue of one owner's enrolled repositories. It checks
// visibility and stable IDs, and that each run a shared listener could take uses
// a reviewed workflow from the repository itself, at a commit GitHub reports. An
// error means the queue is unknown.
//
// GitHub gives a listener any queued job in its repository whose labels it has,
// so one unverified job, or a queue that could not be read whole, withholds the
// whole repository. A waiting, pending or requested job can be queued right
// after the poll, so it is verified too, but only queued jobs are returned. A job
// whose creation time queueAge rejects is not returned either.
//
// Alerts also name each repository's oldest queued job on the label once it was
// created queueWarnAge ago, whether or not it is returned.
//
// It needs Metadata, Actions and Contents read. Poll with conditional reads
// enabled, or the request budget will not last, and leave the client to this call
// meanwhile. Inventory, when set, must list afresh.
func (c *Collector) VerifiedQueue(s QueueScope) (Queue, error) {
	q := Queue{Infrastructure: -1, Withheld: map[int64]string{}}
	if c.Owner == "" || s.OwnerID <= 0 || s.Label == "" || strings.EqualFold(s.Label, s.InfraLabel) {
		return q, errors.New("owner, owner ID and a shared label distinct from infrastructure required")
	}
	ids := map[int64]bool{}
	for _, t := range s.Repos {
		if t.ID <= 0 || ids[t.ID] || !github.InOwnerScope(c.Owner, t.Name) {
			return q, errors.New("enrolled repository without an ID, repeated or outside the owner")
		}
		ids[t.ID] = true
	}
	// Every call reads the queue again, and each repository once.
	list := c.liveQueue
	if len(s.Repos) == 1 && s.InfraLabel == "" {
		list = c.runnerQueue
	}
	queues := map[string]repoQueue{}
	read := func(repo string) (repoQueue, error) {
		key := strings.ToLower(repo)
		if live, ok := queues[key]; ok {
			return live, nil
		}
		live, err := list(repo)
		if err == nil {
			queues[key] = live
		}
		return live, err
	}
	for _, t := range s.Repos {
		reason, err := c.identity(s.OwnerID, t)
		if err == nil && reason == "" {
			var live repoQueue
			if live, err = read(t.Name); err == nil {
				reason, err = c.enrolled(s.Label, t, live, &q)
			}
		}
		if err != nil {
			return Queue{}, err
		}
		if reason != "" {
			q.Withheld[t.ID] = reason
		}
	}
	slices.SortStableFunc(q.Jobs, func(a, b QueuedJob) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.JobID, b.JobID))
	})
	if s.InfraLabel != "" {
		n, err := c.infrastructure(s.InfraLabel, read)
		if err != nil {
			// It only gates Casa, so the verified jobs stand.
			n = -1 // never a partial count
			q.Alerts = append(q.Alerts, "infrastructure demand unknown: "+err.Error())
		}
		q.Infrastructure = n
	}
	return q, nil
}

// identity reports why a repository is no longer the one that was reviewed.
func (c *Collector) identity(ownerID int64, t TrustedRepo) (string, error) {
	var repo struct {
		ID         int64  `json:"id"`
		FullName   string `json:"full_name"`
		Visibility string `json:"visibility"`
		Private    bool   `json:"private"`
		Archived   bool   `json:"archived"`
		Owner      struct {
			ID int64 `json:"id"`
		} `json:"owner"`
	}
	err := c.GH.ConditionalGet("/repos/"+t.Name, &repo)
	switch {
	case github.IsNotFound(err):
		return "repository is not visible", nil
	case err != nil:
		return "", err
	case repo.ID != t.ID || repo.Owner.ID != ownerID || !strings.EqualFold(repo.FullName, t.Name):
		return "repository was renamed, replaced or transferred", nil
	case !repo.Private || repo.Visibility != "private":
		return "repository is not private", nil
	case repo.Archived:
		return "repository is archived", nil
	}
	return "", nil
}

// liveRun is an unfinished run and the jobs GitHub listed for it.
type liveRun struct {
	workflowRun
	jobs []job
}

// repoQueue is one read of a repository's unfinished runs.
type repoQueue struct {
	runs []liveRun
	// gap says why the read cannot be taken as the whole queue, empty when it can.
	gap string
}

func (q *repoQueue) recordGap(format string, args ...any) {
	if q.gap == "" {
		q.gap = fmt.Sprintf(format, args...)
	}
}

// liveQueue reads a repository's unfinished runs and their jobs. Anything that
// could hide a job or its labels leaves a gap, which nothing read later clears.
// Jobs are read only after every run list: a run can have none when it is first
// listed and get them as it moves to a later status.
func (c *Collector) liveQueue(repo string) (repoQueue, error) {
	var q repoQueue
	var found []workflowRun
	first := map[int64]workflowRun{}
	for _, status := range liveStatuses {
		var runs []workflowRun
		listed := map[int64]bool{}
		complete, err := c.counted("/repos/"+repo+"/actions/runs?status="+status+"&per_page=100", func(p countedPage) (n int) {
			for _, run := range p.Runs {
				if !listed[run.ID] {
					listed[run.ID] = true
					runs = append(runs, run)
					n++
				}
			}
			return n
		})
		if err != nil {
			return q, err
		}
		if !complete {
			q.recordGap("the %s run list is truncated or uncounted", status)
		}
		for _, run := range runs {
			seen, ok := first[run.ID]
			switch {
			case !ok:
				first[run.ID] = run
				found = append(found, run)
			case seen.RunAttempt != run.RunAttempt:
				q.recordGap("run %d changed attempt during the read", run.ID)
			case seen.Event != run.Event || seen.Path != run.Path || seen.HeadSHA != run.HeadSHA ||
				seen.HeadRepository != run.HeadRepository || len(seen.Referenced) != len(run.Referenced):
				q.recordGap("run %d changed its commit or workflow during the read", run.ID)
			}
		}
	}
	return c.readLiveJobs(repo, found, q)
}

func (c *Collector) readLiveJobs(repo string, found []workflowRun, q repoQueue) (repoQueue, error) {
	for _, run := range found {
		if run.Status == "completed" {
			continue
		}
		if run.ID <= 0 || run.RunAttempt <= 0 {
			q.recordGap("a run has no ID or attempt")
			continue
		}
		var jobs []job
		seen := map[int64]bool{}
		complete, err := c.counted(fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?filter=latest&per_page=100", repo, run.ID), func(p countedPage) (n int) {
			for _, j := range p.Jobs {
				if !seen[j.ID] {
					seen[j.ID] = true
					jobs = append(jobs, j)
					n++
				}
			}
			return n
		})
		if github.IsNotFound(err) {
			q.recordGap("GitHub cannot list run %d's jobs", run.ID)
			continue
		}
		if err != nil {
			return q, err
		}
		if !complete {
			q.recordGap("run %d's job list is truncated or uncounted", run.ID)
		}
		for _, j := range jobs {
			switch {
			case j.ID <= 0:
				q.recordGap("run %d has a job without an ID", run.ID)
			case j.RunAttempt != run.RunAttempt:
				q.recordGap("run %d job %d is from another attempt or has none", run.ID, j.ID)
			case !slices.Contains(jobStatuses, j.Status):
				q.recordGap("run %d job %d has no known status", run.ID, j.ID)
			case j.Status != "completed" && len(j.Labels) == 0:
				q.recordGap("run %d job %d has no labels", run.ID, j.ID)
			}
		}
		q.runs = append(q.runs, liveRun{run, jobs})
	}
	return q, nil
}

type countedPage struct {
	Total *int          `json:"total_count"`
	Runs  []workflowRun `json:"workflow_runs"`
	Jobs  []job         `json:"jobs"`
}

// counted reads every page of a run or job list. add returns how many new items
// a page held. It reports false unless they add up to one total_count.
func (c *Collector) counted(path string, add func(countedPage) int) (bool, error) {
	total, got, complete := -1, 0, true
	err := c.GH.ConditionalPaginate(path, func(body []byte) error {
		var page countedPage
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		if page.Total == nil || (total >= 0 && *page.Total != total) {
			complete = false
		} else {
			total = *page.Total
		}
		got += add(page)
		return nil
	})
	return complete && got == total, err
}

// enrolled adds a repository's verified jobs to q, or returns why none of them
// may have a listener.
func (c *Collector) enrolled(label string, t TrustedRepo, live repoQueue, q *Queue) (string, error) {
	now := c.now()
	// Before anything can withhold the repository: its jobs age all the same.
	warnAging(label, t.Name, live, now, q)
	if live.gap != "" {
		return live.gap, nil
	}
	var jobs []QueuedJob
	blobs := map[string]string{}
	for _, run := range live.runs {
		for _, j := range run.jobs {
			// A listener may hold it, and nobody can say which job it was given.
			if j.Status == "in_progress" && j.RunnerID == 0 && j.RunnerName == "" && !foreignLabel(label, j.Labels) {
				return fmt.Sprintf("run %d job %d is running on an unnamed runner", run.ID, j.ID), nil
			}
			if j.Status == "completed" || j.Status == "in_progress" || j.RunnerID != 0 || j.RunnerName != "" {
				continue
			}
			shared := hasJobLabel(j.Labels, label)
			skip := func(why string) {
				q.Alerts = append(q.Alerts, fmt.Sprintf("%s run %d job %d skipped: %s", t.Name, run.ID, j.ID, why))
			}
			if foreignLabel(label, j.Labels) {
				if shared {
					skip("it asks for a label no shared listener has")
				}
				continue
			}
			reason, err := c.untrusted(t, run.work(j.Labels), blobs)
			if err != nil || reason != "" {
				return reason, err
			}
			_, unaged := queueAge(j, run.workflowRun, now)
			switch {
			case !shared:
			case hasJobLabel(j.Labels, "x64") || hasJobLabel(j.Labels, "arm64"):
				skip("the shared label cannot promise an architecture")
			case j.Status != "queued": // verified above, but not demand yet
			case unaged != "": // warnAging reports it
			default:
				jobs = append(jobs, QueuedJob{Repo: t.ID, RunID: run.ID, JobID: j.ID, Attempt: run.RunAttempt, CreatedAt: j.CreatedAt})
			}
		}
	}
	q.Jobs = append(q.Jobs, jobs...)
	return "", nil
}

// foreignLabel reports a label no shared listener has, so GitHub cannot give one
// the job.
func foreignLabel(label string, labels []string) bool {
	return slices.ContainsFunc(labels, func(l string) bool {
		return !strings.EqualFold(l, label) && !hasJobLabel(defaultLabels, l)
	})
}

// warnAging reports a repository's queued jobs on label whose age is unknown, and
// the oldest one created at least queueWarnAge ago. No text holds an age, so it
// stays the same from poll to poll.
func warnAging(label, repo string, live repoQueue, now time.Time, q *Queue) {
	var oldest job
	var oldestRun int64 // zero until a job is old enough, as no listed run has that ID
	for _, run := range live.runs {
		for _, j := range run.jobs {
			if j.Status != "queued" || !hasJobLabel(j.Labels, label) {
				continue
			}
			switch age, unknown := queueAge(j, run.workflowRun, now); {
			case unknown != "":
				q.Alerts = append(q.Alerts, fmt.Sprintf("%s run %d job %d skipped: %s", repo, run.ID, j.ID, unknown))
			case age < queueWarnAge:
			case oldestRun == 0 || cmp.Or(j.CreatedAt.Compare(oldest.CreatedAt), cmp.Compare(j.ID, oldest.ID)) < 0:
				oldest, oldestRun = j, run.ID
			}
		}
	}
	if oldestRun != 0 {
		q.Alerts = append(q.Alerts, fmt.Sprintf("%s run %d job %d is still queued %.0f hours or more after its creation at %s; GitHub allows a self-hosted job 24 hours in the queue",
			repo, oldestRun, oldest.ID, queueWarnAge.Hours(), oldest.CreatedAt.UTC().Format(time.RFC3339)))
	}
}

// untrusted reports why a run's workflow cannot be shown to be one the operator
// reviewed.
func (c *Collector) untrusted(t TrustedRepo, run Work, blobs map[string]string) (string, error) {
	reviewed := t.Workflows[run.Path]
	switch {
	case run.HeadRepo != t.ID:
		return "a run comes from a fork or an unknown repository", nil
	case run.Event == "pull_request":
		// The run used a merge commit that its record does not name, and the
		// target branch may have moved since. Neither commit proves what ran.
		return "a pull_request run uses a merge commit GitHub does not report, so its workflow cannot be proved", nil
	case run.Event != "push" && run.Event != "workflow_dispatch":
		return fmt.Sprintf("a run was started by %q, and only push and workflow_dispatch are supported", run.Event), nil
	case run.Referenced != 0:
		return "a run calls a reusable workflow, which is not verified", nil
	case len(reviewed) == 0:
		return "a run uses a workflow that was not reviewed", nil
	case run.HeadSHA == "":
		return "a run has no commit", nil
	}
	sha, err := c.blob(t.Name, run.Path, run.HeadSHA, blobs)
	if err != nil {
		return "", err
	}
	// A missing file has no SHA, which must not match an empty roster element.
	if sha == "" || !slices.Contains(reviewed, sha) {
		return "a run's workflow differs from the reviewed revisions", nil
	}
	return "", nil
}

// blob returns a file's Git blob SHA at ref, empty when it does not exist.
func (c *Collector) blob(repo, path, ref string, blobs map[string]string) (string, error) {
	u := "/repos/" + repo + "/contents/" + (&url.URL{Path: path}).EscapedPath() + "?ref=" + url.QueryEscape(ref)
	if sha, ok := blobs[u]; ok {
		return sha, nil
	}
	var file struct {
		SHA string `json:"sha"`
	}
	if err := c.GH.ConditionalGet(u, &file); err != nil && !github.IsNotFound(err) {
		return "", err
	}
	blobs[u] = file.SHA
	return file.SHA, nil
}

// infrastructure counts from the inventory rather than the enrollment, so a
// repository nobody enrolled still holds its Casa slot. Any gap in a repository's
// queue leaves the count unknown.
func (c *Collector) infrastructure(label string, read func(string) (repoQueue, error)) (int, error) {
	inventory := c.Inventory
	if inventory == nil {
		inventory = func() ([]github.Repo, error) { return c.GH.Repos(c.Owner, c.Org) }
	}
	repos, err := inventory()
	if err != nil {
		return 0, err
	}
	n, private := 0, false
	for _, repo := range repos {
		if !repo.Private {
			continue
		}
		if !github.InOwnerScope(c.Owner, repo.Name) {
			return 0, errors.New("repository outside queue scope")
		}
		private = true
		live, err := read(repo.Name)
		if err != nil {
			return 0, err
		}
		if live.gap != "" {
			return 0, fmt.Errorf("%s: %s", repo.Name, live.gap)
		}
		for _, run := range live.runs {
			for _, j := range run.jobs {
				if (j.Status == "queued" || j.Status == "in_progress") && hasJobLabel(j.Labels, label) {
					n++
				}
			}
		}
	}
	if !private {
		return 0, errors.New("no private repositories visible")
	}
	return n, nil
}

// GitHub matches runner labels without case.
func hasJobLabel(labels []string, label string) bool {
	return slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(l, label) })
}
