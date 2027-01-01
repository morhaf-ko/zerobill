package collect

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

var now = time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)

// fake serves canned JSON by path and counts requests per path.
type fake struct {
	t      *testing.T
	srv    *httptest.Server
	routes map[string]func(w http.ResponseWriter, r *http.Request)
	hits   map[string]int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, routes: map[string]func(http.ResponseWriter, *http.Request){}, hits: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("%s: missing bearer token", r.URL.Path)
		}
		f.hits[r.URL.Path]++
		h, ok := f.routes[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestBlacksmithUsageUnknownWithoutPrivateRepos(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/repos", `[]`)
	r := f.collector("acme").Observe([]policy.Provider{{Name: "blacksmith", Kind: policy.Metered}})
	if _, ok := r.States["blacksmith"]; ok || !strings.Contains(r.Errors["blacksmith"], "usage is unknown") {
		t.Fatalf("states %v, errors %v", r.States, r.Errors)
	}
}

func TestAccessFailureMetadata(t *testing.T) {
	f := newFake(t)
	f.routes["/orgs/acme/actions/runners"] = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }
	r := f.collector("acme").Observe([]policy.Provider{{Name: "runner", Kind: policy.SelfHosted}})
	if !r.AccessProblem || r.Errors["runner"] == "" {
		t.Fatalf("result %+v", r)
	}
}

func (f *fake) json(path, body string) {
	f.routes[path] = func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }
}

func (f *fake) collector(owner string, repos ...string) *Collector {
	gh := github.New("test-token")
	gh.BaseURL = f.srv.URL
	return &Collector{GH: gh, Owner: owner, Org: owner == "acme", Repositories: repos, Now: func() time.Time { return now }}
}

func ts(d time.Duration) string { return now.Add(-d).Format(time.RFC3339) }

func TestSelfHostedOrg(t *testing.T) {
	f := newFake(t)
	f.json("/users/acme", `{"type":"Organization"}`)
	f.routes["/orgs/acme/actions/runners"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			fmt.Fprint(w, `{"runners":[{"status":"online","labels":[{"name":"self-hosted"},{"name":"home-ci"}]}]}`)
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/orgs/acme/actions/runners?per_page=100&page=2>; rel="next"`, f.srv.URL))
		fmt.Fprint(w, `{"runners":[{"status":"offline","labels":[{"name":"home-ci"}]},{"status":"online","labels":[{"name":"other"}]}]}`)
	}
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("status") == "queued" {
			fmt.Fprint(w, `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"queued"},{"id":3,"run_attempt":1,"status":"queued"},{"id":4,"run_attempt":1,"status":"queued"},{"id":5,"run_attempt":1,"status":"queued"}]}`)
			return
		}
		fmt.Fprint(w, `{"workflow_runs":[{"id":2,"run_attempt":1,"status":"in_progress"}]}`)
	}
	f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[
		{"id":10,"status":"queued","labels":["self-hosted","home-ci"],"created_at":%q},
		{"id":11,"status":"completed","conclusion":"success","labels":["ubuntu-24.04"],"created_at":%q}]}`, ts(4*time.Minute), ts(time.Hour)))
	f.json("/repos/acme/app/actions/runs/3/jobs", fmt.Sprintf(`{"jobs":[
		{"id":30,"status":"queued","labels":["home-ci"],"created_at":%q},
		{"id":31,"status":"queued","labels":["ubuntu-24.04"],"created_at":%q}]}`, ts(time.Minute), ts(time.Minute)))
	f.json("/repos/acme/app/actions/runs/4/jobs", fmt.Sprintf(`{"jobs":[
		{"id":40,"status":"queued","labels":["home-ci"],"created_at":%q},
		{"id":41,"status":"completed","conclusion":"failure","labels":["ubuntu-24.04"],"created_at":%q}]}`, ts(time.Minute), ts(time.Minute)))
	f.json("/repos/acme/app/actions/runs/5/jobs", fmt.Sprintf(`{"jobs":[
		{"id":50,"status":"waiting","labels":["ubuntu-24.04"],"created_at":%q}]}`, ts(time.Minute)))
	f.json("/repos/acme/app/actions/runs/2/jobs", fmt.Sprintf(`{"jobs":[
		{"id":20,"status":"in_progress","labels":["home-ci"],"created_at":%q},
		{"id":21,"status":"queued","labels":["home-ci"],"created_at":%q}]}`, ts(time.Hour), ts(12*time.Minute)))

	s, movable, _, err := f.collector("acme", "acme/app").selfHosted("home-ci", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Online || s.OldestQueued != 12*time.Minute {
		t.Fatalf("got %+v, want online with a 12m queue", s)
	}
	// Run 2 reaches recovery assessment for its stalled job despite a started sibling.
	want := []Run{
		{Repo: "acme/app", ID: 1, Attempt: 1, Label: "home-ci"},
		{Repo: "acme/app", ID: 2, Attempt: 1, Label: "home-ci"},
	}
	if !slices.Equal(movable, want) {
		t.Fatalf("recovery candidates %+v, want %+v", movable, want)
	}
	if f.hits["/orgs/acme/actions/runners"] != 2 {
		t.Fatalf("runner list not paginated: %d requests", f.hits["/orgs/acme/actions/runners"])
	}
}

