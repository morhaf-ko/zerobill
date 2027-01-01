package collect

import (
	"fmt"

	"github.com/morhaf-ko/zerobill/internal/discover"
)

// AdmitsRepository reports why an enrolled repository's jobs may not be routed to
// the shared label, or "" when VerifiedQueue could verify them.
func (c *Collector) AdmitsRepository(s QueueScope, t TrustedRepo) (string, error) {
	reason, err := c.identity(s.OwnerID, t)
	if err != nil || reason != "" {
		return reason, err
	}
	return discover.SharedPool(c.GH, t.Name, s.Label, t.Workflows)
}

// AdmitsRun applies VerifiedQueue's trust rule to one run before recovery reruns
// it on the shared label, where an unverified run withholds its whole repository.
func (c *Collector) AdmitsRun(t TrustedRepo, id int64) (string, error) {
	var run workflowRun
	if err := c.GH.Get(fmt.Sprintf("/repos/%s/actions/runs/%d", t.Name, id), &run); err != nil {
		return "", err
	}
	return c.untrusted(t, run.work(nil), map[string]string{})
}
