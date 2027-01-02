package collect

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type m = map[string]any

const ciPath = ".github/workflows/ci.yml"

// enrolledQueue is one private repository with one queued job on the shared
// label. Cases change it before the poll.
type enrolledQueue struct {
	repo   m
	run    m
	job    m
	blobs  map[string]string // ref to blob SHA
	status map[string]int    // path suffix to a failing status
}

func newEnrolledQueue() *enrolledQueue {
	return &enrolledQueue{
		repo: m{"id": 10, "full_name": "acme/app", "private": true, "visibility": "private", "owner": m{"id": 1}},
		run: m{"id": 7, "run_attempt": 2, "status": "queued", "event": "push", "path": ciPath, "head_sha": "abc",
			"head_repository": m{"id": 10}},
		job:   m{"id": 8, "run_attempt": 2, "status": "queued", "labels": []string{"shared"}, "created_at": ts(0)},
		blobs: map[string]string{"abc": "reviewed"}, status: map[string]int{},
	}
}

// verifiedListing is a complete counted page.
func verifiedListing[T any](field string, items ...T) m {
	if items == nil {
		items = []T{}
	}
	return m{"total_count": len(items), field: items}
}

func reply(f *fake, path string, body any) {
	f.routes[path] = func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(body) }
}

func (e *enrolledQueue) serve(t *testing.T) *fake {
	f := newFake(t)
	serve := func(path string, body func(*http.Request) any) {
		f.routes[path] = func(w http.ResponseWriter, r *http.Request) {
			for suffix, code := range e.status {
				if strings.HasSuffix(r.URL.Path, suffix) {
					w.WriteHeader(code)
					return
				}
			}
			if err := json.NewEncoder(w).Encode(body(r)); err != nil {
				t.Error(err)
			}
		}
	}
	serve("/repos/acme/app", func(*http.Request) any { return e.repo })
	serve("/repos/acme/app/actions/runs", func(r *http.Request) any {
		if status := r.URL.Query().Get("status"); status == "" || status == e.run["status"] {
			return verifiedListing("workflow_runs", e.run)
		}
		return verifiedListing[m]("workflow_runs")
	})
	serve("/repos/acme/app/actions/runs/7/jobs", func(*http.Request) any { return verifiedListing("jobs", e.job) })
	f.routes["/repos/acme/app/contents/"+ciPath] = func(w http.ResponseWriter, r *http.Request) {
		sha, ok := e.blobs[r.URL.Query().Get("ref")]
		code := e.status["ci.yml"]
		if code == 0 && !ok {
			code = http.StatusNotFound
		}
		if code != 0 {
			w.WriteHeader(code)
			return
		}
		_ = json.NewEncoder(w).Encode(m{"sha": sha})
	}
	return f
}

var sharedScope = QueueScope{OwnerID: 1, Label: "shared", Repos: []TrustedRepo{
	{ID: 10, Name: "acme/app", Workflows: map[string][]string{ciPath: {"older", "reviewed"}}},
}}