func TestSelfHostedRunnerNamePrefix(t *testing.T) {
	for _, tt := range []struct {
		name, label, prefix, runner string
		registered, online          bool
	}{
		{"label only", "home-ci", "", `{"status":"online","labels":[{"name":"home-ci"}]}`, true, true},
		{"label with prefix configured", "home-ci", "home-ci-runner-", `{"name":"regular","status":"online","labels":[{"name":"home-ci"}]}`, true, true},
		{"name only", "home-ci", "home-ci-runner-", `{"name":"home-ci-runner-abc","status":"online","labels":[]}`, true, true},
		{"offline name match", "home-ci", "home-ci-runner-", `{"name":"home-ci-runner-abc","status":"offline","labels":[]}`, true, false},
		{"partial name", "home-ci", "home-ci-runner-", `{"name":"home-ci-runner","status":"online","labels":[]}`, false, false},
		{"different scale set", "home-ci", "home-ci-runner-", `{"name":"home-ci-extra-runner-abc","status":"online","labels":[]}`, false, false},
		{"both unset", "", "", `{"name":"home-ci-runner-abc","status":"online","labels":[]}`, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFake(t)
			f.json("/orgs/acme/actions/runners", `{"runners":[`+tt.runner+`]}`)
			s, _, _, err := f.collector("acme").selfHosted(tt.label, tt.prefix, 0)
			if err != nil || s.Registered != tt.registered || s.Online != tt.online || s.Idle != tt.online {
				t.Fatalf("state %+v, error %v, want registered=%t and online/idle=%t", s, err, tt.registered, tt.online)
			}
		})
	}
}

