package collect

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// monthFake serves one private repository whose run 5 was created last month.
// now is 7 November 2026.
func monthFake(t *testing.T, jobs string) *fake {
	f := newFake(t)
	f.json("/orgs/acme/repos", `[{"full_name":"acme/app","private":true,"owner":{"login":"acme"}}]`)
	f.json("/organizations/acme/settings/billing/usage", `{"usageItems":[]}`)
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("created") == ">=2026-10-01" {
			fmt.Fprint(w, `{"workflow_runs":[{"id":5,"run_attempt":1,"status":"completed"},{"id":6,"run_attempt":1,"status":"completed"}]}`)
			return
		}
		fmt.Fprint(w, `{"workflow_runs":[]}`)
	}
	f.json("/repos/acme/app/actions/runs/5/jobs", `{"jobs":[`+jobs+`]}`)
	f.json("/repos/acme/app/actions/runs/6/jobs", `{"jobs":[]}`)
	return f
}

func ran(id int, label, group string, started, completed time.Time) string {
	stamp := func(at time.Time) string {
		if at.IsZero() {
			return "null"
		}
		return `"` + at.Format(time.RFC3339) + `"`
	}
	return fmt.Sprintf(`{"id":%d,"name":"j%d","status":"completed","conclusion":"success","labels":[%q],"runner_name":"r","runner_group_name":%q,"started_at":%s,"completed_at":%s}`,
		id, id, label, group, stamp(started), stamp(completed))
}