func TestVerifiedQueue(t *testing.T) {
	labels := func(l ...string) func(*enrolledQueue) {
		return func(e *enrolledQueue) { e.job["labels"] = l }
	}
	for name, tt := range map[string]struct {
		change   func(*enrolledQueue)
		jobs     int
		withheld string
		alert    string
		fails    bool
	}{
		"push":                        {change: func(*enrolledQueue) {}, jobs: 1},
		"manual":                      {change: func(e *enrolledQueue) { e.run["event"] = "workflow_dispatch" }, jobs: 1},
		"default labels and any case": {change: labels("Self-Hosted", "linux", "SHARED"), jobs: 1},
		"a run waiting on a sibling":  {change: func(e *enrolledQueue) { e.run["status"] = "waiting" }, jobs: 1},
		"a run still requested":       {change: func(e *enrolledQueue) { e.run["status"] = "requested" }, jobs: 1},
		"a label no listener has":     {change: labels("shared", "gpu"), alert: "no shared listener has"},
		"an architecture":             {change: labels("shared", "ARM64"), alert: "architecture"},
		"another pool":                {change: labels("other")},
		"already assigned":            {change: func(e *enrolledQueue) { e.job["runner_id"] = 3 }},
		"running on a named runner":   {change: func(e *enrolledQueue) { e.job["status"], e.job["runner_name"] = "in_progress", "a" }},
		"running on no named runner":  {change: func(e *enrolledQueue) { e.job["status"] = "in_progress" }, withheld: "unnamed runner"},
		"unnamed on another pool": {change: func(e *enrolledQueue) {
			e.job["status"], e.job["labels"] = "in_progress", []string{"ubuntu-latest"}
		}},
		"waiting for approval":       {change: func(e *enrolledQueue) { e.job["status"] = "waiting" }},
		"cancelled":                  {change: func(e *enrolledQueue) { e.job["status"] = "completed" }},
		"no creation time":           {change: func(e *enrolledQueue) { delete(e.job, "created_at") }, alert: "creation time missing"},
		"creation in the future":     {change: func(e *enrolledQueue) { e.job["created_at"] = ts(-time.Second) }, alert: "in the future"},
		"creation before the run":    {change: func(e *enrolledQueue) { e.run["created_at"] = ts(-time.Second) }, alert: "predates the run"},
		"superseded attempt":         {change: func(e *enrolledQueue) { e.job["run_attempt"] = 1 }, withheld: "another attempt", alert: "attempt changed"},
		"no attempt":                 {change: func(e *enrolledQueue) { delete(e.job, "run_attempt") }, withheld: "another attempt"},
		"no labels":                  {change: func(e *enrolledQueue) { delete(e.job, "labels") }, withheld: "no labels"},
		"jobs unlisted":              {change: func(e *enrolledQueue) { e.status["/jobs"] = 404 }, withheld: "cannot list"},
		"fork":                       {change: func(e *enrolledQueue) { e.run["head_repository"] = m{"id": 11} }, withheld: "fork"},
		"deleted fork":               {change: func(e *enrolledQueue) { e.run["head_repository"] = nil }, withheld: "fork"},
		"unreviewed workflow":        {change: func(e *enrolledQueue) { e.run["path"] = ".github/workflows/new.yml" }, withheld: "not reviewed"},
		"edited workflow":            {change: func(e *enrolledQueue) { e.blobs["abc"] = "edited" }, withheld: "reviewed revisions"},
		"workflow missing at commit": {change: func(e *enrolledQueue) { delete(e.blobs, "abc") }, withheld: "reviewed revisions"},
		"reusable workflow":          {change: func(e *enrolledQueue) { e.run["referenced_workflows"] = []m{{"sha": "x"}} }, withheld: "reusable"},
		// The head and today's target branch both hold a reviewed file, which still
		// does not show what the merge commit held when the run was created.
		"pull_request": {change: func(e *enrolledQueue) {
			e.run["event"] = "pull_request"
			e.run["pull_requests"] = []m{{"head": m{"ref": "topic", "repo": m{"id": 10}}, "base": m{"ref": "main", "repo": m{"id": 10}}}}
			e.blobs["refs/heads/main"] = "reviewed"
		}, withheld: "merge commit"},
		"pull_request_target": {change: func(e *enrolledQueue) { e.run["event"] = "pull_request_target" }, withheld: "pull_request_target"},
		"schedule":            {change: func(e *enrolledQueue) { e.run["event"] = "schedule" }, withheld: "only push and workflow_dispatch"},
		"merge group":         {change: func(e *enrolledQueue) { e.run["event"] = "merge_group" }, withheld: "only push and workflow_dispatch"},
		// A listener carries the default labels, so this job could take it.
		"unreviewed job on default labels": {change: func(e *enrolledQueue) {
			e.job["labels"], e.blobs["abc"] = []string{"self-hosted"}, "edited"
		}, withheld: "reviewed revisions"},
		"public":       {change: func(e *enrolledQueue) { e.repo["private"], e.repo["visibility"] = false, "public" }, withheld: "not private"},
		"internal":     {change: func(e *enrolledQueue) { e.repo["visibility"] = "internal" }, withheld: "not private"},
		"no evidence":  {change: func(e *enrolledQueue) { delete(e.repo, "visibility") }, withheld: "not private"},
		"archived":     {change: func(e *enrolledQueue) { e.repo["archived"] = true }, withheld: "archived"},
		"replaced":     {change: func(e *enrolledQueue) { e.repo["id"] = 12 }, withheld: "replaced"},
		"transferred":  {change: func(e *enrolledQueue) { e.repo["owner"] = m{"id": 2} }, withheld: "transferred"},
		"renamed":      {change: func(e *enrolledQueue) { e.repo["full_name"] = "acme/new" }, withheld: "renamed"},
		"gone":         {change: func(e *enrolledQueue) { e.status["/acme/app"] = 404 }, withheld: "not visible"},
		"identity":     {change: func(e *enrolledQueue) { e.status["/acme/app"] = 500 }, fails: true},
		"runs":         {change: func(e *enrolledQueue) { e.status["/runs"] = 500 }, fails: true},
		"jobs":         {change: func(e *enrolledQueue) { e.status["/jobs"] = 500 }, fails: true},
		"contents":     {change: func(e *enrolledQueue) { e.status["ci.yml"] = 403 }, fails: true},
		"denied":       {change: func(e *enrolledQueue) { e.status["/acme/app"] = 403 }, fails: true},
		"unauthorized": {change: func(e *enrolledQueue) { e.status["/acme/app"] = 401 }, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnrolledQueue()
			tt.change(e)
			q, err := e.serve(t).collector("acme").VerifiedQueue(sharedScope)
			if (err != nil) != tt.fails {
				t.Fatal(err)
			}
			if len(q.Jobs) != tt.jobs {
				t.Fatalf("jobs %+v, withheld %v, alerts %v", q.Jobs, q.Withheld, q.Alerts)
			}
			if tt.jobs == 1 && q.Jobs[0] != (QueuedJob{Repo: 10, RunID: 7, JobID: 8, Attempt: 2, CreatedAt: now}) {
				t.Fatalf("%+v", q.Jobs[0])
			}
			if got := q.Withheld[10]; (got == "") != (tt.withheld == "") || !strings.Contains(got, tt.withheld) {
				t.Fatalf("withheld %q, want %q", got, tt.withheld)
			}
			if got := strings.Join(q.Alerts, "\n"); (got == "") != (tt.alert == "") || !strings.Contains(got, tt.alert) {
				t.Fatalf("alerts %q, want %q", got, tt.alert)
			}
		})
	}
}