func TestObserveKeepsSelfHostedPoolsApart(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/actions/runners", `{"runners":[
		{"name":"home-ci-runner-a","status":"offline","labels":[]},
		{"name":"spare-ci-runner-b","status":"online","busy":true,"labels":[]}]}`)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"queued"}]}`)
	f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[{"id":10,"status":"queued","labels":["home-ci"],"created_at":%q}]}`, ts(4*time.Minute)))
	r := f.collector("acme", "acme/app").Observe([]policy.Provider{
		{Name: "runner", Label: "home-ci", NamePrefix: "home-ci-runner-", Kind: policy.SelfHosted},
		{Name: "fallback", Label: "spare-ci", NamePrefix: "spare-ci-runner-", Kind: policy.SelfHosted, LastResort: true},
	})
	if len(r.Errors) != 0 {
		t.Fatal(r.Errors)
	}
	if s := r.States["runner"]; s.Online || !s.Registered || s.OldestQueued != 4*time.Minute {
		t.Fatalf("runner %+v", s)
	}
	if s := r.States["fallback"]; !s.Online || s.Idle || s.OldestQueued != 0 {
		t.Fatalf("fallback %+v", s)
	}
}

func TestSelfHostedNamePrefixQueue(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/actions/runners", `{"runners":[{"name":"home-ci-runner-abc","status":"online","labels":[]}]}`)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"queued"}]}`)
	f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[
		{"id":10,"status":"queued","labels":["home-ci"],"created_at":%q},
		{"id":11,"status":"queued","labels":["home-ci","gpu"],"created_at":%q},
		{"id":12,"status":"queued","labels":["home-ci-runner-"],"created_at":%q}]}`,
		ts(4*time.Minute), ts(3*time.Minute), ts(5*time.Minute)))
	s, runs, diagnostic, err := f.collector("acme", "acme/app").selfHosted("home-ci", "home-ci-runner-", 2*time.Minute)
	if err != nil || s.OldestQueued != 4*time.Minute || len(runs) != 1 || runs[0].Label != "home-ci" {
		t.Fatalf("state %+v, runs %+v, error %v, want a 4m stall on home-ci", s, runs, err)
	}
	if diagnostic.Causes["idle runner has all labels; queue cause unknown"] != 1 ||
		diagnostic.Causes["no visible runner has all extra labels"] != 1 {
		t.Fatalf("queue diagnostics %+v, want one matching job and one missing an extra label", diagnostic)
	}
}

func TestSelfHostedReportsStalledRunWithSibling(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/actions/runners", `{"runners":[]}`)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"in_progress"}]}`)
	f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[
		{"id":10,"status":"queued","labels":["home-ci"],"created_at":%q},
		{"id":11,"status":"in_progress","labels":["ubuntu-24.04"],"created_at":%q}]}`, ts(4*time.Minute), ts(4*time.Minute)))

	s, runs, _, err := f.collector("acme", "acme/app").selfHosted("home-ci", "", 2*time.Minute)
	if err != nil || s.OldestQueued != 4*time.Minute || len(runs) != 1 || runs[0].ID != 1 {
		t.Fatalf("stalled run was not sent for recovery assessment: state=%+v runs=%+v err=%v", s, runs, err)
	}
}

func TestSelfHostedUserReadsRepositoryRunners(t *testing.T) {
	f := newFake(t)
	f.json("/users/octo", `{"type":"User"}`)
	f.json("/repos/octo/app/actions/runners", `{"runners":[{"status":"offline","labels":[{"name":"home-ci"}]}]}`)
	f.json("/repos/octo/app/actions/runs", `{"workflow_runs":[]}`)

	s, movable, _, err := f.collector("octo", "octo/app").selfHosted("home-ci", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if s.Online || s.OldestQueued != 0 || movable != nil {
		t.Fatalf("got %+v, want offline with no queue", s)
	}
}

const billingReport = `{"usageItems":[
	{"product":"actions","sku":"Actions Linux","quantity":43,"unitType":"Minutes","repositoryName":"a"},
	{"product":"Actions","sku":"Actions Linux","quantity":7,"unitType":"minutes","repositoryName":"b"},
	{"product":"actions","sku":"Actions Linux","quantity":3,"unitType":"Hours"},
	{"product":"actions","sku":"Actions Windows","quantity":5,"unitType":"Minutes"},
	{"product":"actions","sku":"Actions storage","quantity":0.12,"unitType":"GigabyteHours"}]}`

func TestGitHubHosted(t *testing.T) {
	for _, tc := range []struct{ owner, kind, path string }{
		{"acme", "Organization", "/organizations/acme/settings/billing/usage"},
		{"octo", "User", "/users/octo/settings/billing/usage"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			f := newFake(t)
			f.json("/users/"+tc.owner, fmt.Sprintf(`{"type":%q}`, tc.kind))
			f.routes[tc.path] = func(w http.ResponseWriter, r *http.Request) {
				if q := r.URL.Query(); q.Get("year") != "2026" || q.Get("month") != "11" {
					t.Errorf("billing period %s, want 2026-11", r.URL.RawQuery)
				}
				fmt.Fprint(w, billingReport)
			}
			s, _, err := f.collector(tc.owner).gitHubHosted()
			if err != nil {
				t.Fatal(err)
			}
			if s.UsedMinutes != 50 {
				t.Fatalf("got %+v, want 50 Linux minutes", s)
			}
		})
	}
}

func TestBlacksmithMultiplier(t *testing.T) {
	for label, want := range map[string]float64{
		"blacksmith-2vcpu-ubuntu-2404":      1,
		"blacksmith-4vcpu-ubuntu-2204":      2,
		"blacksmith-32vcpu-ubuntu-2404-arm": 16,
		"blacksmith":                        1,
	} {
		if got := blacksmithMultiplier(label); got != want {
			t.Errorf("%s: got %v, want %v", label, got, want)
		}
	}
}

func TestBlacksmithCachesCompletedJobs(t *testing.T) {
	f := newFake(t)
	f.json("/users/acme", `{"type":"Organization"}`)
	f.json("/orgs/acme/repos", `[
		{"full_name":"acme/app","private":true,"archived":false,"owner":{"login":"acme"}},
		{"full_name":"acme/old","archived":true,"owner":{"login":"acme"}}]`)
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("created"); got != ">=2026-11-01" {
			t.Errorf("created filter %q, want >=2026-11-01", got)
		}
		fmt.Fprint(w, `{"workflow_runs":[
			{"id":1,"run_attempt":1,"status":"completed"},
			{"id":2,"run_attempt":1,"status":"in_progress"}]}`)
	}
	f.routes["/repos/acme/app/actions/runs/1/jobs"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filter") != "all" {
			t.Errorf("jobs filter %q, want all attempts", r.URL.Query().Get("filter"))
		}
		fmt.Fprintf(w, `{"jobs":[
			{"id":10,"status":"completed","labels":["blacksmith-2vcpu-ubuntu-2404"],"started_at":%q,"completed_at":%q,"runner_name":"r"},
			{"id":11,"status":"completed","labels":["blacksmith-4vcpu-ubuntu-2404"],"started_at":%q,"completed_at":%q,"runner_name":"r"},
			{"id":12,"status":"completed","labels":["ubuntu-24.04"],"started_at":%q,"completed_at":%q,"runner_name":"r"},
			{"id":13,"status":"completed","labels":["blacksmith-2vcpu-ubuntu-2404"],"started_at":null,"completed_at":%q}]}`,
			ts(3*time.Hour), ts(3*time.Hour-61*time.Second),
			ts(2*time.Hour), ts(2*time.Hour-3*time.Minute),
			ts(time.Hour), ts(50*time.Minute),
			ts(time.Hour))
	}
	f.json("/repos/acme/app/actions/runs/2/jobs", fmt.Sprintf(`{"jobs":[
		{"id":20,"status":"completed","labels":["blacksmith-2vcpu-ubuntu-2404"],"started_at":%q,"completed_at":%q,"runner_name":"r"},
		{"id":21,"status":"in_progress","labels":["blacksmith-2vcpu-ubuntu-2404"],"started_at":%q,"runner_name":"r"}]}`,
		ts(10*time.Minute), ts(5*time.Minute), ts(90*time.Second)))

	c := f.collector("acme")
	c.StatePath = filepath.Join(t.TempDir(), "new", "state.json")
	// 61s on 2 vCPU bills 2, 3m on 4 vCPU bills 6, 5m bills 5, 90s running bills 2.
	for i := 0; i < 2; i++ {
		s, err := c.monthUsage()
		if err != nil {
			t.Fatal(err)
		}
		if s.blacksmith() != 15 {
			t.Fatalf("pass %d: got %v minutes, want 15", i, s.blacksmith())
		}
	}
	if n := f.hits["/repos/acme/app/actions/runs/1/jobs"]; n != 1 {
		t.Fatalf("completed run fetched %d times, want 1", n)
	}
	if n := f.hits["/repos/acme/app/actions/runs/2/jobs"]; n != 2 {
		t.Fatalf("in-progress run fetched %d times, want 2", n)
	}

	// A new month starts from an empty cache.
	st, err := loadState(c.StatePath, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Jobs) != 0 || len(st.Runs) != 0 {
		t.Fatalf("state not reset for a new month: %+v", st)
	}
}

func TestObserveRoutesProvidersAndReportsErrors(t *testing.T) {
	f := newFake(t)
	f.json("/users/acme", `{"type":"Organization"}`)
	f.json("/organizations/acme/settings/billing/usage", billingReport)
	f.json("/orgs/acme/repos", `[]`)
	f.routes["/orgs/acme/actions/runners"] = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
	}
	r := f.collector("acme").Observe([]policy.Provider{
		{Name: "runner", Label: "home-ci", Kind: policy.SelfHosted},
		{Name: "github", Label: "ubuntu-24.04", Kind: policy.Metered},
	})
	if _, ok := r.States["runner"]; ok || !strings.Contains(r.Errors["runner"], "403") {
		t.Fatalf("runner: states %+v errors %+v", r.States, r.Errors)
	}
	if strings.Contains(r.Errors["runner"], "test-token") {
		t.Fatal("error leaks the token")
	}
	if r.States["github"].UsedMinutes != 50 {
		t.Fatalf("github: %+v", r.States["github"])
	}
}

func TestBlacksmithSkipsJobsThatNeverRan(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/repos", `[{"full_name":"acme/app","private":true,"archived":false,"owner":{"login":"acme"}}]`)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"completed"}]}`)
	f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[
		{"id":10,"status":"completed","labels":["blacksmith-2vcpu-ubuntu-2404"],"started_at":%q,"completed_at":%q,"runner_name":"bs-1"},
		{"id":11,"status":"completed","labels":["blacksmith-2vcpu-ubuntu-2404"],"started_at":%q,"completed_at":%q,"runner_name":""}]}`,
		ts(3*time.Hour), ts(3*time.Hour-150*time.Second),
		ts(2*time.Hour), ts(time.Hour)))
	r := f.collector("acme").Observe([]policy.Provider{{Name: "blacksmith", Label: "blacksmith-2vcpu-ubuntu-2404", Kind: policy.Metered}})
	// Job 10 ran 2m30s; job 11 waited in a queue and was cancelled.
	if r.States["blacksmith"].UsedMinutes != 3 || len(r.Errors) != 0 {
		t.Fatalf("states %+v errors %+v", r.States, r.Errors)
	}
}

func TestGitHubCountsJobsTheBillingReportMisses(t *testing.T) {
	f := newFake(t)
	f.json("/users/acme", `{"type":"Organization"}`)
	f.json("/orgs/acme/repos", `[
		{"full_name":"acme/app","private":true,"owner":{"login":"acme"}},
		{"full_name":"acme/site","private":false,"owner":{"login":"acme"}}]`)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[
		{"id":1,"run_attempt":1,"status":"completed"},
		{"id":2,"run_attempt":1,"status":"in_progress"}]}`)
	f.json("/repos/acme/site/actions/runs", `{"workflow_runs":[{"id":3,"run_attempt":1,"status":"completed"}]}`)
	job := func(id int, label, runner string, ran time.Duration) string {
		group := "GitHub Actions"
		if !strings.HasPrefix(runner, group) {
			group = "default"
		}
		return fmt.Sprintf(`{"id":%d,"name":"build","status":"completed","labels":[%q],"started_at":%q,"completed_at":%q,"runner_name":%q,"runner_group_name":%q}`,
			id, label, ts(3*time.Hour), ts(3*time.Hour-ran), runner, group)
	}
	// 41 + 10 finished minutes count. Other SKUs, refused jobs, self-hosted
	// runners, public repositories and a re-run's copy of job 10 do not.
	f.json("/repos/acme/app/actions/runs/1/jobs", `{"jobs":[`+strings.Join([]string{
		job(10, "ubuntu-latest", "GitHub Actions 1", 40*time.Minute+time.Second),
		job(11, "Ubuntu-24.04", "GitHub Actions 2", 10*time.Minute),
		job(12, "ubuntu-24.04-arm", "GitHub Actions 3", 20*time.Minute),
		job(13, "ubuntu-slim", "GitHub Actions 4", 20*time.Minute),
		job(14, "ubuntu-latest", "", 20*time.Minute),
		job(15, "ubuntu-24.04", "home", 20*time.Minute),
		job(16, "ubuntu-latest", "GitHub Actions 1", 40*time.Minute+time.Second)}, ",")+`]}`)
	f.json("/repos/acme/app/actions/runs/2/jobs", fmt.Sprintf(`{"jobs":[
		{"id":20,"status":"in_progress","labels":["ubuntu-latest"],"started_at":%q,"runner_name":"GitHub Actions 5","runner_group_name":"GitHub Actions"}]}`, ts(4*time.Minute)))
	f.json("/repos/acme/site/actions/runs/3/jobs", `{"jobs":[`+job(30, "ubuntu-latest", "GitHub Actions 6", 20*time.Minute)+`]}`)
	c := f.collector("acme")
	c.StatePath = filepath.Join(t.TempDir(), "state.json")
	providers := []policy.Provider{
		{Name: "github", Label: "ubuntu-latest", Kind: policy.Metered},
		{Name: "blacksmith", Label: "blacksmith-2vcpu-ubuntu-2404", Kind: policy.Metered},
	}
	for _, tt := range []struct {
		name     string
		reported int
		want     float64
	}{{"report lags", 43, 55}, {"cached jobs", 43, 55}, {"report is higher", 70, 70}} {
		f.json("/organizations/acme/settings/billing/usage", fmt.Sprintf(`{"usageItems":[{"product":"actions","sku":"Actions Linux","quantity":%d,"unitType":"Minutes"}]}`, tt.reported))
		r := c.Observe(providers)
		if len(r.Errors) != 0 || r.States["github"].UsedMinutes != tt.want || r.States["blacksmith"].UsedMinutes != 0 {
			t.Fatalf("%s: states %+v errors %+v, want %v GitHub minutes", tt.name, r.States, r.Errors, tt.want)
		}
	}
	if n := f.hits["/repos/acme/app/actions/runs/1/jobs"]; n != 1 {
		t.Fatalf("completed run fetched %d times, want 1", n)
	}
}