func TestLastMonthsRunsBillThisMonth(t *testing.T) {
	midnight := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	f := monthFake(t, strings.Join([]string{
		ran(50, "blacksmith-2vcpu-ubuntu-2404", "Default", midnight.Add(-time.Hour), midnight.Add(30*time.Minute)),
		ran(51, "blacksmith-2vcpu-ubuntu-2404", "Default", midnight.Add(-3*time.Hour), midnight.Add(-2*time.Hour)),
		ran(52, "ubuntu-latest", "GitHub Actions", midnight.Add(time.Hour), midnight.Add(time.Hour+5*time.Minute)),
	}, ","))
	c := f.collector("acme")
	c.JobMinutes = 10
	c.StatePath = filepath.Join(t.TempDir(), "cache.json")
	// Run 6 was finished when October's cache was written, so it is not read again.
	if err := os.WriteFile(c.StatePath, []byte(`{"month":"2026-10","jobs":{},"runs":{"6/1":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r := c.Observe(metered)
		if len(r.Errors) != 0 {
			t.Fatal(r.Errors)
		}
		// The routes that are not enrolled keep their totals.
		for name, want := range map[string]struct{ used, claimed float64 }{"blacksmith": {0, 90}, "github": {0, 5}} {
			s := r.States[name]
			if s.UsedMinutes != want.used || s.Claims == nil || s.Claims.Minutes != want.claimed || s.Claims.Unverified != "" {
				t.Fatalf("%s: used %v claims %+v", name, s.UsedMinutes, s.Claims)
			}
		}
	}
	if f.hits["/repos/acme/app/actions/runs/5/jobs"] != 1 || f.hits["/repos/acme/app/actions/runs/6/jobs"] != 0 {
		t.Fatalf("requests %v", f.hits)
	}
}

func TestARunCreatedDuringTheCheckBillsThisMonth(t *testing.T) {
	start := now.Add(-time.Hour)
	f := monthFake(t, ran(50, "blacksmith-2vcpu-ubuntu-2404", "Default", start, start.Add(5*time.Minute)))
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		// Run 5 appears only after this month was listed.
		if r.URL.Query().Get("created") == ">=2026-10-01" {
			fmt.Fprintf(w, `{"workflow_runs":[{"id":5,"run_attempt":1,"status":"completed","created_at":%q}]}`, start.Format(time.RFC3339))
			return
		}
		fmt.Fprint(w, `{"workflow_runs":[]}`)
	}
	c := f.collector("acme")
	c.JobMinutes = 10
	if s := c.Observe(metered).States["blacksmith"]; s.UsedMinutes != 5 {
		t.Fatalf("legacy total lost the run: used %v claims %+v", s.UsedMinutes, s.Claims)
	}
}

func TestRecentHostedFailuresSurviveTheMonthBoundary(t *testing.T) {
	f := monthFake(t, "")
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"workflow_runs":[]}`)
	}
	c := f.collector("acme")
	c.JobMinutes = 10
	c.HostedFirst = func(string) bool { return true }
	c.StatePath = filepath.Join(t.TempDir(), "cache.json")
	at := time.Date(2026, 10, 31, 23, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return at.Add(2 * time.Hour) }
	cache := fmt.Sprintf(`{"month":"2026-10","jobs":{},"runs":{"6/1":true},"failed":{"60":{"repo":"acme/app","run":6,"attempt":1,"name":"j60","label":"ubuntu-latest","conclusion":"failure","at":%q}}}`, at.Format(time.RFC3339))
	if err := os.WriteFile(c.StatePath, []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.Observe(metered).Hosted; len(got) != 1 || got[0].RunID != 6 {
		t.Fatalf("lost at the boundary: %+v", got)
	}
}

func TestMissingCostFailsClosed(t *testing.T) {
	at := now.Add(-time.Hour)
	for name, tt := range map[string]struct{ job, blocked string }{
		"finished without an end":      {ran(1, "ubuntu-latest", "GitHub Actions", at, time.Time{}), "github"},
		"finished without a start":     {ran(1, "blacksmith-2vcpu-ubuntu-2404", "Default", time.Time{}, at), "blacksmith"},
		"running without a start":      {`{"id":1,"status":"in_progress","labels":["ubuntu-latest"],"runner_name":"r","runner_group_name":"GitHub Actions"}`, "github"},
		"running elsewhere":            {`{"id":1,"status":"in_progress","labels":["home-ci"],"runner_name":"r"}`, ""},
		"never reached a runner":       {`{"id":1,"status":"completed","conclusion":"failure","labels":["ubuntu-latest"]}`, ""},
		"finished on macOS last month": {ran(1, "macos-latest", "GitHub Actions", at, at.Add(time.Minute)), "github"},
	} {
		t.Run(name, func(t *testing.T) {
			c := monthFake(t, tt.job).collector("acme")
			c.JobMinutes = 10
			r := c.Observe(metered)
			for provider, s := range r.States {
				if s.Claims == nil || (s.Claims.Unverified != "") != (provider == tt.blocked) {
					t.Errorf("%s: claims %+v", provider, s.Claims)
				}
			}
		})
	}
	for name, status := range map[string]int{"unlisted jobs": http.StatusNotFound, "failed read": http.StatusInternalServerError} {
		t.Run(name, func(t *testing.T) {
			f := monthFake(t, "")
			f.routes["/repos/acme/app/actions/runs/5/jobs"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
			c := f.collector("acme")
			c.JobMinutes = 10
			r := c.Observe(metered[1:])
			if s, ok := r.States["github"]; ok && (s.Claims == nil || s.Claims.Unverified == "") {
				t.Fatalf("proven despite %d: %+v", status, s.Claims)
			} else if !ok && r.Errors["github"] == "" {
				t.Fatal("no state and no error")
			}
		})
	}
}

func TestHostedJobsWithoutARunnerAreListed(t *testing.T) {
	job := func(id int, status, conclusion, label, runner string, completed time.Time) string {
		at := "null"
		if !completed.IsZero() {
			at = `"` + completed.Format(time.RFC3339) + `"`
		}
		return fmt.Sprintf(`{"id":%d,"name":"j%d","status":%q,"conclusion":%q,"labels":[%q],"runner_name":%q,"completed_at":%s}`, id, id, status, conclusion, label, runner, at)
	}
	recent, old := now.Add(-time.Hour), now.Add(-72*time.Hour)
	f := monthFake(t, "")
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("created") == ">=2026-11-01" {
			fmt.Fprintf(w, `{"workflow_runs":[{"id":5,"run_attempt":1,"status":"completed","conclusion":"failure"},{"id":6,"run_attempt":1,"status":"completed","conclusion":"startup_failure","created_at":%q}]}`, recent.Format(time.RFC3339))
			return
		}
		fmt.Fprint(w, `{"workflow_runs":[]}`)
	}
	f.json("/repos/acme/app/actions/runs/5/jobs", `{"jobs":[`+strings.Join([]string{
		job(1, "completed", "failure", "ubuntu-latest", "", recent),
		job(2, "completed", "failure", "ubuntu-latest", "r", recent),
		job(3, "completed", "cancelled", "ubuntu-latest", "", recent),
		job(4, "completed", "skipped", "ubuntu-latest", "", recent),
		job(5, "completed", "failure", "home-ci", "", recent),
		job(6, "completed", "failure", "ubuntu-latest", "", old),
		job(7, "queued", "", "blacksmith-2vcpu-ubuntu-2404", "", time.Time{}),
	}, ",")+`]}`)
	c := f.collector("acme")
	c.JobMinutes = 10
	c.HostedFirst = func(repo string) bool { return repo == "acme/app" }
	c.StatePath = filepath.Join(t.TempDir(), "cache.json")
	list := func() (out []string) {
		for _, h := range c.Observe(metered).Hosted {
			out = append(out, fmt.Sprintf("%d/%s/%s", h.RunID, h.Name, h.Conclusion))
		}
		return out
	}
	// Run 5 is finished after the first check, yet its failure stays listed.
	first := list()
	if got := strings.Join(first, " "); got != "5/j1/failure 5/j7/ 6//startup_failure" {
		t.Fatalf("first check: %s", got)
	}
	f.json("/repos/acme/app/actions/runs/5/jobs", `{"jobs":[]}`)
	if got := strings.Join(list(), " "); got != "5/j1/failure 6//startup_failure" {
		// A queued job keeps the attempt unfinished, so it is read and can clear.
		t.Fatalf("second check: %s", got)
	}
	c.HostedFirst = nil
	if got := list(); len(got) != 0 {
		t.Fatalf("not enrolled: %v", got)
	}
}

type datedRun struct {
	id                        int
	status, created, finished string // dates as 2006-01-02
}

// datedRuns serves a repository's run list, filtered by status or by GitHub's
// created syntax, and records each created filter it was asked for.
func datedRuns(f *fake, asked *[]string, runs []datedRun) {
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		created, status := r.URL.Query().Get("created"), r.URL.Query().Get("status")
		if created != "" {
			*asked = append(*asked, created)
		}
		var out []string
		for _, run := range runs {
			from, to, ranged := strings.Cut(created, "..")
			switch {
			case status != "" && run.status != status,
				ranged && (run.created < from || run.created > to),
				!ranged && strings.HasPrefix(created, ">=") && run.created < created[2:]:
				continue
			}
			updated := run.created
			if run.finished != "" {
				updated = run.finished
			}
			out = append(out, fmt.Sprintf(`{"id":%d,"run_attempt":1,"status":%q,"created_at":"%sT12:00:00Z","updated_at":"%sT12:00:00Z"}`, run.id, run.status, run.created, updated))
		}
		fmt.Fprintf(w, `{"total_count":%d,"workflow_runs":[%s]}`, len(out), strings.Join(out, ","))
	}
}