func TestVerifiedQueueOrdersOldestFirstAndDropsAWholeUnverifiedRepository(t *testing.T) {
	e := newEnrolledQueue()
	f := e.serve(t)
	jobs := []m{
		{"id": 9, "run_attempt": 2, "status": "queued", "labels": []string{"shared"}, "created_at": ts(0)},
		{"id": 8, "run_attempt": 2, "status": "queued", "labels": []string{"shared"}, "created_at": ts(60e9)},
	}
	f.routes["/repos/acme/app/actions/runs/7/jobs"] = func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(verifiedListing("jobs", jobs...))
	}
	c := f.collector("acme")
	q, err := c.VerifiedQueue(sharedScope)
	if err != nil || len(q.Jobs) != 2 || q.Jobs[0].JobID != 8 {
		t.Fatal(q.Jobs, err)
	}
	// One run the operator did not review hides the verified one too.
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		var runs []m
		if status := r.URL.Query().Get("status"); status == "" || status == "queued" {
			runs = []m{e.run, {"id": 6, "run_attempt": 1, "status": "queued", "event": "push", "path": ciPath, "head_sha": "abc",
				"head_repository": m{"id": 99}}}
		}
		_ = json.NewEncoder(w).Encode(verifiedListing("workflow_runs", runs...))
	}
	f.json("/repos/acme/app/actions/runs/6/jobs", `{"total_count":1,"jobs":[{"id":6,"run_attempt":1,"status":"queued","labels":["shared"]}]}`)
	if q, err = c.VerifiedQueue(sharedScope); err != nil || len(q.Jobs) != 0 || q.Withheld[10] == "" {
		t.Fatal(q, err)
	}
}

func TestVerifiedQueueRejectsScopeBeforeReading(t *testing.T) {
	repo := func(id int64, name string) TrustedRepo { return TrustedRepo{ID: id, Name: name} }
	for name, s := range map[string]QueueScope{
		"no owner ID":            {Label: "shared"},
		"no label":               {OwnerID: 1},
		"shared is infra":        {OwnerID: 1, Label: "shared", InfraLabel: "Shared"},
		"another owner":          {OwnerID: 1, Label: "shared", Repos: []TrustedRepo{repo(10, "other/app")}},
		"no repository ID":       {OwnerID: 1, Label: "shared", Repos: []TrustedRepo{repo(0, "acme/app")}},
		"repeated repository ID": {OwnerID: 1, Label: "shared", Repos: []TrustedRepo{repo(10, "acme/app"), repo(10, "acme/b")}},
	} {
		f := newFake(t)
		if _, err := f.collector("acme").VerifiedQueue(s); err == nil || len(f.hits) != 0 {
			t.Errorf("%s: %v %v", name, err, f.hits)
		}
	}
}