func TestRerunCopiesCountOnceAcrossChecks(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/repos", `[{"full_name":"acme/app","private":true,"owner":{"login":"acme"}}]`)
	first := fmt.Sprintf(`{"id":%%d,"name":"build","status":"completed","labels":["blacksmith-2vcpu-ubuntu-2404"],"started_at":%q,"completed_at":%q,"runner_name":"bs-1"}`,
		ts(3*time.Hour), ts(2*time.Hour))
	c := f.collector("acme")
	c.StatePath = filepath.Join(t.TempDir(), "state.json")
	for _, tt := range []struct{ run, jobs string }{
		{`{"id":1,"run_attempt":1,"status":"completed"}`, fmt.Sprintf(first, 10)},
		{`{"id":1,"run_attempt":2,"status":"completed"}`, fmt.Sprintf(first, 20) + "," + fmt.Sprintf(first, 10)},
	} {
		f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[`+tt.run+`]}`)
		f.json("/repos/acme/app/actions/runs/1/jobs", `{"jobs":[`+tt.jobs+`]}`)
		u, err := c.monthUsage()
		if err != nil || u.blacksmith() != 60 {
			t.Fatalf("%s: got %v minutes (%v), want 60", tt.run, u.blacksmith(), err)
		}
	}
}

func TestOldCacheIsRebuilt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(`{"month":"2026-11","jobs":{"1":5},"runs":{"1/1":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(path, "2026-11")
	if err != nil || len(st.Jobs) != 0 || len(st.Runs) != 0 {
		t.Fatalf("got %+v %v", st, err)
	}
}

func TestBlacksmithSplitsMonthOverSearchCap(t *testing.T) {
	f := newFake(t)
	f.json("/users/acme", `{"type":"Organization"}`)
	f.json("/orgs/acme/repos", `[{"full_name":"acme/app","private":true,"owner":{"login":"acme"}}]`)
	var days []string
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		created := r.URL.Query().Get("created")
		if created == ">=2026-11-01" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/app/actions/runs?page=2>; rel="next"`, f.srv.URL))
			fmt.Fprint(w, `{"total_count":1500,"workflow_runs":[{"id":1,"run_attempt":1,"status":"completed"}]}`)
			return
		}
		days = append(days, created)
		fmt.Fprint(w, `{"total_count":0,"workflow_runs":[]}`)
	}
	if _, err := f.collector("acme").monthUsage(); err != nil {
		t.Fatal(err)
	}
	if len(days) != 7 || days[0] != "2026-11-01" || days[6] != "2026-11-07" {
		t.Fatalf("day queries %v, want 2026-11-01..07", days)
	}
	if n := f.hits["/repos/acme/app/actions/runs"]; n != 8 {
		t.Fatalf("%d run list requests, want 1 capped page plus 7 days", n)
	}
}

func TestWaitingFindsOnlyUnassignedJobsInSelectedRepositories(t *testing.T) {
	f := newFake(t)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"queued"},{"id":2,"run_attempt":1,"status":"queued"}]}`)
	f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[{"id":1,"status":"queued","labels":["zerobill-wait"],"created_at":%q}]}`, ts(time.Minute)))
	f.json("/repos/acme/app/actions/runs/2/jobs", fmt.Sprintf(`{"jobs":[{"id":2,"status":"queued","labels":["zerobill-wait"],"runner_id":4,"created_at":%q}]}`, ts(time.Minute)))
	runs, err := f.collector("acme", "acme/app", "acme/other").Waiting([]string{"acme/app"})
	if err != nil || len(runs) != 1 || runs[0] != (Run{Repo: "acme/app", ID: 1, Attempt: 1, Label: "zerobill-wait"}) {
		t.Fatalf("waiting runs: %+v (%v)", runs, err)
	}
}

func TestSelfHostedQueueDiagnosticsDoNotTurnMissingTimeIntoStall(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/actions/runners", `{"runners":[{"status":"online","busy":true,"labels":[{"name":"home-ci"},{"name":"linux"}]}]}`)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"in_progress"},{"id":2,"run_attempt":1,"status":"waiting"}]}`)
	f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[
		{"id":1,"status":"queued","labels":["home-ci","arm64"]},
		{"id":2,"status":"queued","labels":["home-ci","linux"],"created_at":%q},
		{"id":3,"status":"pending","labels":["home-ci"]},
		{"id":4,"status":"queued","labels":["home-ci","linux"],"created_at":%q,"runner_group_id":5}
	]}`, ts(time.Minute), ts(-time.Minute)))
	f.json("/repos/acme/app/actions/runs/2/jobs", fmt.Sprintf(`{"jobs":[{"id":5,"status":"queued","labels":["home-ci"],"created_at":%q}]}`, ts(time.Hour)))
	r := f.collector("acme", "acme/app").Observe([]policy.Provider{{Name: "runner", Label: "home-ci", Kind: policy.SelfHosted}})
	if s := r.States["runner"]; s.OldestQueued != time.Minute {
		t.Fatalf("invalid or stale queue data tainted oldest queue: %+v", s)
	}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"busy", "missing", "future", "extra labels", "group access", "GitHub"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %q in %s", want, raw)
		}
	}
}

func TestCapacityCannotCrossBillingMonth(t *testing.T) {
	f := newFake(t)
	start := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	c := f.collector("acme")
	var rollover atomic.Bool
	c.Now = func() time.Time {
		if rollover.Load() {
			return start.Add(time.Second)
		}
		return start
	}
	f.routes["/organizations/acme/settings/billing/usage"] = func(w http.ResponseWriter, r *http.Request) {
		rollover.Store(true)
		fmt.Fprint(w, `{"usageItems":[]}`)
	}
	result := c.Observe([]policy.Provider{{Name: "github", Kind: policy.Metered}})
	if _, ok := result.States["github"]; ok || result.Errors["github"] == "" {
		t.Fatalf("old-month billing response accepted: %+v", result)
	}
}

func TestActiveJobsRevalidatedWhenRunListIsUnchanged(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/actions/runners", `{"runners":[{"status":"online","labels":[{"name":"home"}]}]}`)
	const runs = "/repos/acme/app/actions/runs"
	const jobs = "/repos/acme/app/actions/runs/123/jobs"
	f.routes[runs] = func(w http.ResponseWriter, r *http.Request) {
		body := `{"workflow_runs":[]}`
		etag := `"queued"`
		if r.URL.Query().Get("status") == "in_progress" {
			body = fmt.Sprintf(`{"workflow_runs":[{"id":123,"status":"in_progress","run_attempt":2,"created_at":%q}]}`, now.Add(-time.Hour).Format(time.RFC3339))
			etag = `"active"`
		}
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(304)
			return
		}
		fmt.Fprint(w, body)
	}
	f.routes[jobs] = func(w http.ResponseWriter, r *http.Request) {
		etag := `"jobs"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(304)
			return
		}
		if f.hits[jobs] == 1 {
			w.Header().Set("ETag", `"empty"`)
			fmt.Fprint(w, `{"jobs":[]}`)
			return
		}
		fmt.Fprintf(w, `{"jobs":[{"id":100,"run_attempt":2,"status":"queued","labels":["home"],"created_at":%q}]}`, now.Format(time.RFC3339))
	}
	c := f.collector("acme", "acme/app")
	c.GH.EnableConditionalReads()
	p := []policy.Provider{{Name: "runner", Kind: policy.SelfHosted, Label: "home", QueueTimeout: time.Minute}}
	for i := range 3 {
		c.Now = func() time.Time { return now.Add(time.Duration(i) * time.Minute) }
		got := c.Observe(p)
		if len(got.Errors) != 0 || got.States["runner"].OldestQueued != time.Duration(i)*time.Minute {
			t.Fatalf("minute %d: %+v", i, got)
		}
		if (i > 0) != (len(got.Candidates["runner"]) == 1) {
			t.Fatalf("minute %d: movable=%v", i, got.Candidates)
		}
	}
	if f.hits[runs] != 6 || f.hits[jobs] != 3 {
		t.Fatalf("polls: %v", f.hits)
	}
}