// A run can wait for approval or run for 35 days, and be rerun for 30 days, so
// one created up to 65 days before the month can still bill it.
func TestRunsOlderThanLastMonthBillThisMonth(t *testing.T) {
	f := monthFake(t, "")
	var asked []string
	runs := []datedRun{
		{id: 10, status: "requested", created: "2026-09-20"},
		{id: 11, status: "pending", created: "2026-09-15"},
		{id: 12, status: "waiting", created: "2026-09-03"},
		{id: 13, status: "queued", created: "2026-08-28"},
		{id: 14, status: "in_progress", created: "2026-09-30"},
		// Approved this month and finished between two checks.
		{id: 15, status: "completed", created: "2026-09-10", finished: "2026-11-02"},
		{id: 16, status: "completed", created: "2026-09-10", finished: "2026-09-11"},
	}
	datedRuns(f, &asked, runs)
	for _, run := range runs {
		job := fmt.Sprintf(`{"id":%d,"status":%q,"labels":["ubuntu-latest"],"runner_group_name":"GitHub Actions","started_at":%q}`, run.id*10, run.status, ts(time.Minute))
		if run.status == "completed" {
			at := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
			job = ran(run.id*10, "ubuntu-latest", "GitHub Actions", at.Add(-5*time.Minute), at)
		}
		f.json(fmt.Sprintf("/repos/acme/app/actions/runs/%d/jobs", run.id), `{"jobs":[`+job+`]}`)
	}
	c := f.collector("acme")
	c.JobMinutes = 10
	c.StatePath = filepath.Join(t.TempDir(), "cache.json")
	for range 2 {
		s := c.Observe(metered[1:]).States["github"]
		// Five unfinished jobs and the five minutes run 15 took.
		if s.Claims == nil || s.Claims.Minutes != 55 || s.Claims.Unverified != "" {
			t.Fatalf("claims %+v", s.Claims)
		}
	}
	if f.hits["/repos/acme/app/actions/runs/15/jobs"] != 1 || f.hits["/repos/acme/app/actions/runs/16/jobs"] != 0 {
		t.Fatalf("requests %v", f.hits)
	}

	asked = nil
	legacy := f.collector("acme")
	legacy.Observe(metered)
	if !slices.Equal(asked, []string{">=2026-11-01"}) {
		t.Fatalf("without hosted-first the list reads changed: %v", asked)
	}
}

// The job ends after midnight but the check that reads it started before, so the
// old month's cache must not mark its run as finished.
func TestACheckStraddlingTheMonthEndKeepsLateJobs(t *testing.T) {
	midnight := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for name, created := range map[string]string{"run of that month": "2026-10-31", "run of the month before": "2026-09-30"} {
		t.Run(name, func(t *testing.T) {
			f := monthFake(t, ran(50, "ubuntu-latest", "GitHub Actions", midnight.Add(-time.Minute), midnight.Add(4*time.Minute)))
			var asked []string
			datedRuns(f, &asked, []datedRun{{id: 5, status: "completed", created: created, finished: "2026-11-01"}})
			c := f.collector("acme")
			c.JobMinutes = 10
			c.StatePath = filepath.Join(t.TempDir(), "cache.json")
			c.Now = func() time.Time { return midnight.Add(-time.Second) }
			c.Observe(metered[1:])
			c.Now = func() time.Time { return midnight.Add(time.Hour) }
			if s := c.Observe(metered[1:]).States["github"]; s.Claims == nil || s.Claims.Minutes != 5 {
				t.Fatalf("claims %+v", s.Claims)
			}
		})
	}
}