func TestVerifiedQueueWarnsAboutAgingJobs(t *testing.T) {
	const warning = "acme/app run 7 job 8 is still queued 12 hours or more after its creation at 2026-11-07T00:00:00Z"
	old := func(change func(*enrolledQueue)) func(*enrolledQueue) {
		return func(e *enrolledQueue) {
			e.job["created_at"] = ts(12 * time.Hour)
			change(e)
		}
	}
	for name, tt := range map[string]struct {
		change func(*enrolledQueue)
		jobs   int
		warns  bool
	}{
		"just under": {change: func(e *enrolledQueue) { e.job["created_at"] = ts(12*time.Hour - time.Second) }, jobs: 1},
		"offered":    {change: old(func(*enrolledQueue) {}), jobs: 1, warns: true},
		"skipped":    {change: old(func(e *enrolledQueue) { e.job["labels"] = []string{"shared", "gpu"} }), warns: true},
		"assigned":   {change: old(func(e *enrolledQueue) { e.job["runner_id"] = 3 }), warns: true},
		"unverified": {change: old(func(e *enrolledQueue) { e.blobs["abc"] = "edited" }), warns: true},
		// Its jobs are never listed, so they cannot be named.
		"no attempt": {change: old(func(e *enrolledQueue) { delete(e.run, "run_attempt") })},
		"waiting":    {change: old(func(e *enrolledQueue) { e.job["status"] = "waiting" })},
		"running":    {change: old(func(e *enrolledQueue) { e.job["status"] = "in_progress" })},
		"other pool": {change: old(func(e *enrolledQueue) { e.job["labels"] = []string{"other"} })},
	} {
		e := newEnrolledQueue()
		tt.change(e)
		q, err := e.serve(t).collector("acme").VerifiedQueue(sharedScope)
		if got := strings.Join(q.Alerts, "\n"); err != nil || len(q.Jobs) != tt.jobs || strings.Contains(got, warning) != tt.warns {
			t.Errorf("%s: jobs %+v, alerts %q, %v", name, q.Jobs, got, err)
		}
	}
}

// One warning per repository, for the oldest job, in the same words every poll.
func TestTheAgingWarningIsStable(t *testing.T) {
	e := newEnrolledQueue()
	f := e.serve(t)
	job := func(id int, age time.Duration) m {
		return m{"id": id, "run_attempt": 2, "status": "queued", "labels": []string{"shared"}, "created_at": ts(age)}
	}
	// A truncated list withholds the repository, and what it did show still ages.
	reply(f, "/repos/acme/app/actions/runs/7/jobs", m{"total_count": 4,
		"jobs": []m{job(9, 13*time.Hour), job(12, 14*time.Hour), job(11, 14*time.Hour)}})
	c := f.collector("acme")
	first, err := c.VerifiedQueue(sharedScope)
	if err != nil || first.Withheld[10] == "" || len(first.Alerts) != 1 || !strings.Contains(first.Alerts[0], "job 11 is still queued") {
		t.Fatalf("%+v %v", first, err)
	}
	c.Now = func() time.Time { return now.Add(13 * time.Hour) }
	later, err := c.VerifiedQueue(sharedScope)
	if err != nil || !slices.Equal(later.Alerts, first.Alerts) {
		t.Fatalf("%q then %q, %v", first.Alerts, later.Alerts, err)
	}
}

// infraQueue adds a fallback-only repository to the enrolled one.
func infraQueue(t *testing.T) (*enrolledQueue, *fake) {
	e := newEnrolledQueue()
	f := e.serve(t)
	f.json("/orgs/acme/repos", `[
		{"full_name":"acme/app","private":true,"owner":{"login":"acme"}},
		{"full_name":"acme/infra","private":true,"owner":{"login":"acme"}},
		{"full_name":"acme/public","private":false,"owner":{"login":"acme"}}]`)
	running := m{"id": 20, "run_attempt": 1, "status": "in_progress"}
	f.routes["/repos/acme/infra/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		var runs []m
		switch r.URL.Query().Get("status") {
		case "in_progress":
			runs = []m{running}
		case "waiting":
			// The same run can show up under two statuses.
			runs = []m{running, {"id": 21, "run_attempt": 1, "status": "waiting"}}
		}
		_ = json.NewEncoder(w).Encode(verifiedListing("workflow_runs", runs...))
	}
	job := func(id int, status, label string) m {
		return m{"id": id, "run_attempt": 1, "status": status, "labels": []string{label}}
	}
	reply(f, "/repos/acme/infra/actions/runs/20/jobs", verifiedListing("jobs",
		job(1, "in_progress", "CASA"), job(2, "queued", "casa"), job(3, "completed", "casa"), job(4, "queued", "zerobill-wait")))
	reply(f, "/repos/acme/infra/actions/runs/21/jobs", verifiedListing("jobs", job(5, "in_progress", "casa"), job(6, "waiting", "casa")))
	return e, f
}