func TestColdMonthKeepsCompletedAttemptsAfterInterruptedRead(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/repos", `[
		{"full_name":"acme/one","private":true,"owner":{"login":"acme"}},
		{"full_name":"acme/two","private":true,"owner":{"login":"acme"}}
	]`)
	f.json("/repos/acme/one/actions/runs", `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"completed"}]}`)
	f.json("/repos/acme/one/actions/runs/1/jobs", `{"jobs":[]}`)
	f.routes["/repos/acme/two/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		if f.hits[r.URL.Path] == 1 {
			w.WriteHeader(http.StatusGatewayTimeout)
			return
		}
		fmt.Fprint(w, `{"workflow_runs":[]}`)
	}
	c := f.collector("acme")
	c.StatePath = filepath.Join(t.TempDir(), "cache.json")
	providers := []policy.Provider{{Name: "blacksmith", Kind: policy.Metered}}
	first := c.Observe(providers)
	if first.Errors["blacksmith"] == "" || len(first.States) != 0 {
		t.Fatalf("interrupted snapshot accepted: %+v", first)
	}
	second := c.Observe(providers)
	if len(second.Errors) != 0 || len(second.States) != 1 || f.hits["/repos/acme/one/actions/runs/1/jobs"] != 1 {
		t.Fatalf("cold month did not resume: %+v %v", second, f.hits)
	}
}

// GitHub can list a run and still answer 404 for its jobs, permanently.
func TestRunWithoutReadableJobsDoesNotBlockTheOthers(t *testing.T) {
	f := newFake(t)
	f.json("/orgs/acme/actions/runners", `{"runners":[]}`)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[{"id":1,"run_attempt":1,"status":"queued"},{"id":2,"run_attempt":1,"status":"queued"}]}`)
	f.routes["/repos/acme/app/actions/runs/1/jobs"] = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }
	f.json("/repos/acme/app/actions/runs/2/jobs", fmt.Sprintf(`{"jobs":[{"id":20,"status":"queued","labels":["home-ci"],"created_at":%q}]}`, ts(4*time.Minute)))
	c := f.collector("acme", "acme/app")
	c.StatePath = t.TempDir() + "/cache.json"
	c.Reads = NewQueueReads()
	c.Inventory = func() ([]github.Repo, error) { return []github.Repo{{Name: "acme/app", Private: true}}, nil }
	r := c.Observe([]policy.Provider{
		{Name: "runner", Label: "home-ci", Kind: policy.SelfHosted},
		{Name: "fallback", Label: "spare-ci", Kind: policy.SelfHosted, LastResort: true},
		{Name: "blacksmith", Kind: policy.Metered},
	})
	if len(r.Errors) != 0 || r.States["runner"].OldestQueued != 4*time.Minute || r.Queues["runner"].Causes["GitHub cannot list a run's jobs"] == 0 {
		t.Fatalf("%+v", r)
	}
	// One queue read serves both pools; the usage scan reads the same path once more.
	if got := f.hits["/repos/acme/app/actions/runs/2/jobs"]; got != 2 {
		t.Fatalf("read the queued run's jobs %d times", got)
	}
}

