package collect

import (
	"errors"
	"slices"
	"strings"
)

// PendingJob identifies an unassigned attempt. It grants no registration rights.
type PendingJob struct {
	Repo         string
	RunID, JobID int64
	Attempt      int
}

// PendingJobs shares one observation's queue reads. Recovery candidates omit
// fresh jobs and include whole runs, so they cannot measure cold-start demand.
func (c *Collector) PendingJobs(label string) ([]PendingJob, error) {
	if c.Owner == "" || label == "" || c.Reads == nil {
		return nil, errors.New("owner, label and fresh queue scope required")
	}
	var out []PendingJob
	seen := map[PendingJob]bool{}
	for _, repo := range c.Repositories {
		for _, status := range []string{"queued", "in_progress"} {
			owner, name, ok := strings.Cut(repo, "/")
			if !ok || !strings.EqualFold(owner, c.Owner) || name == "" || strings.ContainsAny(name, "/?#%") || name == "." || name == ".." {
				return nil, errors.New("repository outside queue scope")
			}
			runs, err := c.queueRuns(repo, status)
			if err != nil {
				return nil, err
			}
			for _, r := range runs {
				if r.ID <= 0 || r.RunAttempt <= 0 || (r.Status != "queued" && r.Status != "in_progress") {
					continue
				}
				jobs, err := c.queueJobs(repo, r.ID)
				if err != nil {
					return nil, err
				}
				for _, j := range jobs {
					if j.ID <= 0 || j.RunAttempt != r.RunAttempt || j.Status != "queued" || j.RunnerID != 0 || j.RunnerName != "" || !slices.Contains(j.Labels, label) {
						continue
					}
					k := PendingJob{Repo: repo, RunID: r.ID, JobID: j.ID, Attempt: r.RunAttempt}
					if !seen[k] {
						out = append(out, k)
						seen[k] = true
					}
				}
			}
		}
	}
	return out, nil
}