func infraScope() QueueScope {
	scope := sharedScope
	scope.InfraLabel = "casa"
	return scope
}

func TestInfrastructureDemand(t *testing.T) {
	_, f := infraQueue(t)
	q, err := f.collector("acme").VerifiedQueue(infraScope())
	if err != nil || q.Infrastructure != 3 || len(q.Jobs) != 1 || len(q.Alerts) != 0 {
		t.Fatalf("%+v %v", q, err)
	}
	if f.hits["/repos/acme/app/actions/runs/7/jobs"] != 1 {
		t.Fatal("read an enrolled repository twice", f.hits)
	}

	// An unknown count never reads as zero and does not hide the verified jobs.
	status := func(path string, code int) func(*fake) {
		return func(f *fake) { f.routes[path] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) } }
	}
	body := func(path, body string) func(*fake) { return func(f *fake) { f.json(path, body) } }
	const jobs = "/repos/acme/infra/actions/runs/20/jobs"
	const runs = "/repos/acme/infra/actions/runs"
	for name, broken := range map[string]func(*fake){
		"run list":              status(runs, 500),
		"job list":              status(jobs, 500),
		"unlisted jobs":         status(jobs, 404),
		"truncated run list":    body(runs, `{"total_count":2,"workflow_runs":[{"id":20,"run_attempt":1,"status":"queued"}]}`),
		"uncounted run list":    body(runs, `{"workflow_runs":[]}`),
		"truncated job list":    body(jobs, `{"total_count":2,"jobs":[{"id":1,"run_attempt":1,"status":"queued","labels":["casa"]}]}`),
		"job without labels":    body(jobs, `{"total_count":1,"jobs":[{"id":1,"run_attempt":1,"status":"in_progress"}]}`),
		"job of another try":    body(jobs, `{"total_count":1,"jobs":[{"id":1,"run_attempt":2,"status":"queued","labels":["casa"]}]}`),
		"no private repository": body("/orgs/acme/repos", `[]`),
		"inventory":             status("/orgs/acme/repos", 403),
	} {
		_, f := infraQueue(t)
		broken(f)
		q, err := f.collector("acme").VerifiedQueue(infraScope())
		if err != nil || q.Infrastructure != -1 || len(q.Jobs) != 1 || len(q.Alerts) != 1 {
			t.Errorf("%s: %+v %v", name, q, err)
		}
	}
}

