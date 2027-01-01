package collect

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/morhaf-ko/zerobill/internal/github"
)

// RunnerJob is a job GitHub records against a runner.
type RunnerJob struct {
	RunID, JobID int64
	Attempt      int
	RunnerID     int64
	RunnerName   string
	Done         bool
	Work         Work
}

// Work is what a job runs and asks for, as the read that found it showed, so it
// can be checked without reading the queue again.
type Work struct {
	Event, Path, HeadSHA string
	HeadRepo             int64
	Referenced           int // reusable workflows the run calls
	Labels               []string
}

func (r workflowRun) work(labels []string) Work {
	return Work{Event: r.Event, Path: r.Path, HeadSHA: r.HeadSHA, HeadRepo: r.HeadRepository.ID,
		Referenced: len(r.Referenced), Labels: labels}
}

func runnerJob(run workflowRun, j job) RunnerJob {
	return RunnerJob{RunID: run.ID, JobID: j.ID, Attempt: j.RunAttempt, RunnerID: j.RunnerID,
		RunnerName: j.RunnerName, Done: j.Status == "completed", Work: run.work(j.Labels)}
}

// VerifyAssigned applies VerifiedQueue's repository, label and workflow checks to
// a job GitHub already put on a runner. It returns why the job is not shown to be
// reviewed work, empty when it is. An error means the evidence could not be read.
// It cannot stop the job: it only says what it was.
func (c *Collector) VerifyAssigned(ownerID int64, label string, t TrustedRepo, w Work) (string, error) {
	reason, err := c.identity(ownerID, t)
	switch {
	case err != nil || reason != "":
		return reason, err
	case len(w.Labels) == 0 || foreignLabel(label, w.Labels):
		return "the job does not ask only for labels a shared listener has", nil
	}
	return c.untrusted(t, w, map[string]string{})
}

// A small repository fits in one response. Never infer absence from a
// partial history, since a rerun can belong to an arbitrarily old run.
func (c *Collector) runnerQueue(repo string) (repoQueue, error) {
	var p countedPage
	if err := c.GH.ConditionalGet("/repos/"+repo+"/actions/runs?per_page=100", &p); err != nil {
		return repoQueue{}, err
	}
	if p.Total == nil || p.Runs == nil || *p.Total != len(p.Runs) || len(p.Runs) >= 100 {
		return c.liveQueue(repo)
	}
	seen := make(map[int64]bool, len(p.Runs))
	for _, r := range p.Runs {
		if r.ID <= 0 || seen[r.ID] || (r.Status != "completed" && !slices.Contains(liveStatuses, r.Status)) {
			return c.liveQueue(repo)
		}
		seen[r.ID] = true
	}
	return c.readLiveJobs(repo, p.Runs, repoQueue{})
}

// RunnerJobs lists the jobs of a repository's unfinished runs that name a
// runner. A non-empty gap says why the list cannot show that a runner has no
// job. It reads the same queue as VerifiedQueue, with the same client rules.
func (c *Collector) RunnerJobs(repo string) (jobs []RunnerJob, gap string, err error) {
	live, err := c.runnerQueue(repo)
	if err != nil {
		return nil, "", err
	}
	gap = live.gap
	for _, run := range live.runs {
		for _, j := range run.jobs {
			switch {
			case j.RunnerID != 0 || j.RunnerName != "":
				jobs = append(jobs, runnerJob(run.workflowRun, j))
			case j.Status == "in_progress" && gap == "":
				gap = fmt.Sprintf("run %d job %d is running on an unnamed runner", run.ID, j.ID)
			}
		}
	}
	return jobs, gap, nil
}

// FinishedJob looks for the job a runner ran among the jobs of the 100 newest
// completed runs, and returns nil if it is not there. Not finding one proves
// nothing.
func (c *Collector) FinishedJob(repo string, runnerID int64, name string, registered time.Time) (*RunnerJob, error) {
	var page struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	if err := c.GH.ConditionalGet("/repos/"+repo+"/actions/runs?status=completed&per_page=100", &page); err != nil {
		return nil, err
	}
	for _, run := range page.Runs {
		// A rerun can predate the runner, so use its last update and allow
		// a minute for clock skew. Missing timestamps still require a lookup.
		if !run.UpdatedAt.IsZero() && run.UpdatedAt.Before(registered.Add(-time.Minute)) {
			continue
		}
		jobs, err := c.jobs(repo, run.ID, "all")
		if github.IsNotFound(err) {
			continue // deleted, or a run whose jobs GitHub cannot list
		}
		if err != nil {
			return nil, err
		}
		for _, j := range jobs {
			if j.RunnerID == runnerID && strings.EqualFold(j.RunnerName, name) {
				found := runnerJob(run, j)
				return &found, nil
			}
		}
	}
	return nil, nil
}
