package collect

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/policy"
)

var metered = []policy.Provider{{Name: "blacksmith", Kind: policy.Metered}, {Name: "github", Kind: policy.Metered}}

// claimsFake serves a private and a public repository. The private one also has
// run 3, created last month and still queued, so only the status query lists it.
func claimsFake(t *testing.T) *fake {
	f := newFake(t)
	f.json("/orgs/acme/repos", `[{"full_name":"acme/app","private":true,"owner":{"login":"acme"}},{"full_name":"acme/open","private":false,"owner":{"login":"acme"}}]`)
	f.json("/organizations/acme/settings/billing/usage", `{"usageItems":[{"product":"actions","sku":"Actions Linux","quantity":100,"unitType":"Minutes"}]}`)
	for repo, id := range map[string]int{"acme/app": 1, "acme/open": 2} {
		f.routes["/repos/"+repo+"/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
			run := func(id int) string {
				return fmt.Sprintf(`{"id":%d,"run_attempt":1,"status":"queued"}`, id)
			}
			switch {
			case r.URL.Query().Get("created") != "":
				fmt.Fprintf(w, `{"workflow_runs":[%s]}`, run(id))
			case r.URL.Query().Get("status") == "queued" && repo == "acme/app":
				fmt.Fprintf(w, `{"workflow_runs":[%s,%s]}`, run(id), run(3))
			default:
				fmt.Fprint(w, `{"workflow_runs":[]}`)
			}
		}
	}
	f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[
		{"id":10,"status":"queued","labels":["ubuntu-latest"]},
		{"id":11,"status":"in_progress","labels":["ubuntu-24.04"],"runner_name":"a","runner_group_name":"GitHub Actions","started_at":%q},
		{"id":12,"status":"queued","labels":["blacksmith-4vcpu-ubuntu-2404"]},
		{"id":13,"status":"completed","conclusion":"failure","labels":["ubuntu-latest"],"completed_at":%q,"started_at":%q},
		{"id":14,"status":"queued","labels":["home-ci"]},
		{"id":15,"status":"completed","conclusion":"success","labels":["ubuntu-latest"],"runner_name":"b","runner_group_name":"GitHub Actions","started_at":%q,"completed_at":%q}]}`,
		ts(25*time.Minute), ts(time.Minute), ts(time.Hour), ts(time.Hour), ts(30*time.Minute)))
	f.json("/repos/acme/open/actions/runs/2/jobs", `{"jobs":[
		{"id":20,"status":"queued","labels":["ubuntu-latest"]},
		{"id":21,"status":"queued","labels":["blacksmith-2vcpu-ubuntu-2404"]}]}`)
	f.json("/repos/acme/app/actions/runs/3/jobs", `{"jobs":[{"id":30,"status":"queued","labels":["ubuntu-latest"]}]}`)
	return f
}

func TestUnfinishedHostedJobsAreClaimedOnce(t *testing.T) {
	c := claimsFake(t).collector("acme")
	c.JobMinutes = 10
	r := c.Observe(metered)
	if len(r.Errors) != 0 {
		t.Fatal(r.Errors)
	}
	// GitHub: the queued job, the running one for its 25 elapsed minutes and last
	// month's queued run, on top of the report. The rejected job costs nothing and
	// the public repository is free.
	for name, want := range map[string]struct{ used, claimed float64 }{
		"github":     {100, 10 + 25 + 10},
		"blacksmith": {0, 10*2 + 10},
	} {
		s := r.States[name]
		if s.Claims == nil || s.UsedMinutes != want.used || s.Claims.Minutes != want.claimed || s.Claims.Unverified != "" {
			t.Errorf("%s: used %v claims %+v, want %+v", name, s.UsedMinutes, s.Claims, want)
		}
	}
	// Without enrollment nothing is claimed and the existing totals stand.
	legacy := claimsFake(t).collector("acme").Observe(metered)
	if s := legacy.States["github"]; s.Claims != nil || s.UsedMinutes != 100 {
		t.Fatalf("legacy %+v", s)
	}
}

func TestUsageThatCannotBeProvenIsMarked(t *testing.T) {
	for _, tt := range []struct {
		name, want string
		change     func(*fake, *Collector)
	}{
		{"unpriced runner", "cost is unknown", func(f *fake, _ *Collector) {
			f.json("/repos/acme/app/actions/runs/3/jobs", `{"jobs":[{"id":30,"status":"queued","labels":["windows-latest"]}]}`)
		}},
		{"finished unpriced job", "cost is unknown", func(f *fake, _ *Collector) {
			f.json("/repos/acme/app/actions/runs/3/jobs", `{"jobs":[]}`)
			f.json("/repos/acme/app/actions/runs/1/jobs", fmt.Sprintf(`{"jobs":[{"id":16,"status":"completed","conclusion":"success","labels":["macos-latest"],"runner_name":"m","runner_group_name":"GitHub Actions","started_at":%q,"completed_at":%q}]}`, ts(time.Hour), ts(time.Minute)))
		}},
		{"unknown plan", "plan cannot be read", func(_ *fake, c *Collector) { c.PlanUnknown = true }},
		{"unlisted jobs", "cannot list", func(f *fake, _ *Collector) {
			f.routes["/repos/acme/app/actions/runs/3/jobs"] = http.NotFound
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := claimsFake(t)
			c := f.collector("acme")
			c.JobMinutes = 10
			tt.change(f, c)
			s := c.Observe(metered[1:]).States["github"]
			if s.Claims == nil || !strings.Contains(s.Claims.Unverified, tt.want) {
				t.Fatalf("claims %+v", s.Claims)
			}
		})
	}
}

// Each allowance is only withheld by jobs that draw on it.
func TestUnpricedJobsBlockOnlyTheirProvider(t *testing.T) {
	for label, blocked := range map[string]string{"windows-latest": "github", "blacksmith-6vcpu-macos-15": "blacksmith"} {
		f := claimsFake(t)
		f.json("/repos/acme/app/actions/runs/3/jobs", `{"jobs":[{"id":30,"status":"queued","labels":["`+label+`"]}]}`)
		c := f.collector("acme")
		c.JobMinutes = 10
		for name, s := range c.Observe(metered).States {
			if s.Claims == nil || (s.Claims.Unverified != "") != (name == blocked) {
				t.Errorf("%s: %s claims %+v", label, name, s.Claims)
			}
		}
	}
}

// Public repositories run free on any hosted runner.
func TestPublicHostedMatrixKeepsUsageProven(t *testing.T) {
	f := claimsFake(t)
	f.json("/repos/acme/open/actions/runs/2/jobs", fmt.Sprintf(`{"jobs":[
		{"id":22,"status":"completed","conclusion":"success","labels":["windows-latest"],"runner_name":"w","runner_group_name":"GitHub Actions","started_at":%q,"completed_at":%q},
		{"id":23,"status":"queued","labels":["macos-latest"]}]}`, ts(time.Hour), ts(time.Minute)))
	c := f.collector("acme")
	c.JobMinutes = 10
	if s := c.Observe(metered[1:]).States["github"]; s.Claims == nil || s.Claims.Unverified != "" {
		t.Fatalf("claims %+v", s.Claims)
	}
}

// A partial read is a failed read, which blocks every write for that check.
func TestFailedClaimReadFailsTheProvider(t *testing.T) {
	f := claimsFake(t)
	f.routes["/repos/acme/app/actions/runs/3/jobs"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	c := f.collector("acme")
	c.JobMinutes = 10
	r := c.Observe(metered[1:])
	if _, ok := r.States["github"]; ok || r.Errors["github"] == "" {
		t.Fatalf("states %v errors %v", r.States, r.Errors)
	}
}

// The report bills what job history cannot see, such as archived and deleted
// repositories, against the same included amount.
func TestReportBeyondStandardLinuxIsUnproven(t *testing.T) {
	item := func(sku, repo string, net float64) string {
		return fmt.Sprintf(`{"product":"actions","sku":%q,"quantity":5,"unitType":"Minutes","repositoryName":%q,"netAmount":%v}`, sku, repo, net)
	}
	for name, tt := range map[string]struct{ item, want string }{
		"other SKU in a repository no longer listed": {item("Actions Windows", "acme/gone", 0), "other than standard Linux"},
		"other SKU without a repository":             {item("Actions macOS", "", 0), "other than standard Linux"},
		"charged minutes":                            {item("Actions Linux", "acme/app", 0.03), "charges for Actions minutes"},
		"charged public larger runner":               {item("Actions Linux 4-core", "open", 0.06), "charges for Actions minutes"},
		"public repository":                          {item("Actions Windows", "open", 0), ""},
		"public repository with its owner":           {item("Actions Windows", "Acme/Open", 0), ""},
		"private Linux":                              {item("Actions Linux", "app", 0), ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := claimsFake(t)
			f.json("/organizations/acme/settings/billing/usage", `{"usageItems":[`+tt.item+`]}`)
			c := f.collector("acme")
			c.JobMinutes = 10
			s := c.Observe(metered[1:]).States["github"]
			if s.Claims == nil || (tt.want == "") != (s.Claims.Unverified == "") || !strings.Contains(s.Claims.Unverified, tt.want) {
				t.Fatalf("claims %+v, want %q", s.Claims, tt.want)
			}
		})
	}
}

// The queued and in-progress scans are how runs older than last month are found.
func TestShortActiveRunListingIsUnproven(t *testing.T) {
	f := claimsFake(t)
	full := f.routes["/repos/acme/app/actions/runs"]
	f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("status") == "queued" {
			fmt.Fprint(w, `{"total_count":2,"workflow_runs":[{"id":1,"run_attempt":1,"status":"queued"}]}`)
			return
		}
		full(w, r)
	}
	c := f.collector("acme")
	c.JobMinutes = 10
	s := c.Observe(metered[1:]).States["github"]
	if s.Claims == nil || !strings.Contains(s.Claims.Unverified, "fewer runs or jobs") {
		t.Fatalf("claims %+v", s.Claims)
	}
}

// A listing shorter than GitHub's own count cannot prove usage, and the run is
// read again instead of being cached as finished.
func TestShortListingsAreNotCachedAsUsage(t *testing.T) {
	job := ran(50, "ubuntu-latest", "GitHub Actions", now.Add(-time.Hour), now.Add(-time.Minute))
	for name, path := range map[string]string{"jobs": "/repos/acme/app/actions/runs/5/jobs", "runs": "/repos/acme/app/actions/runs"} {
		t.Run(name, func(t *testing.T) {
			f := monthFake(t, job)
			full := f.routes[path]
			f.routes[path] = func(w http.ResponseWriter, r *http.Request) {
				switch {
				case name == "jobs":
					fmt.Fprintf(w, `{"total_count":2,"jobs":[%s]}`, job)
				case r.URL.Query().Get("created") == ">=2026-11-01" || r.URL.Query().Get("created") == ">=2026-10-01":
					fmt.Fprint(w, `{"total_count":3,"workflow_runs":[{"id":6,"run_attempt":1,"status":"completed"}]}`)
				default:
					fmt.Fprint(w, `{"workflow_runs":[]}`)
				}
			}
			c := f.collector("acme")
			c.JobMinutes = 10
			c.StatePath = filepath.Join(t.TempDir(), "cache.json")
			r := c.Observe(metered[1:])
			if s := r.States["github"]; len(r.Errors) != 0 || s.Claims == nil || !strings.Contains(s.Claims.Unverified, "fewer runs or jobs") {
				t.Fatalf("errors %v claims %+v", r.Errors, s.Claims)
			}
			f.routes[path] = full
			if s := c.Observe(metered[1:]).States["github"]; s.Claims == nil || s.Claims.Unverified != "" {
				t.Fatalf("recovered: %+v", s.Claims)
			}
			if f.hits["/repos/acme/app/actions/runs/5/jobs"] == 0 {
				t.Fatalf("run 5 never read: %v", f.hits)
			}
		})
	}
}

// A run that leaves a list between two pages shifts the next one past the
// reader, and the later page counts one run fewer.
func TestRunListsThatShiftBetweenPagesAreUnproven(t *testing.T) {
	for name, second := range map[string]string{
		"a run skipped":  `{"total_count":2,"workflow_runs":[]}`,
		"a run repeated": `{"total_count":3,"workflow_runs":[{"id":6,"run_attempt":1,"status":"queued"}]}`,
	} {
		for _, list := range []string{"created", "status"} {
			t.Run(name+" in the "+list+" list", func(t *testing.T) {
				f := monthFake(t, "")
				f.routes["/repos/acme/app/actions/runs"] = func(w http.ResponseWriter, r *http.Request) {
					switch q := r.URL.Query(); {
					case q.Get("page") == "2":
						fmt.Fprint(w, second)
					case list == "created" && q.Get("created") == ">=2026-11-01" || list == "status" && q.Get("status") == "queued":
						w.Header().Set("Link", fmt.Sprintf(`<%s%s?page=2>; rel="next"`, f.srv.URL, r.URL.Path))
						fmt.Fprint(w, `{"total_count":3,"workflow_runs":[{"id":5,"run_attempt":1,"status":"queued"},{"id":6,"run_attempt":1,"status":"queued"}]}`)
					default:
						fmt.Fprint(w, `{"workflow_runs":[]}`)
					}
				}
				c := f.collector("acme")
				c.JobMinutes = 10
				s := c.Observe(metered[1:]).States["github"]
				if s.Claims == nil || !strings.Contains(s.Claims.Unverified, "fewer runs or jobs") {
					t.Fatalf("claims %+v", s.Claims)
				}
			})
		}
	}
}

func TestLegacyAttemptsNeedFreshPricing(t *testing.T) {
	st := decodeState([]byte(`{"month":"2026-12","jobs":{"9":{"l":["windows-latest"],"m":2}},"runs":{"3/1":true}}`), "2026-12")
	if st.Runs["3/1"] || len(st.Jobs) != 0 {
		t.Fatal("legacy attempt can bypass pricing verification")
	}
}