// A valid job never gets a listener while anything else in its repository is
// unsafe or unknown, whichever of the two GitHub lists first.
func TestAValidJobCannotOutweighAnUnknownSibling(t *testing.T) {
	const runs = "/repos/acme/app/actions/runs"
	valid := func(id int) m {
		return m{"id": id, "run_attempt": 2, "status": "queued", "labels": []string{"shared"}, "created_at": ts(0)}
	}
	with := func(change func(m)) m {
		job := valid(6)
		change(job)
		return job
	}
	for name, tt := range map[string]struct {
		jobs     any // the sibling run's job list, nil for a 404
		run      func(m)
		total    int // overrides the queued run list's count
		rerun    bool
		withheld string
		counted  bool // the infrastructure count is still known
	}{
		"nothing wrong":      {jobs: verifiedListing("jobs", valid(6)), counted: true},
		"unlisted jobs":      {withheld: "cannot list"},
		"truncated jobs":     {jobs: m{"total_count": 2, "jobs": []m{valid(6)}}, withheld: "job list is truncated"},
		"uncounted jobs":     {jobs: m{"jobs": []m{valid(6)}}, withheld: "job list is truncated"},
		"no labels":          {jobs: verifiedListing("jobs", with(func(j m) { delete(j, "labels") })), withheld: "no labels"},
		"empty labels":       {jobs: verifiedListing("jobs", with(func(j m) { j["labels"] = []string{} })), withheld: "no labels"},
		"another attempt":    {jobs: verifiedListing("jobs", with(func(j m) { j["run_attempt"] = 3 })), withheld: "another attempt"},
		"no job ID":          {jobs: verifiedListing("jobs", with(func(j m) { delete(j, "id") })), withheld: "without an ID"},
		"no job status":      {jobs: verifiedListing("jobs", with(func(j m) { delete(j, "status") })), withheld: "no known status"},
		"no run attempt":     {jobs: verifiedListing("jobs", valid(6)), run: func(r m) { delete(r, "run_attempt") }, withheld: "no ID or attempt"},
		"truncated run list": {jobs: verifiedListing("jobs", valid(6)), total: 3, withheld: "run list is truncated"},
		"rerun during read":  {jobs: verifiedListing("jobs", valid(6)), rerun: true, withheld: "changed attempt"},
		"unverified sibling": {jobs: verifiedListing("jobs", valid(6)), run: func(r m) { r["head_repository"] = m{"id": 9} }, withheld: "fork", counted: true},
	} {
		for _, siblingFirst := range []bool{true, false} {
			e, f := infraQueue(t)
			sibling := m{}
			for k, v := range e.run {
				sibling[k] = v
			}
			sibling["id"] = 6
			if tt.run != nil {
				tt.run(sibling)
			}
			queued := []m{e.run, sibling}
			if siblingFirst {
				queued = []m{sibling, e.run}
			}
			f.routes[runs] = func(w http.ResponseWriter, r *http.Request) {
				page := verifiedListing[m]("workflow_runs")
				switch r.URL.Query().Get("status") {
				case "queued":
					page = verifiedListing("workflow_runs", queued...)
					if tt.total != 0 {
						page["total_count"] = tt.total
					}
				case "in_progress":
					if tt.rerun {
						page = verifiedListing("workflow_runs", m{"id": 7, "run_attempt": 3, "status": "in_progress"})
					}
				}
				_ = json.NewEncoder(w).Encode(page)
			}
			if tt.jobs == nil {
				f.routes[runs+"/6/jobs"] = http.NotFound
			} else {
				reply(f, runs+"/6/jobs", tt.jobs)
			}
			q, err := f.collector("acme").VerifiedQueue(infraScope())
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			want := 0
			if tt.withheld == "" {
				want = 2
			}
			if got := q.Withheld[10]; len(q.Jobs) != want || (got == "") != (tt.withheld == "") || !strings.Contains(got, tt.withheld) {
				t.Errorf("%s, sibling first %v: jobs %+v, withheld %q", name, siblingFirst, q.Jobs, got)
			}
			if (q.Infrastructure == 3) != tt.counted || (q.Infrastructure == -1) == tt.counted {
				t.Errorf("%s: infrastructure %d", name, q.Infrastructure)
			}
		}
	}
}

// A job that is not queued yet can be queued right after the poll and go to an
// idle listener, so it is checked like a queued one but is not demand.
func TestBlockedJobsAreCheckedButNotDemand(t *testing.T) {
	const runs = "/repos/acme/app/actions/runs"
	for _, status := range []string{"waiting", "pending", "requested"} {
		for name, tt := range map[string]struct {
			labels   []string
			sha      string // the blocked run's workflow blob
			withheld string
			alert    string
		}{
			"reviewed":                        {labels: []string{"shared"}, sha: "reviewed"},
			"unreviewed":                      {labels: []string{"shared"}, sha: "edited", withheld: "reviewed revisions"},
			"unreviewed on default labels":    {labels: []string{"self-hosted"}, sha: "edited", withheld: "reviewed revisions"},
			"unreviewed on another pool":      {labels: []string{"other"}, sha: "edited"},
			"unreviewed, no listener matches": {labels: []string{"shared", "gpu"}, sha: "edited", alert: "no shared listener has"},
			"architecture":                    {labels: []string{"shared", "x64"}, sha: "reviewed", alert: "architecture"},
			"no labels":                       {sha: "reviewed", withheld: "no labels"},
		} {
			e := newEnrolledQueue()
			e.blobs["def"] = tt.sha
			f := e.serve(t)
			blocked := m{"id": 6, "run_attempt": 1, "status": status, "event": "push", "path": ciPath, "head_sha": "def",
				"head_repository": m{"id": 10}}
			f.routes[runs] = func(w http.ResponseWriter, r *http.Request) {
				page := verifiedListing[m]("workflow_runs")
				switch r.URL.Query().Get("status") {
				case "queued":
					page = verifiedListing("workflow_runs", e.run)
				case "":
					page = verifiedListing("workflow_runs", e.run, blocked)
				case status:
					page = verifiedListing("workflow_runs", blocked)
				}
				_ = json.NewEncoder(w).Encode(page)
			}
			// No creation time: only a queued job needs one, to be ordered.
			reply(f, runs+"/6/jobs", verifiedListing("jobs", m{"id": 5, "run_attempt": 1, "status": status, "labels": tt.labels}))
			q, err := f.collector("acme").VerifiedQueue(sharedScope)
			if err != nil {
				t.Fatalf("%s %s: %v", status, name, err)
			}
			want := []QueuedJob{{Repo: 10, RunID: 7, JobID: 8, Attempt: 2, CreatedAt: now}}
			if tt.withheld != "" {
				want = nil
			}
			if got := q.Withheld[10]; !slices.Equal(q.Jobs, want) || (got == "") != (tt.withheld == "") || !strings.Contains(got, tt.withheld) {
				t.Errorf("%s %s: jobs %+v, withheld %q", status, name, q.Jobs, got)
			}
			if got := strings.Join(q.Alerts, "\n"); (got == "") != (tt.alert == "") || !strings.Contains(got, tt.alert) {
				t.Errorf("%s %s: alerts %q", status, name, got)
			}
		}
	}
}