func TestColdDemandWithoutEvents(t *testing.T) {
	f := newFake(t)
	const runs = "/repos/acme/app/actions/runs"
	const jobs = runs + "/7/jobs"
	f.routes[runs] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"parent"`)
		if r.Header.Get("If-None-Match") == `"parent"` {
			w.WriteHeader(304)
			return
		}
		fmt.Fprint(w, `{"workflow_runs":[{"id":7,"status":"in_progress","run_attempt":2}]}`)
	}
	c := f.collector("acme", "acme/app")
	c.GH.EnableConditionalReads()
	for i, status := range []string{"waiting", "queued", "queued", "completed"} {
		f.json(jobs, fmt.Sprintf(`{"jobs":[
 {"id":5,"status":"queued","labels":["pool"],"run_attempt":1},
 {"id":6,"status":"queued","labels":["pool"],"run_attempt":2,"runner_id":9},
 {"id":8,"status":"%s","labels":["pool"],"run_attempt":2,"conclusion":%s}]}`, status, []string{"null", "null", "null", `"cancelled"`}[i]))
		c.Reads = NewQueueReads()
		for _, label := range []string{"pool", "other"} {
			got, err := c.PendingJobs(label)
			var want []PendingJob
			if status == "queued" && label == "pool" {
				want = []PendingJob{{Repo: "acme/app", RunID: 7, JobID: 8, Attempt: 2}}
			}
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("tick %d label %s: %v %v", i, label, got, err)
			}
		}
	}
	if f.hits[runs] != 8 || f.hits[jobs] != 4 {
		t.Fatalf("unexpected reads %v", f.hits)
	}
}

func TestShadowOwnerBoundary(t *testing.T) {
	f := newFake(t)
	c := f.collector("acme", "other/app")
	c.Reads = NewQueueReads()
	if _, err := c.PendingJobs("pool"); err == nil || len(f.hits) != 0 {
		t.Fatal("cross-owner query")
	}
}

func TestShadowFromQueue(t *testing.T) {
	f := newFake(t)
	f.json("/repos/acme/app/actions/runs", `{"workflow_runs":[{"id":7,"status":"queued","run_attempt":1}]}`)
	f.json("/repos/acme/app/actions/runs/7/jobs", `{"jobs":[{"id":12,"run_attempt":1,"status":"queued","labels":["pool"]}]}`)
	c := f.collector("acme", "acme/app")
	c.Reads = NewQueueReads()
	pending, err := c.PendingJobs("pool")
	if err != nil || len(pending) != 1 {
		t.Fatal(pending, err)
	}
	j := pending[0]
	key := fmt.Sprintf("%s/%d/%d/%d", j.Repo, j.RunID, j.Attempt, j.JobID)
	jobs := []policy.ShadowJob{{Owner: c.Owner, Key: key, Studio: true}}
	sample := policy.HostSample{At: now, FreeMiB: 10240, CPUs: 4, ServiceLatency: time.Millisecond, ServiceLimit: time.Second}
	for _, exclusive := range []bool{false, true} {
		sample.Exclusive = exclusive
		n, reason := policy.ShadowLimit(now, sample, 5120, 2, 3)
		result := policy.ProjectBurst(jobs, nil, n, 0, "")
		t.Logf("shadow eligible=%d reason=%s proposed=%d", n, reason, len(result))
		if (!exclusive && len(result) != 1) || (exclusive && len(result) != 0) {
			t.Fatal(result)
		}
	}
}