// A missing file has no blob SHA, which an empty roster element must not match.
func TestAMissingWorkflowNeverMatchesAnEmptyReviewedSHA(t *testing.T) {
	for name, change := range map[string]func(*enrolledQueue){
		"missing file": func(e *enrolledQueue) { delete(e.blobs, "abc") },
		"no SHA":       func(e *enrolledQueue) { e.blobs["abc"] = "" },
	} {
		e := newEnrolledQueue()
		change(e)
		scope := sharedScope
		scope.Repos = []TrustedRepo{{ID: 10, Name: "acme/app", Workflows: map[string][]string{ciPath: {"", "reviewed"}}}}
		q, err := e.serve(t).collector("acme").VerifiedQueue(scope)
		if err != nil || len(q.Jobs) != 0 || !strings.Contains(q.Withheld[10], "reviewed revisions") {
			t.Errorf("%s: %+v %v", name, q, err)
		}
	}
}

// A requested run can have no jobs when it is first listed and get them as it
// becomes queued, so no job list is read before every run list.
func TestARunQueuedDuringTheListsIsCheckedWithItsJobs(t *testing.T) {
	const runs = "/repos/acme/app/actions/runs"
	e, f := infraQueue(t)
	e.blobs["def"] = "edited"
	run := func(status string) m {
		return m{"id": 6, "run_attempt": 1, "status": status, "event": "push", "path": ciPath, "head_sha": "def",
			"head_repository": m{"id": 10}}
	}
	queued := false
	f.routes[runs] = func(w http.ResponseWriter, r *http.Request) {
		page := verifiedListing[m]("workflow_runs")
		switch r.URL.Query().Get("status") {
		case "requested":
			page = verifiedListing("workflow_runs", run("requested"))
		case "queued":
			queued = true
			page = verifiedListing("workflow_runs", run("queued"), e.run)
		}
		_ = json.NewEncoder(w).Encode(page)
	}
	f.routes[runs+"/6/jobs"] = func(w http.ResponseWriter, _ *http.Request) {
		jobs := []m{}
		if queued {
			for id, label := range []string{"shared", "casa"} {
				jobs = append(jobs, m{"id": 30 + id, "run_attempt": 1, "status": "queued", "labels": []string{label}, "created_at": ts(0)})
			}
		}
		_ = json.NewEncoder(w).Encode(verifiedListing("jobs", jobs...))
	}
	q, err := f.collector("acme").VerifiedQueue(infraScope())
	if err != nil || len(q.Jobs) != 0 || !strings.Contains(q.Withheld[10], "reviewed revisions") || q.Infrastructure != 4 {
		t.Fatalf("%+v %v", q, err)
	}
	if f.hits[runs] != len(liveStatuses) || f.hits[runs+"/6/jobs"] != 1 || f.hits[runs+"/7/jobs"] != 1 {
		t.Fatal("extra requests", f.hits)
	}
}

// Only the status of a run can differ between two lists of one attempt.
func TestARunListedTwiceMustAgree(t *testing.T) {
	const runs = "/repos/acme/app/actions/runs"
	for field, value := range map[string]any{
		"event":                "workflow_dispatch",
		"path":                 ".github/workflows/other.yml",
		"head_sha":             "def",
		"head_repository":      m{"id": 11},
		"referenced_workflows": []m{{"sha": "x"}},
	} {
		e, f := infraQueue(t)
		changed := m{}
		for k, v := range e.run {
			changed[k] = v
		}
		changed["status"], changed[field] = "in_progress", value
		f.routes[runs] = func(w http.ResponseWriter, r *http.Request) {
			page := verifiedListing[m]("workflow_runs")
			switch r.URL.Query().Get("status") {
			case "queued":
				page = verifiedListing("workflow_runs", e.run)
			case "in_progress":
				page = verifiedListing("workflow_runs", changed)
			}
			_ = json.NewEncoder(w).Encode(page)
		}
		q, err := f.collector("acme").VerifiedQueue(infraScope())
		if err != nil || len(q.Jobs) != 0 || !strings.Contains(q.Withheld[10], "changed its commit or workflow") || q.Infrastructure != -1 {
			t.Errorf("%s: %+v %v", field, q, err)
		}
	}
}

// The run list can answer 304 while the jobs under it change.
func TestUnchangedRunListsStillShowAGapAndItsRecovery(t *testing.T) {
	const runs = "/repos/acme/app/actions/runs"
	e, f := infraQueue(t)
	unchanged := 0
	f.routes[runs] = func(w http.ResponseWriter, r *http.Request) {
		tag := `"` + r.URL.Query().Get("status") + `"`
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") == tag {
			unchanged++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if r.URL.Query().Get("status") == "queued" {
			_ = json.NewEncoder(w).Encode(verifiedListing("workflow_runs", e.run))
			return
		}
		_ = json.NewEncoder(w).Encode(verifiedListing[m]("workflow_runs"))
	}
	c := f.collector("acme")
	c.GH.EnableConditionalReads()
	sibling := m{"id": 9, "run_attempt": 2, "status": "queued"}
	for i, tt := range []struct {
		jobs        []m
		want, infra int
	}{
		{[]m{e.job}, 1, 3},
		{[]m{e.job, sibling}, 0, -1},
		{[]m{e.job}, 1, 3},
	} {
		reply(f, runs+"/7/jobs", verifiedListing("jobs", tt.jobs...))
		q, err := c.VerifiedQueue(infraScope())
		if err != nil || len(q.Jobs) != tt.want || q.Infrastructure != tt.infra || (q.Withheld[10] != "") != (tt.want == 0) {
			t.Fatalf("poll %d: %+v %v", i, q, err)
		}
	}
	if unchanged != 2*len(liveStatuses) {
		t.Fatal("run lists were not revalidated", unchanged)
	}
}

func TestPagedJobListsMustAddUp(t *testing.T) {
	for second, want := range map[int]int{9: 2, 8: 0} {
		e := newEnrolledQueue()
		f := e.serve(t)
		f.routes["/repos/acme/app/actions/runs/7/jobs"] = func(w http.ResponseWriter, r *http.Request) {
			id := 8
			if r.URL.Query().Get("page") == "2" {
				id = second
			} else {
				w.Header().Set("Link", `<`+f.srv.URL+r.URL.Path+`?page=2>; rel="next"`)
			}
			job := m{"id": id, "run_attempt": 2, "status": "queued", "labels": []string{"shared"}, "created_at": ts(0)}
			_ = json.NewEncoder(w).Encode(m{"total_count": 2, "jobs": []m{job}})
		}
		q, err := f.collector("acme").VerifiedQueue(sharedScope)
		if err != nil || len(q.Jobs) != want {
			t.Fatalf("second page %d: %+v %v", second, q, err)
		}
	}
}

func TestRunnerJobsUsesCompleteHistoryOnly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		total int
		runs  int
		reads int
	}{
		{"complete", 1, 1, 1}, {"older job outside page", 101, 0, 6}, {"duplicate", 2, 2, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnrolledQueue()
			e.job["runner_id"] = 42
			e.job["status"] = "in_progress"
			e.run["status"] = "in_progress"
			f := e.serve(t)
			const path = "/repos/acme/app/actions/runs"
			filtered := f.routes[path]
			f.routes[path] = func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("status") != "" {
					filtered(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(m{"total_count": tc.total, "workflow_runs": []m{e.run, e.run}[:tc.runs]})
			}
			jobs, gap, err := f.collector("acme").RunnerJobs("acme/app")
			if err != nil || gap != "" || len(jobs) != 1 || jobs[0].RunnerID != 42 || f.hits[path] != tc.reads {
				t.Fatalf("jobs=%v gap=%q err=%v reads=%d", jobs, gap, err, f.hits[path])
			}
		})
	}
}

func TestSingleRepoAdmissionReadsOneCompleteRunPage(t *testing.T) {
	e := newEnrolledQueue()
	f := e.serve(t)
	const path = "/repos/acme/app/actions/runs"
	q, err := f.collector("acme").VerifiedQueue(sharedScope)
	if err != nil || len(q.Jobs) != 1 || q.Jobs[0].JobID != 8 || f.hits[path] != 1 {
		t.Fatalf("jobs=%v err=%v run list reads=%d", q.Jobs, err, f.hits[path])
	}
}
