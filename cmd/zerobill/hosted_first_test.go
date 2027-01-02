package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/apply"
	"github.com/morhaf-ko/zerobill/internal/config"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	studioApple = "studio-macos-ci"
	sharedPool  = "zb-shared" // the controller fixture's label
)

// hostedFirstGitHub serves one organization with an enrolled repository, a public
// one that is also listed, and legacy, hosted-only and fallback-only repositories.
type hostedFirstGitHub struct {
	// mu guards every field while a controller process polls during the test.
	mu        sync.Mutex
	t         *testing.T
	variables map[string]string
	runners   string
	billed    float64
	billing   int // status of a failing billing report
	runs      map[string][]*fakeRun
	posts     []string
	messages  []string
	hook      int  // status of a failing webhook
	slow      bool // accept a cancellation without completing the run
	plan      string
	short     bool // count one more job than a listing returns
	down      bool // fail every job listing
	// stale accepts a variable write without changing what reads return, and
	// refused fails it.
	stale, refused bool
	writes         []string
	// listed counts the job listings of each run id.
	listed map[int]int
	// hidden answers 404 to every variable read, as GitHub does without access.
	hidden bool
	// workflow replaces hostedFirstWorkflow and sha its reviewed revision.
	workflow, sha string
	// org replaces acme as the owner served.
	org string
}

type fakeRun struct {
	id, attempt        int
	status, conclusion string
	jobs               []map[string]any
	created            time.Time // an hour before now when unset
	event              string    // push when unset
}

func queuedJob(id int, label string, created time.Time) map[string]any {
	return map[string]any{"id": id, "name": "build", "status": "queued", "labels": []string{label}, "created_at": created}
}

const hostedFirstWorkflow = "on: push\njobs:\n  build:\n    runs-on: ${{ vars.CI_RUNNER }}\n    steps: [{run: make}]\n  apple:\n    runs-on: " + studioApple + "\n    steps: [{run: make}]\n"

func (g *hostedFirstGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	// The routes below are written for acme; another owner is served the same way.
	org := cmp.Or(g.org, "acme")
	path := strings.Replace(r.URL.Path, "/"+org, "/acme", 1)
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case path == "/hook":
		if g.hook != 0 {
			w.WriteHeader(g.hook)
			return
		}
		body, _ := io.ReadAll(r.Body)
		g.messages = append(g.messages, string(body))
	case path == "/user":
		reply(map[string]any{"login": "operator"})
	case path == "/users/acme":
		reply(map[string]any{"type": "Organization"})
	case path == "/orgs/acme":
		reply(map[string]any{"plan": map[string]any{"name": cmp.Or(g.plan, "team")}})
	case path == "/orgs/acme/repos":
		var repos []map[string]any
		for _, name := range []string{"app", "infra", "legacy", "open", "vm"} {
			repos = append(repos, map[string]any{"full_name": org + "/" + name, "private": name != "open", "owner": map[string]any{"login": org}})
		}
		reply(repos)
	case len(parts) == 3 && parts[0] == "repos":
		id, ownerID := 10, 1
		if org == "bea" {
			id, ownerID = 20, 2
		}
		reply(map[string]any{"id": map[string]int{"app": id}[parts[2]], "full_name": org + "/" + parts[2], "private": true,
			"visibility": "private", "owner": map[string]any{"id": ownerID}})
	case path == "/orgs/acme/actions/runners":
		fmt.Fprintf(w, `{"runners":[%s]}`, g.runners)
	case path == "/organizations/acme/settings/billing/usage":
		if g.billing != 0 {
			w.WriteHeader(g.billing)
			return
		}
		reply(map[string]any{"usageItems": []any{map[string]any{"product": "actions", "sku": "Actions Linux", "quantity": g.billed, "unitType": "Minutes"}}})
	case strings.HasSuffix(path, "/contents/.github/workflows"):
		reply([]any{map[string]any{"name": "ci.yml", "path": ".github/workflows/ci.yml", "type": "file", "sha": cmp.Or(g.sha, reviewedSHA)}})
	case strings.HasSuffix(path, "/contents/.github/workflows/ci.yml"):
		reply(map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(cmp.Or(g.workflow, hostedFirstWorkflow))),
			"encoding": "base64", "sha": cmp.Or(g.sha, reviewedSHA)})
	case len(parts) > 4 && parts[4] == "variables":
		g.variable(w, r, org+"/"+parts[2], parts)
	case len(parts) > 4 && parts[4] == "runs":
		g.run(w, r, org+"/"+parts[2], parts[5:])
	default:
		g.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}
}

func (g *hostedFirstGitHub) variable(w http.ResponseWriter, r *http.Request, repo string, parts []string) {
	if r.Method != http.MethodGet {
		var in struct{ Value string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if g.refused {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		g.writes = append(g.writes, repo+" "+in.Value)
		if !g.stale {
			g.variables[repo] = in.Value
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	value, ok := g.variables[repo]
	if g.hidden {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 5 {
		list := []map[string]string{}
		if ok {
			list = append(list, map[string]string{"name": "CI_RUNNER", "value": value})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "variables": list})
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"value": value})
}

func (g *hostedFirstGitHub) run(w http.ResponseWriter, r *http.Request, repo string, rest []string) {
	encode := func(run *fakeRun) map[string]any {
		return map[string]any{"id": run.id, "run_attempt": run.attempt, "status": run.status, "conclusion": run.conclusion,
			"path": ".github/workflows/ci.yml", "head_sha": strings.Repeat("a", 40), "event": cmp.Or(run.event, "push"), "head_repository": map[string]any{"id": 10}, "created_at": cmp.Or(run.created, now.Add(-time.Hour))}
	}
	if len(rest) == 0 {
		list := []any{}
		for _, run := range g.runs[repo] {
			day := cmp.Or(run.created, now.Add(-time.Hour)).UTC().Format(time.DateOnly)
			if status := r.URL.Query().Get("status"); (status == "" || status == run.status) && createdOn(r.URL.Query().Get("created"), day) {
				list = append(list, encode(run))
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(list), "workflow_runs": list})
		return
	}
	id, _ := strconv.Atoi(rest[0])
	for _, run := range g.runs[repo] {
		if run.id != id {
			continue
		}
		switch {
		case r.Method == http.MethodPost:
			g.posts = append(g.posts, repo+" "+rest[1])
			g.move(repo, run, rest[1])
			w.WriteHeader(http.StatusAccepted)
		case rest[len(rest)-1] == "jobs":
			if g.listed == nil {
				g.listed = map[int]int{}
			}
			g.listed[id]++
			if g.down {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			for _, j := range run.jobs {
				j["run_attempt"] = run.attempt
			}
			total := len(run.jobs)
			if g.short {
				total++
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": total, "jobs": run.jobs})
		default:
			_ = json.NewEncoder(w).Encode(encode(run))
		}
		return
	}
	http.NotFound(w, r)
}

// move applies a recovery request the way GitHub would.
func (g *hostedFirstGitHub) move(repo string, run *fakeRun, action string) {
	switch action {
	case "cancel":
		if g.slow {
			return
		}
		run.status, run.conclusion = "completed", "cancelled"
		for _, j := range run.jobs {
			j["status"], j["conclusion"] = "completed", "cancelled"
		}
	case "rerun-failed-jobs":
		run.attempt, run.status, run.conclusion = run.attempt+1, "queued", ""
		for _, j := range run.jobs {
			j["id"], j["status"], j["conclusion"] = j["id"].(int)+100, "queued", ""
			j["labels"] = []string{g.variables[repo]}
		}
	}
}

// createdOn matches a day against GitHub's created filter: >=day, from..to or day.
func createdOn(filter, day string) bool {
	if from, ok := strings.CutPrefix(filter, ">="); ok {
		return day >= from
	}
	if from, to, ok := strings.Cut(filter, ".."); ok {
		return day >= from && day <= to
	}
	return filter == "" || filter == day
}

// listeners reports n online runners on the shared label.
func listeners(n int, busy bool) string {
	var out []string
	for i := range n {
		out = append(out, fmt.Sprintf(`{"name":"r%d","status":"online","busy":%t,"labels":[{"name":"home-ci"}]}`, i, busy))
	}
	return strings.Join(out, ",")
}

type hostedFirstRun struct {
	t     *testing.T
	g     *hostedFirstGitHub
	url   string
	state string
	clock time.Time
	c     *controller
	// preview restarts the controller as run without --apply.
	preview bool
	// enrollment is the controller config that enrolls app.
	enrollment *controllerFixture
}

func newHostedFirst(t *testing.T) *hostedFirstRun {
	t.Helper()
	g := &hostedFirstGitHub{t: t, variables: map[string]string{}, runners: listeners(1, false), billed: 100, runs: map[string][]*fakeRun{}}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	f := newControllerFixture(t)
	f.config["owners"] = []map[string]any{f.owner(0)}
	f.config["billing_accounts"] = map[string]map[string]string{"github": {"acme-pays": "acme"}, "blacksmith": {"acme-pays": "acme"}}
	for name, value := range map[string]string{
		"ZEROBILL_HOSTED_FIRST_LABEL": sharedPool, "ZEROBILL_HOSTED_FIRST_CONTROLLER": f.save(),
		"ZEROBILL_OWNER": "acme", "ZEROBILL_SELF_HOSTED_LABEL": "home-ci", "ZEROBILL_SELF_HOSTED_FALLBACK_LABEL": "casa-infra",
		"ZEROBILL_HOSTED_FIRST_REPOSITORIES": "app,open", "ZEROBILL_HOSTED_ONLY_REPOSITORIES": "vm",
		"ZEROBILL_FALLBACK_ONLY_REPOSITORIES": "infra", "ZEROBILL_SPENDING_BLOCKED_PROVIDERS": "github",
		"ZEROBILL_HOSTED_JOB_MINUTES": "10", "ZEROBILL_NOTIFY": srv.URL + "/hook",
	} {
		t.Setenv(name, value)
	}
	h := &hostedFirstRun{t: t, g: g, url: srv.URL, state: t.TempDir(), clock: now, enrollment: f}
	h.restart()
	return h
}

// restart builds a new controller from the environment and the state directory,
// as a service restart does, and runs the check that discovers workflows.
func (h *hostedFirstRun) restart() {
	h.t.Helper()
	cfg, err := loadConfig()
	if err != nil {
		h.t.Fatal(err)
	}
	a := &app{cfg: cfg, stateDir: h.state, gh: github.New("t")}
	a.gh.BaseURL = h.url
	a.gh.EnableConditionalReads()
	if err := a.connect(); err != nil {
		h.t.Fatal(err)
	}
	a.col.Now = func() time.Time { return h.clock }
	if h.c, err = newController(a, !h.preview); err != nil {
		h.t.Fatal(err)
	}
	h.check()
}

func (h *hostedFirstRun) check() line {
	h.t.Helper()
	h.clock = h.clock.Add(time.Minute)
	var buf bytes.Buffer
	if err := h.c.check(&buf, h.clock); err != nil {
		h.t.Fatal(err)
	}
	var l line
	if err := json.Unmarshal(buf.Bytes(), &l); err != nil {
		h.t.Fatal(err)
	}
	return l
}

func (h *hostedFirstRun) want(step string, variables map[string]string) line {
	h.t.Helper()
	l := h.check()
	if !maps.Equal(h.g.variables, variables) {
		h.t.Fatalf("%s: variables %v, want %v\n%+v", step, h.g.variables, variables, l)
	}
	return l
}

// routed is the variables with app on label and every other repository on its
// existing route. The public repository never gets one.
func routed(app string) map[string]string {
	return map[string]string{"acme/app": app, "acme/legacy": "home-ci", "acme/vm": githubLabel, "acme/infra": "casa-infra"}
}

// exhausted leaves app on the dynamic pool's label once the report alone reaches the
// reserve, which also sends the hosted-only repository to the waiting label.
func exhausted() map[string]string {
	v := routed(sharedPool)
	v["acme/vm"] = "zerobill-wait"
	return v
}

func (h *hostedFirstRun) queue(repo, label string, waiting time.Duration) *fakeRun {
	run := &fakeRun{id: 7, attempt: 1, status: "queued", jobs: []map[string]any{queuedJob(70, label, h.clock.Add(-waiting))}}
	h.g.runs[repo] = []*fakeRun{run}
	return run
}

func TestHostedFirstRoutesAcrossRestarts(t *testing.T) {
	h := newHostedFirst(t)
	h.want("hosted before the local pool", routed(githubLabel))

	h.restart()
	l := h.check()
	for _, route := range l.Routes {
		if len(route.Written) != 0 || len(route.Failed) != 0 {
			t.Fatalf("restart rewrote a verified route: %+v", route)
		}
	}

	// team includes 3000 minutes and keeps 5%. One queued job claims the last 10.
	// The hosted-only route keeps its existing numbers.
	h.g.billed = 2840
	h.queue("acme/app", githubLabel, time.Minute)
	l = h.want("claims exhaust the allowance inside the hold", routed(sharedPool))
	if l.Errors != nil {
		t.Fatal(l.Errors)
	}
	h.restart()
	h.want("still exhausted after a restart", routed(sharedPool))
	if len(h.g.posts) != 0 {
		t.Fatal(h.g.posts)
	}
}

// A sixth job behind five busy listeners, and jobs behind sleeping or withdrawn
// listeners, wait on the dynamic pool's label with and without hosted minutes.
// No route reads that label for recovery, so this holds for a repository that
// never enrolled and after a rollback too.
func TestHostedFirstWaitingIsNeverCancelled(t *testing.T) {
	for _, pool := range []struct{ name, runners string }{
		{"sixth job", strings.ReplaceAll(listeners(5, true), "home-ci", sharedPool)},
		{"listeners withdrawn under pressure", ""},
		{"listeners offline", `{"name":"studio-zb-1","status":"offline","labels":[{"name":"zb-shared"}]}`},
	} {
		t.Run(pool.name, func(t *testing.T) {
			h := newHostedFirst(t)
			h.g.billed = 2850
			h.want("hosted exhausted", exhausted())
			h.g.runners = pool.runners
			run := h.queue("acme/app", sharedPool, 30*time.Minute)
			other := &fakeRun{id: 9, attempt: 1, status: "queued", jobs: []map[string]any{queuedJob(90, sharedPool, h.clock.Add(-30*time.Minute))}}
			h.g.runs["acme/legacy"] = []*fakeRun{other}
			// The fixed Apple job waits in its own run, so it cannot be what keeps the Linux one.
			apple := &fakeRun{id: 8, attempt: 1, status: "queued", jobs: []map[string]any{queuedJob(80, studioApple, h.clock.Add(-30*time.Minute))}}
			apple.jobs[0]["name"] = "apple"
			h.g.runs["acme/app"] = append(h.g.runs["acme/app"], apple)
			for range 3 {
				h.check()
			}
			h.restart()
			// A new month restores hosted capacity for future jobs only.
			h.g.billed = 0
			h.check()
			h.check()
			if h.g.variables["acme/app"] != githubLabel || len(h.g.posts) != 0 || run.attempt != 1 {
				t.Fatalf("variables %v, requests %v", h.g.variables, h.g.posts)
			}
			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
			h.restart()
			for range 3 {
				h.check()
			}
			if len(h.g.posts) != 0 || run.attempt != 1 || other.attempt != 1 {
				t.Fatalf("after rollback: %v", h.g.posts)
			}
		})
	}
}

// The whole path from a parked job to a guest: hosted minutes are exhausted and
// no listener exists, so only a job queued on the pool's label can start one.
func TestHostedFirstParkedJobStartsDynamicCapacity(t *testing.T) {
	h := newHostedFirst(t)
	h.g.billed, h.g.runners = 2850, ""
	run := h.queue("acme/app", "zerobill-wait", 5*time.Minute)
	// With no runner anywhere the legacy route falls back, as it did before.
	v := exhausted()
	v["acme/legacy"] = "casa-infra"
	h.want("hosted exhausted", v)
	for range 3 {
		h.restart()
		h.check()
	}
	if !slices.Equal(h.g.posts, []string{"acme/app cancel", "acme/app rerun-failed-jobs"}) || run.attempt != 2 || run.jobs[0]["labels"].([]string)[0] != sharedPool {
		t.Fatalf("requests %v, run %+v", h.g.posts, run)
	}

	if err := controllerCommand(context.Background(), []string{"init", h.enrollment.save()}, io.Discard); err != nil {
		t.Fatal(err)
	}
	r := h.enrollment.start(h.url)
	// Casa takes the job if it accepts its lease first, so close it.
	r.drivers["casa"].pressure = 2
	r.wait("one guest", func() bool { return len(r.drivers["studio"].guests) == 1 })
	r.settle()
	r.guests(1, 0)
	if g := r.drivers["studio"].guests[0]; g.Owner != 1 || g.Want != (supervisor.Job{Repo: 10, Run: 7, ID: 170, Attempt: 2, Profile: "standard"}) {
		t.Fatalf("guest %+v", g)
	}
	r.stop(syscall.SIGTERM)
	h.check()
	if len(h.g.posts) != 2 || run.attempt != 2 {
		t.Fatalf("touched the job again: %v", h.g.posts)
	}
}

// A job that spills onto the pool's label starts a guest with no listener
// waiting. Once that guest has the job, host pressure stops new guests only:
// neither the controller nor periodic routing stops the running job or cancels
// the one still queued.
func TestHostedFirstSpillSurvivesHostPressure(t *testing.T) {
	h := newHostedFirst(t)
	h.g.billed, h.g.runners = 2850, ""
	v := exhausted()
	v["acme/legacy"] = "casa-infra"
	h.want("hosted exhausted", v)
	run := h.queue("acme/app", sharedPool, time.Minute)
	if err := controllerCommand(context.Background(), []string{"init", h.enrollment.save()}, io.Discard); err != nil {
		t.Fatal(err)
	}
	r := h.enrollment.start(h.url)
	studio := r.drivers["studio"]
	// As above: only Studio may take the job.
	r.drivers["casa"].pressure = 2
	r.wait("one guest", func() bool { return len(studio.guests) == 1 })
	guest := studio.guests[0]
	if guest.Want != (supervisor.Job{Repo: 10, Run: 7, ID: 70, Attempt: 1, Profile: "standard"}) {
		t.Fatalf("guest %+v", guest)
	}

	// GitHub gives the job to that guest's listener.
	h.g.mu.Lock()
	run.status = "in_progress"
	run.jobs[0]["status"], run.jobs[0]["runner_id"], run.jobs[0]["runner_name"] = "in_progress", 5, guest.Name
	h.g.mu.Unlock()
	studio.accepted = map[string]supervisor.Job{guest.Name: guest.Want}
	status := func() supervisor.Status {
		st, err := r.hosts["studio"].Status()
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	running := func() bool {
		st := status()
		return len(st.Guests) == 1 && st.Guests[0].Running != "" && st.Guests[0].Live
	}
	r.wait("the assignment", running)

	for _, host := range r.drivers {
		host.pressure = 2
	}
	r.wait("closed admission", func() bool { return status().Closed == "pressure" })
	next := &fakeRun{id: 8, attempt: 1, status: "queued", jobs: []map[string]any{queuedJob(80, sharedPool, h.clock.Add(-time.Minute))}}
	h.g.mu.Lock()
	h.g.runs["acme/app"] = append(h.g.runs["acme/app"], next)
	h.g.mu.Unlock()
	r.wait("the second job read", func() bool {
		h.g.mu.Lock()
		defer h.g.mu.Unlock()
		return h.g.listed[8] > 2
	})
	r.settle()
	for range 3 {
		h.restart()
		h.check()
	}
	r.guests(1, 0)
	if !running() || len(studio.stopped) != 0 {
		t.Fatalf("pressure stopped an accepted job: stopped %v, status %+v", studio.stopped, status())
	}
	r.stop(syscall.SIGTERM)
	h.g.mu.Lock()
	defer h.g.mu.Unlock()
	if len(h.g.posts) != 0 || run.status != "in_progress" || run.attempt != 1 || next.status != "queued" || next.attempt != 1 {
		t.Fatalf("requests %v, runs %+v %+v", h.g.posts, run, next)
	}
}

// Anything the controller would refuse gets no write and no recovery, while the
// other routes go on as before.
func TestHostedFirstRefusesWhatTheControllerCannotVerify(t *testing.T) {
	job := "jobs:\n  build:\n    runs-on: ${{ vars.CI_RUNNER }}\n"
	for name, tt := range map[string]struct {
		change func(*testing.T, *hostedFirstRun)
		why    string
	}{
		"pull request": {func(_ *testing.T, h *hostedFirstRun) { h.g.workflow = "on: [push, pull_request]\n" + job }, "pull_request"},
		"reusable call": {func(_ *testing.T, h *hostedFirstRun) {
			h.g.workflow = "on: push\n" + job + "  shared:\n    uses: acme/ci/.github/workflows/x.yml@main\n"
		}, "reusable workflow"},
		"reusable workflow": {func(_ *testing.T, h *hostedFirstRun) { h.g.workflow = "on: workflow_call\n" + job }, "workflow_call"},
		"unreviewed edit":   {func(_ *testing.T, h *hostedFirstRun) { h.g.sha = strings.Repeat("b", 40) }, "not at a revision"},
		"not enrolled": {func(t *testing.T, h *hostedFirstRun) {
			h.enrollment.owner(0)["repositories"].([]map[string]any)[0]["name"] = "acme/other"
		}, "does not enroll it"},
		"another label":                    {func(_ *testing.T, h *hostedFirstRun) { h.enrollment.config["label"] = "zb-other" }, "not hosted_first_label"},
		"too much memory":                  {func(_ *testing.T, h *hostedFirstRun) { h.enrollment.config["job_memory_mib"] = 4096 }, "job_memory_mib"},
		"infrastructure on the pool label": {func(_ *testing.T, h *hostedFirstRun) { h.enrollment.owner(0)["infrastructure_label"] = sharedPool }, "infrastructure_label"},
		"owner not enrolled":               {func(_ *testing.T, h *hostedFirstRun) { h.enrollment.owner(0)["login"] = "other" }, "must be named"},
		"disabled":                         {func(_ *testing.T, h *hostedFirstRun) { h.enrollment.config["enabled"] = false }, "disabled"},
		"no controller config": {func(t *testing.T, _ *hostedFirstRun) {
			t.Setenv("ZEROBILL_HOSTED_FIRST_CONTROLLER", "/nonexistent/controller.yaml")
		}, "no such file"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			tt.change(t, h)
			h.enrollment.save()
			h.g.variables["acme/app"] = "home-ci"
			h.g.runners, h.g.writes = "", nil
			parked := h.queue("acme/app", "zerobill-wait", 30*time.Minute)
			h.restart()
			l := h.check()
			if h.g.variables["acme/app"] != "home-ci" || len(h.g.posts) != 0 || parked.attempt != 1 ||
				slices.ContainsFunc(h.g.writes, func(w string) bool { return strings.HasPrefix(w, "acme/app ") }) {
				t.Fatalf("writes %v, requests %v", h.g.writes, h.g.posts)
			}
			if h.g.variables["acme/vm"] != githubLabel || h.g.variables["acme/infra"] != "casa-infra" || h.g.variables["acme/legacy"] == "" {
				t.Fatalf("legacy routes: %v", h.g.variables)
			}
			warned := slices.ContainsFunc(l.Warnings, func(s string) bool { return strings.Contains(s, "acme/app: hosted-first refused") })
			if !strings.Contains(l.Errors["write acme/app/CI_RUNNER"], tt.why) || !warned {
				t.Fatalf("errors %v, warnings %v, want %q", l.Errors, l.Warnings, tt.why)
			}
		})
	}
}

// The controller config is edited under a running writer. Every read after the
// edit would otherwise move app to the pool and recover its parked job.
func TestHostedFirstHoldsOnAChangedEnrollment(t *testing.T) {
	const changed = "enrollment for this owner changed since start"
	repos := func(h *hostedFirstRun) []map[string]any {
		return h.enrollment.owner(0)["repositories"].([]map[string]any)
	}
	for name, tt := range map[string]struct {
		change func(*hostedFirstRun)
		why    string
	}{
		"repository removed": {func(h *hostedFirstRun) { repos(h)[0]["name"], repos(h)[0]["id"] = "acme/other", 11 }, changed},
		"repository added": {func(h *hostedFirstRun) {
			h.enrollment.owner(0)["repositories"] = append(repos(h), map[string]any{"id": 11, "name": "acme/other", "workflows": repos(h)[0]["workflows"]})
		}, changed},
		"revision added": {func(h *hostedFirstRun) {
			repos(h)[0]["workflows"] = map[string][]string{".github/workflows/ci.yml": {reviewedSHA, strings.Repeat("b", 40)}}
		}, changed},
		"owner id":             {func(h *hostedFirstRun) { h.enrollment.owner(0)["id"] = 3 }, changed},
		"infrastructure label": {func(h *hostedFirstRun) { h.enrollment.owner(0)["infrastructure_label"] = "other-infra" }, changed},
		"label":                {func(h *hostedFirstRun) { h.enrollment.config["label"] = "zb-other" }, "not hosted_first_label"},
		"disabled":             {func(h *hostedFirstRun) { h.enrollment.config["enabled"] = false }, "disabled"},
		"invalid":              {func(h *hostedFirstRun) { h.enrollment.config["unknown"] = true }, "field unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			h.want("enrolled", routed(githubLabel))
			// Routing opens none of these, so it works without them.
			for _, secret := range []string{"acme.token", "acme.key", "controller.key"} {
				if err := os.Remove(h.enrollment.path(secret)); err != nil {
					t.Fatal(err)
				}
			}
			original, err := os.ReadFile(h.enrollment.path("controller.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			tt.change(h)
			h.enrollment.save()

			h.g.billed, h.g.runners, h.g.writes = 2850, "", nil
			run := h.queue("acme/app", "zerobill-wait", 30*time.Minute)
			held := exhausted()
			held["acme/app"], held["acme/legacy"] = githubLabel, "casa-infra"
			for range 3 {
				l := h.want("held, other routes move", held)
				if why := l.Errors["write acme/app/CI_RUNNER"]; !strings.Contains(why, tt.why) {
					t.Fatalf("refusal %q, want %q", why, tt.why)
				}
			}
			if len(h.g.posts) != 0 || run.attempt != 1 ||
				slices.ContainsFunc(h.g.writes, func(w string) bool { return strings.HasPrefix(w, "acme/app ") }) {
				t.Fatalf("writes %v, requests %v", h.g.writes, h.g.posts)
			}

			h.enrollment.write("controller.yaml", original, 0o600)
			held["acme/app"] = sharedPool
			h.want("the edit undone", held)
			if !slices.Equal(h.g.posts, []string{"acme/app cancel"}) {
				t.Fatalf("requests %v", h.g.posts)
			}
		})
	}
}

// Enrollment changes between a cancellation and its completion. Neither the force
// cancel nor the rerun onto the pool is sent until it reads as before.
func TestHostedFirstHoldsARecoveryOnAChangedEnrollment(t *testing.T) {
	h := newHostedFirst(t)
	h.g.billed, h.g.runners, h.g.slow = 2850, "", true
	run := h.queue("acme/app", "zerobill-wait", 5*time.Minute)
	h.check()
	cancelled := []string{"acme/app cancel"}
	if !slices.Equal(h.g.posts, cancelled) {
		t.Fatalf("requests %v", h.g.posts)
	}

	app := h.enrollment.owner(0)["repositories"].([]map[string]any)[0]
	reviewed := app["workflows"]
	app["workflows"] = map[string][]string{".github/workflows/ci.yml": {strings.Repeat("b", 40)}}
	h.enrollment.save()
	// Past the wait after which a queued run is force-cancelled.
	h.clock = h.clock.Add(10 * time.Minute)
	h.check()
	if !slices.Equal(h.g.posts, cancelled) {
		t.Fatalf("requests while still queued %v", h.g.posts)
	}
	// GitHub finishes the cancellation.
	h.g.slow = false
	h.g.move("acme/app", run, "cancel")
	h.check()
	if !slices.Equal(h.g.posts, cancelled) || run.attempt != 1 {
		t.Fatalf("requests once cancelled %v", h.g.posts)
	}

	app["workflows"] = reviewed
	h.enrollment.save()
	h.check()
	if !slices.Equal(h.g.posts, []string{"acme/app cancel", "acme/app rerun-failed-jobs"}) || run.attempt != 2 || run.jobs[0]["labels"].([]string)[0] != sharedPool {
		t.Fatalf("requests %v, run %+v", h.g.posts, run)
	}
}

// A pull_request run keeps its event when rerun. On the pool's label it would
// withhold the whole repository, so it stays parked.
func TestHostedFirstLeavesAnUnverifiableParkedRun(t *testing.T) {
	h := newHostedFirst(t)
	h.g.billed, h.g.runners = 2850, ""
	run := h.queue("acme/app", "zerobill-wait", 5*time.Minute)
	run.event = "pull_request"
	l := h.check()
	for range 3 {
		h.check()
	}
	if h.g.variables["acme/app"] != sharedPool || len(h.g.posts) != 0 || run.attempt != 1 {
		t.Fatalf("requests %v, line %+v", h.g.posts, l)
	}
}

// Jobs parked on the waiting label still use the guarded recovery, across restarts.
func TestHostedFirstRecoversParkedJobsAcrossRestarts(t *testing.T) {
	h := newHostedFirst(t)
	h.g.billed = 2850
	h.want("hosted exhausted", exhausted())
	run := h.queue("acme/app", "zerobill-wait", 5*time.Minute)
	h.g.billed = 0
	h.check()
	if !slices.Equal(h.g.posts, []string{"acme/app cancel"}) {
		t.Fatal(h.g.posts)
	}
	for range 3 {
		h.restart()
		h.check()
	}
	if !slices.Equal(h.g.posts, []string{"acme/app cancel", "acme/app rerun-failed-jobs"}) || run.attempt != 2 || run.jobs[0]["labels"].([]string)[0] != githubLabel {
		t.Fatalf("requests %v, run %+v", h.g.posts, run)
	}
}

// Manual pauses are how an operator records a hosted incident.
func TestHostedFirstIncidentAndProhibitions(t *testing.T) {
	// pause and resume write under XDG_STATE_HOME, so the controller reads there too.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	h := newHostedFirst(t)
	dir, err := config.StateDir()
	if err != nil {
		t.Fatal(err)
	}
	h.state = dir
	h.restart()
	h.want("healthy", routed(githubLabel))
	h.queue("acme/app", githubLabel, 30*time.Minute)

	if err := pause([]string{"github"}, h.clock); err != nil {
		t.Fatal(err)
	}
	paused := routed(sharedPool)
	paused["acme/vm"] = "zerobill-wait"
	h.want("incident", paused)
	if len(h.g.posts) != 0 {
		t.Fatal("cancelled a job queued on the hosted label", h.g.posts)
	}
	// Pausing the dynamic pool leaves the existing pools alone.
	if err := pause([]string{"shared"}, h.clock); err != nil {
		t.Fatal(err)
	}
	paused["acme/app"] = "zerobill-wait"
	h.want("dynamic pool prohibited", paused)
	if err := pause([]string{"runner"}, h.clock); err != nil {
		t.Fatal(err)
	}
	paused["acme/legacy"] = "casa-infra"
	h.want("local pools prohibited", paused)
	for _, name := range []string{"github", "shared", "runner"} {
		if err := resume([]string{name}); err != nil {
			t.Fatal(err)
		}
	}
	h.want("recovered", routed(githubLabel))

	// Revoking the confirmation takes the hosted tier away at once.
	t.Setenv("ZEROBILL_SPENDING_BLOCKED_PROVIDERS", "")
	h.restart()
	h.want("spending block unconfirmed", routed(sharedPool))
}

// A failed read writes nothing, so the old hosted label stays live and is reported.
func TestHostedFirstReportsAStaleHostedRoute(t *testing.T) {
	h := newHostedFirst(t)
	h.want("healthy", routed(githubLabel))
	stale := func() (sent int) {
		for _, m := range h.g.messages {
			if strings.Contains(m, "acme/app/CI_RUNNER still routes to") {
				sent++
			}
		}
		return sent
	}
	h.g.billing = http.StatusInternalServerError
	h.want("failed read", routed(githubLabel))
	h.restart()
	l := h.want("still failing", routed(githubLabel))
	if stale() != 1 || len(l.Warnings) == 0 || l.Errors["write"] == "" {
		t.Fatalf("messages %q, line %+v", h.g.messages, l)
	}
	h.g.billing = 0
	h.want("recovered", routed(githubLabel))
	h.g.billing = http.StatusInternalServerError
	h.want("failing again", routed(githubLabel))
	if stale() != 2 {
		t.Fatalf("messages %q", h.g.messages)
	}
}

// count is how many messages mention text.
func (g *hostedFirstGitHub) count(text string) (n int) {
	for _, m := range g.messages {
		n += strings.Count(m, text)
	}
	return n
}

// failed finishes a run whose job never reached a runner.
func (h *hostedFirstRun) failed(repo, label string, more ...map[string]any) {
	job := queuedJob(90, label, h.clock.Add(-time.Minute))
	job["status"], job["conclusion"], job["completed_at"] = "completed", "failure", h.clock
	run := &fakeRun{id: 9, attempt: 1, status: "completed", conclusion: "failure", jobs: append([]map[string]any{job}, more...)}
	if len(more) != 0 {
		run.status, run.conclusion = "queued", ""
	}
	h.g.runs[repo] = []*fakeRun{run}
}

// A job that failed without a runner is reported once, with its cause unproven,
// and is never rerun. The same run keeps its parked job from being moved.
func TestHostedFirstReportsFailuresWithoutRetrying(t *testing.T) {
	h := newHostedFirst(t)
	h.want("healthy", routed(githubLabel))
	h.failed("acme/app", githubLabel, queuedJob(91, "zerobill-wait", h.clock.Add(-5*time.Minute)))
	h.g.runs["acme/app"][0].jobs[1]["name"] = "parked"
	h.failed("acme/legacy", githubLabel)
	h.failed("acme/open", githubLabel)

	h.g.hook = http.StatusBadGateway
	l := h.check()
	why := l.Hosted["acme/app#9 build"]
	if len(l.Hosted) != 1 || !strings.Contains(why, "cause unproven") || !strings.Contains(why, "not cancelled or rerun") || l.Errors["notify hosted"] == "" {
		t.Fatalf("line %+v", l)
	}
	h.g.hook = 0
	h.restart()
	for range 3 {
		h.check()
	}
	h.restart()
	l = h.check()
	if h.g.count("actions/runs/9 (build)") != 1 || len(l.Hosted) != 0 || len(h.g.posts) != 0 {
		t.Fatalf("messages %q, reported %v, requests %v", h.g.messages, l.Hosted, h.g.posts)
	}
}

// A queued hosted job whose provider takes no new work is reported, not moved.
func TestHostedFirstReportsIneligibleQueuedJobs(t *testing.T) {
	h := newHostedFirst(t)
	h.want("healthy", routed(githubLabel))
	h.queue("acme/app", githubLabel, 30*time.Minute)
	if l := h.check(); len(l.Hosted) != 0 {
		t.Fatalf("eligible job reported: %v", l.Hosted)
	}
	h.g.billed = 2850
	l := h.check()
	if !strings.Contains(l.Hosted["acme/app#7 build"], "takes no new work (github: free minutes at reserve)") {
		t.Fatalf("line %+v", l)
	}
	h.restart()
	if l = h.check(); len(l.Hosted) != 0 || len(h.g.posts) != 0 || h.g.count("actions/runs/7") != 0 {
		t.Fatalf("reported %v, requests %v, messages %q", l.Hosted, h.g.posts, h.g.messages)
	}
}

// Rolling a repository back restores its usual route without touching the runs
// that queued on the pool's label. Runs on the usual labels recover as always.
func TestHostedFirstRollbackKeepsQueuedRuns(t *testing.T) {
	for name, fault := range map[string]func(*hostedFirstGitHub){
		"clean":                         func(*hostedFirstGitHub) {},
		"accepted but reads stay stale": func(g *hostedFirstGitHub) { g.stale = true },
		"write fails":                   func(g *hostedFirstGitHub) { g.refused = true },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			h.g.billed = 2850
			h.want("hosted exhausted", exhausted())
			h.g.runners = `{"name":"r","status":"offline","labels":[{"name":"home-ci"}]}`
			old := h.queue("acme/app", sharedPool, 30*time.Minute)
			h.check()

			// Hosted minutes are free again, which the usual order would move a run to.
			h.g.billed = 0
			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
			fault(h.g)
			h.restart()
			for range 3 {
				h.restart()
				if l := h.check(); h.g.refused && l.Errors["write acme/app/CI_RUNNER"] == "" {
					t.Fatalf("failed rollback write not reported: %+v", l)
				}
			}
			if len(h.g.posts) != 0 || old.attempt != 1 {
				t.Fatalf("queued work touched: %v", h.g.posts)
			}
			if h.g.stale || h.g.refused {
				return
			}
			h.clock = h.clock.Add(time.Hour)
			later := h.queue("acme/app", "home-ci", 30*time.Minute)
			later.id, later.created = 11, h.clock.Add(-30*time.Minute)
			h.check()
			if !slices.Equal(h.g.posts, []string{"acme/app cancel"}) {
				t.Fatalf("later run: %v", h.g.posts)
			}
		})
	}
}

// saved is the state on disk, which is all a restarted controller knows.
func (h *hostedFirstRun) saved() apply.State {
	h.t.Helper()
	st, err := apply.LoadState(filepath.Join(h.state, "applied.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	return st
}

func warned(l line, text string) bool {
	return slices.ContainsFunc(l.Warnings, func(s string) bool { return strings.Contains(s, text) })
}

// A write that reports success, or fails, is not evidence of a rollback. Until a
// read returns the usual value the rollback is reported, across restarts, and
// nothing is recovered on that value. The pool label record outlives it.
func TestHostedFirstRollbackNeedsAReadback(t *testing.T) {
	for name, fault := range map[string]func(*hostedFirstGitHub, bool){
		"accepted but reads stay stale": func(g *hostedFirstGitHub, on bool) { g.stale = on },
		"write fails":                   func(g *hostedFirstGitHub, on bool) { g.refused = on },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			h.g.billed = 2850
			h.want("hosted exhausted", exhausted())
			h.g.runners = `{"name":"r","status":"offline","labels":[{"name":"home-ci"}]}`
			old := h.queue("acme/app", sharedPool, 30*time.Minute)

			h.g.billed = 0
			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
			fault(h.g, true)
			h.restart()
			// A run stalled on the usual label would move to the value being written.
			later := &fakeRun{id: 11, attempt: 1, status: "queued", created: h.clock.Add(-30 * time.Minute),
				jobs: []map[string]any{queuedJob(110, "home-ci", h.clock.Add(-30*time.Minute))}}
			h.g.runs["acme/app"] = append(h.g.runs["acme/app"], later)
			for range 3 {
				l := h.check()
				if l.Errors["write acme/app/CI_RUNNER"] == "" || !warned(l, "acme/app: hosted-first rollback not verified") {
					t.Fatalf("line %+v", l)
				}
				for _, route := range l.Routes {
					if slices.Contains(route.Written, "acme/app") {
						t.Fatalf("unverified write reported as written: %+v", route)
					}
				}
				record := h.saved().HostedVariables["acme/app"]
				if record.Resumed || record.Restored || record.Unverified != githubLabel || h.g.variables["acme/app"] != sharedPool || len(h.g.posts) != 0 {
					t.Fatalf("record %+v, variables %v, requests %v", record, h.g.variables, h.g.posts)
				}
				h.restart()
			}
			if h.g.count("acme/app: hosted-first rollback not verified") != 1 {
				t.Fatalf("messages %q", h.g.messages)
			}

			// The next check after the fault clears writes and reads again.
			fault(h.g, false)
			l := h.check()
			record := h.saved().HostedVariables["acme/app"]
			// The repository had no variable before, so only the route is confirmed.
			if h.g.variables["acme/app"] != githubLabel || !record.Resumed || record.Restored || record.Unverified != "" ||
				warned(l, "not verified") || !warned(l, "exact restoration pending") {
				t.Fatalf("variables %v, record %+v, line %+v", h.g.variables, record, l)
			}
			if !slices.Equal(h.g.posts, []string{"acme/app cancel"}) || old.attempt != 1 {
				t.Fatalf("requests %v", h.g.posts)
			}
			h.restart()
			if l = h.check(); warned(l, "not verified") || !h.saved().PoolLabels[sharedPool] || old.status != "queued" {
				t.Fatalf("pool labels %v, run %+v, line %+v", h.saved().PoolLabels, old, l)
			}
		})
	}
}

// An enrolled write that no read confirms is not recorded as applied or written,
// and a hosted label that may be live is reported once across restarts.
func TestHostedFirstWriteNeedsAReadback(t *testing.T) {
	h := newHostedFirst(t)
	h.g.variables["acme/app"] = "home-ci"
	h.g.stale = true
	parked := h.queue("acme/app", "zerobill-wait", 30*time.Minute)
	for range 3 {
		l := h.check()
		st := h.saved()
		if _, applied := st.Routes["acme/app/CI_RUNNER"]; applied || st.HostedVariables["acme/app"].Unverified != githubLabel ||
			!strings.Contains(l.Errors["write acme/app/CI_RUNNER"], "write not verified") ||
			!warned(l, "may route to "+githubLabel) || len(h.g.posts) != 0 || parked.attempt != 1 {
			t.Fatalf("state %+v, requests %v, line %+v", st, h.g.posts, l)
		}
		for _, route := range l.Routes {
			if slices.Contains(route.Written, "acme/app") {
				t.Fatalf("unverified write reported as written: %+v", route)
			}
		}
		h.restart()
	}
	if h.g.count("acme/app/CI_RUNNER may route to") != 1 {
		t.Fatalf("messages %q", h.g.messages)
	}
	h.g.stale = false
	l := h.check()
	st := h.saved()
	if st.Routes["acme/app/CI_RUNNER"].Label != githubLabel || st.HostedVariables["acme/app"].Unverified != "" || l.Errors != nil {
		t.Fatalf("state %+v, line %+v", st, l)
	}
}

// The first write is preceded by a saved record of the value it replaces, also
// when there was none. Only hosted-first repositories get one.
func TestHostedFirstRecordsThePreviousValue(t *testing.T) {
	for name, previous := range map[string]string{"a value": "home-ci", "no variable": ""} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			if previous != "" {
				h.g.variables["acme/app"] = previous
			}
			h.g.billed = 2850
			h.want("hosted exhausted", exhausted())
			records := h.saved().HostedVariables
			got := ""
			if p := records["acme/app"].Previous; p != nil {
				got = *p
			}
			if len(records) != 1 || got != previous {
				t.Fatalf("records %+v, recorded %q, want %q", records, got, previous)
			}
		})
	}
}

// When the usual route writes the recorded value back, the rollback is complete at
// once: nothing is pending, and enrolling again records the value found then.
func TestHostedFirstRollbackToTheRecordedValue(t *testing.T) {
	h := newHostedFirst(t)
	h.g.variables["acme/app"] = "home-ci"
	h.want("enrolled", routed(githubLabel))
	t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
	h.restart()
	l := h.want("rolled back", routed("home-ci"))
	record := h.saved().HostedVariables["acme/app"]
	if !record.Resumed || !record.Restored || warned(l, "acme/app") || h.g.count("acme/app: hosted-first") != 0 {
		t.Fatalf("record %+v, line %+v, messages %q", record, l, h.g.messages)
	}
	h.g.variables["acme/app"] = "set-later"
	t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "app,open")
	h.restart()
	h.check()
	record = h.saved().HostedVariables["acme/app"]
	if *record.Previous != "set-later" || record.Restored {
		t.Fatalf("record %+v", record)
	}
}

// A usual route that differs from the record, or a repository that had no
// variable, leaves exact restoration pending. Routing goes on as usual, enrolling
// again keeps the baseline, and only a read of the recorded state closes it. The
// recorded value is untrusted and reaches neither the log nor the webhook.
func TestHostedFirstKeepsExactRestorationPending(t *testing.T) {
	const hostile = "leak-me <!channel> $(reboot)"
	for name, previous := range map[string]string{"another value": hostile, "no variable": ""} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			if previous != "" {
				h.g.variables["acme/app"] = previous
			}
			h.g.billed = 2850
			h.want("hosted exhausted", exhausted())
			check := func(step string) line {
				t.Helper()
				l := h.check()
				logged, err := json.Marshal(l)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(logged), "leak-me") || h.g.count("leak-me") != 0 {
					t.Fatalf("%s: the recorded value was copied out: %s %q", step, logged, h.g.messages)
				}
				return l
			}
			pending := func(step string, l line) {
				t.Helper()
				record := h.saved().HostedVariables["acme/app"]
				got := ""
				if record.Previous != nil {
					got = *record.Previous
				}
				if record.Restored || got != previous || !warned(l, "exact restoration pending") {
					t.Fatalf("%s: record %+v, line %+v", step, record, l)
				}
			}

			h.g.billed = 0
			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
			h.restart()
			l := check("rollback")
			pending("rollback", l)
			if h.g.variables["acme/app"] != "home-ci" || l.Errors != nil {
				t.Fatalf("variables %v, errors %v", h.g.variables, l.Errors)
			}

			// The usual route keeps moving, with nothing held back.
			h.g.runners = `{"name":"r","status":"offline","labels":[{"name":"home-ci"}]}`
			for range 2 {
				h.restart()
				l = check("legacy route")
				pending("legacy route", l)
				if h.g.variables["acme/app"] != githubLabel || l.Errors != nil {
					t.Fatalf("variables %v, errors %v", h.g.variables, l.Errors)
				}
			}
			if h.g.count("acme/app: hosted-first exact restoration pending") != 1 {
				t.Fatalf("messages %q", h.g.messages)
			}

			// Enrolling again keeps the baseline, and so does the next rollback.
			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "app,open")
			h.restart()
			check("enrolled again")
			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
			h.restart()
			pending("rolled back again", check("rolled back again"))

			// With run stopped the operator restores the record by hand. The next
			// check reads it before the usual route replaces it.
			if previous == "" {
				delete(h.g.variables, "acme/app")
			} else {
				h.g.variables["acme/app"] = previous
			}
			h.restart()
			l = check("restored")
			record := h.saved().HostedVariables["acme/app"]
			if !record.Restored || !warned(l, "read back as recorded") || warned(l, "pending") ||
				h.g.variables["acme/app"] != githubLabel || l.Errors != nil {
				t.Fatalf("record %+v, variables %v, line %+v", record, h.g.variables, l)
			}
			if l = check("done"); warned(l, "acme/app") {
				t.Fatalf("line %+v", l)
			}
		})
	}
}

// The value hosted-first itself wrote is not a restoration, even when it matches
// the record: the usual route is about to replace it.
func TestHostedFirstOwnWriteIsNotARestoration(t *testing.T) {
	h := newHostedFirst(t)
	h.g.variables["acme/app"] = githubLabel
	h.want("enrolled", routed(githubLabel))
	t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
	h.restart()
	l := h.want("rolled back", routed("home-ci"))
	if h.saved().HostedVariables["acme/app"].Restored || !warned(l, "exact restoration pending") {
		t.Fatalf("record %+v, line %+v", h.saved().HostedVariables["acme/app"], l)
	}
}

// A stale read can return the recorded value. It is not repeated in the error.
func TestHostedFirstUnverifiedWriteDoesNotCopyTheValue(t *testing.T) {
	h := newHostedFirst(t)
	h.g.variables["acme/app"] = "leak-me"
	h.g.stale = true
	l := h.check()
	logged, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(l.Errors["write acme/app/CI_RUNNER"], "does not hold") ||
		strings.Contains(string(logged), "leak-me") || h.g.count("leak-me") != 0 {
		t.Fatalf("line %s, messages %q", logged, h.g.messages)
	}
}

// GitHub also answers 404 for a repository the token cannot see, which must not
// be recorded as having no variable.
func TestHostedFirstDoesNotGuessThatAVariableIsAbsent(t *testing.T) {
	h := newHostedFirst(t)
	h.g.hidden = true
	l := h.check()
	if len(h.saved().HostedVariables) != 0 || h.g.variables["acme/app"] != "" ||
		!strings.Contains(l.Errors["write acme/app/CI_RUNNER"], "cannot tell whether CI_RUNNER is absent") {
		t.Fatalf("records %+v, line %+v", h.saved().HostedVariables, l)
	}
}

// Without a saved record there is no write.
func TestHostedFirstWritesNothingWithoutARecord(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	h := newHostedFirst(t)
	h.g.variables["acme/app"] = "home-ci"
	if err := os.Chmod(h.state, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(h.state, 0o700) })
	l := h.check()
	if h.g.variables["acme/app"] != "home-ci" || len(h.c.state.HostedVariables) != 0 ||
		!strings.Contains(l.Errors["write acme/app/CI_RUNNER"], "not recorded") {
		t.Fatalf("variables %v, line %+v", h.g.variables, l)
	}
}

// A rolled-back repository whose workflows no longer read CI_RUNNER gets no write.
// Its restoration stays pending until a read shows the recorded state, which for a
// repository that had no variable means the operator removed it. A 404 from a
// repository ZeroBill cannot list is not that.
func TestHostedFirstRollbackWithoutACallerNeedsTheRecordedValue(t *testing.T) {
	for name, previous := range map[string]string{"a value": "old-label", "no variable": ""} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			if previous != "" {
				h.g.variables["acme/app"] = previous
			}
			h.want("enrolled", routed(githubLabel))
			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
			h.g.workflow, h.g.writes = "on: push\njobs:\n  build:\n    runs-on: "+studioApple+"\n", nil
			h.restart()
			for range 2 {
				if l := h.check(); !warned(l, "acme/app: hosted-first exact restoration pending") {
					t.Fatalf("line %+v", l)
				}
				h.restart()
			}
			if len(h.g.writes) != 0 || h.g.count("exact restoration pending") != 1 {
				t.Fatalf("writes %v, messages %q", h.g.writes, h.g.messages)
			}
			h.g.hidden = true
			if l := h.check(); h.saved().HostedVariables["acme/app"].Restored || !warned(l, "cannot check the restoration") {
				t.Fatalf("hidden: line %+v", l)
			}
			h.g.hidden = false
			if previous == "" {
				delete(h.g.variables, "acme/app")
			} else {
				h.g.variables["acme/app"] = previous
			}
			if l := h.check(); warned(l, "pending") || !h.saved().HostedVariables["acme/app"].Restored || len(h.g.writes) != 0 {
				t.Fatalf("writes %v, line %+v", h.g.writes, l)
			}
		})
	}
}

// A state directory holding another owner's records is refused.
func TestHostedFirstRecordOutsideOwnerIsRefused(t *testing.T) {
	h := newHostedFirst(t)
	st := apply.State{HostedVariables: map[string]apply.HostedVariable{"other/app": {}}}
	if err := apply.SaveState(filepath.Join(h.state, "applied.json"), st); err != nil {
		t.Fatal(err)
	}
	if _, err := newController(h.c.a, true); err == nil || !strings.Contains(err.Error(), "outside configured owner") {
		t.Fatal(err)
	}
}

// A rollback can drop the pool's settings, or hand its label to a self-hosted
// pool that recovery reads. Jobs queued on it stay, across restarts.
func TestHostedFirstRememberedPoolLabelSurvivesReuse(t *testing.T) {
	for name, setting := range map[string]string{
		"as the primary label":  "ZEROBILL_SELF_HOSTED_LABEL",
		"as the fallback label": "ZEROBILL_SELF_HOSTED_FALLBACK_LABEL",
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			h.g.billed = 2850
			h.want("hosted exhausted", exhausted())
			run := h.queue("acme/app", sharedPool, 30*time.Minute)

			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
			t.Setenv("ZEROBILL_HOSTED_FIRST_LABEL", "")
			if setting == "ZEROBILL_SELF_HOSTED_LABEL" {
				t.Setenv("ZEROBILL_FALLBACK_ONLY_REPOSITORIES", "")
				t.Setenv("ZEROBILL_SELF_HOSTED_FALLBACK_LABEL", "")
			}
			t.Setenv(setting, sharedPool)
			h.g.billed = 0
			h.g.runners = `{"name":"r","status":"offline","labels":[{"name":"zb-shared"}]}`
			for range 3 {
				h.restart()
				h.check()
			}
			if len(h.g.posts) != 0 || run.attempt != 1 {
				t.Fatalf("pool job touched: %v", h.g.posts)
			}
		})
	}
}

// Rolling back with a recovery in flight must neither repeat a request nor move
// the run back: a rerun already on the pool completes its journal, and a run
// only cancelled so far restarts on the usual route.
func TestHostedFirstRollbackDuringRecovery(t *testing.T) {
	for name, tt := range map[string]struct {
		checks int
		label  string
	}{
		"cancelled, not yet rerun": {1, githubLabel},
		"rerun sent to the pool":   {2, sharedPool},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			h.g.billed, h.g.runners = 2850, ""
			run := h.queue("acme/app", "zerobill-wait", 5*time.Minute)
			for range tt.checks {
				h.check()
			}
			if len(h.g.posts) != tt.checks {
				t.Fatalf("setup: %v", h.g.posts)
			}
			t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
			t.Setenv("ZEROBILL_HOSTED_FIRST_LABEL", "")
			h.g.billed = 0
			// Short of the five minutes a hosted rerun has to be picked up.
			for range 2 {
				h.restart()
				h.check()
			}
			want := []string{"acme/app cancel", "acme/app rerun-failed-jobs"}
			if !slices.Equal(h.g.posts, want) || run.attempt != 2 || run.jobs[0]["labels"].([]string)[0] != tt.label {
				t.Fatalf("requests %v, run %+v", h.g.posts, run)
			}
			for key, m := range h.c.state.Cancelled {
				if m.NeedsAttention() {
					t.Fatalf("%s: %s", key, m.Problem)
				}
			}
		})
	}
}

// A shared or unrecognized allowance, or a job listing that comes up short, takes
// the hosted tier away without blocking the other routes.
func TestHostedFirstNeedsItsOwnCompleteUsage(t *testing.T) {
	for name, change := range map[string]func(*hostedFirstGitHub){
		"enterprise allowance": func(g *hostedFirstGitHub) { g.plan = "enterprise" },
		"short job listing":    func(g *hostedFirstGitHub) { g.short = true },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			h.want("healthy", routed(githubLabel))
			change(h.g)
			h.queue("acme/app", githubLabel, time.Minute)
			h.want("before restart", routed(sharedPool))
			h.restart()
			l := h.want("unproven", routed(sharedPool))
			if l.Errors != nil || len(h.g.posts) != 0 {
				t.Fatalf("errors %v, requests %v", l.Errors, h.g.posts)
			}
		})
	}
}

// A GitHub outage writes and cancels nothing, even with the local pool withdrawn
// and jobs waiting on every label.
func TestHostedFirstOutageDuringPressureChangesNothing(t *testing.T) {
	h := newHostedFirst(t)
	h.want("healthy", routed(githubLabel))
	h.g.runners = ""
	for id, label := range []string{githubLabel, "home-ci", sharedPool, "zerobill-wait"} {
		run := &fakeRun{id: id + 1, attempt: 1, status: "queued", jobs: []map[string]any{queuedJob(10*(id+1), label, h.clock.Add(-30*time.Minute))}}
		h.g.runs["acme/app"] = append(h.g.runs["acme/app"], run)
	}
	h.g.down = true
	for range 2 {
		h.restart()
		l := h.want("outage", routed(githubLabel))
		if l.Errors["write"] == "" || len(h.g.posts) != 0 {
			t.Fatalf("errors %v, requests %v", l.Errors, h.g.posts)
		}
	}
}

// Rehearses "Restoring a recorded value" in docs/reference.md. The operator's read
// and write use the same REST calls as gh variable get and set.
func TestHostedFirstRestoresARecordedValue(t *testing.T) {
	h := newHostedFirst(t)
	// Before enrollment the usual route had verified this value; the operator records it.
	h.g.variables["acme/app"] = "home-ci"
	operator := &apply.Writer{GH: github.New("t")}
	operator.GH.BaseURL = h.url
	const recorded = "home-ci"
	if err := operator.Verify("acme/app", "CI_RUNNER", recorded); err != nil {
		t.Fatal(err)
	}
	h.want("enrolled", routed(githubLabel))
	// ZeroBill saved the same value before it wrote over it.
	if p := h.saved().HostedVariables["acme/app"].Previous; p == nil || *p != recorded {
		t.Fatalf("recorded %v", p)
	}
	hosted := h.queue("acme/app", githubLabel, time.Minute)
	shared := &fakeRun{id: 8, attempt: 1, status: "queued", jobs: []map[string]any{queuedJob(80, sharedPool, h.clock.Add(-30*time.Minute))}}
	h.g.runs["acme/app"] = append(h.g.runs["acme/app"], shared)

	// Routing is stopped: the operator is the only writer. The recorded label
	// has an online listener, so it is safe to restore.
	h.g.writes = nil
	if _, err := operator.Set("acme/app", "CI_RUNNER", recorded); err != nil {
		t.Fatal(err)
	}
	if err := operator.Verify("acme/app", "CI_RUNNER", recorded); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.g.writes, []string{"acme/app home-ci"}) || len(h.g.posts) != 0 || hosted.attempt != 1 || shared.attempt != 1 {
		t.Fatalf("writes %v, requests %v", h.g.writes, h.g.posts)
	}

	// Starting the controller again is a different rollback: the current usual
	// route replaces the recorded value. Queued work is still left alone.
	h.g.runners = `{"name":"r","status":"offline","labels":[{"name":"home-ci"}]}`
	t.Setenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES", "")
	h.restart()
	h.check()
	h.check()
	if h.g.variables["acme/app"] != githubLabel || len(h.g.posts) != 0 {
		t.Fatalf("variables %v, requests %v", h.g.variables, h.g.posts)
	}
}

// stateFiles is every file in the state directory with its content and write time.
func stateFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(path)
		files[strings.TrimPrefix(path, dir)] = info.ModTime().Format(time.RFC3339Nano) + " " + string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestHostedFirstStatusRefusesUnreviewedWorkflow(t *testing.T) {
	h := newHostedFirst(t)
	h.g.sha = strings.Repeat("b", 40)
	h.g.billed = 3000
	var out bytes.Buffer
	if err := reportStatus(&out, h.c.a); err != nil {
		t.Fatal(err)
	}
	const want = "acme/app/CI_RUNNER unchanged .github/workflows/ci.yml is not at a revision the controller config lists as reviewed"
	if !strings.Contains(strings.Join(strings.Fields(out.String()), " "), want) {
		t.Fatalf("want %q in status:\n%s", want, out.String())
	}
}

// A hosted-first check that applies nothing is a shadow: it may run beside the
// applied controller, so it writes no file, sends no message and changes nothing
// on GitHub, while its output still shows the minutes it claims.
func TestHostedFirstShadowWritesNothing(t *testing.T) {
	for name, applied := range map[string]bool{"empty state": false, "beside applied state": true} {
		t.Run(name, func(t *testing.T) {
			h := newHostedFirst(t)
			finished := func(id int) *fakeRun {
				job := queuedJob(10*id, githubLabel, h.clock.Add(-time.Hour))
				job["status"], job["conclusion"], job["runner_name"], job["runner_group_name"] = "completed", "success", "GitHub Actions 1", "GitHub Actions"
				job["started_at"], job["completed_at"] = h.clock.Add(-30*time.Minute), h.clock.Add(-25*time.Minute)
				return &fakeRun{id: id, attempt: 1, status: "completed", conclusion: "success", jobs: []map[string]any{job}}
			}
			if applied {
				// The check after discovery reads hosted usage and saves the cache.
				h.g.runs["acme/app"] = []*fakeRun{finished(5)}
				h.check()
			} else {
				h.state = t.TempDir()
			}
			before, writes := stateFiles(t, h.state), slices.Clone(h.g.writes)
			if (before["/cache.json"] != "" && before["/applied.json"] != "") != applied || (len(before) == 0) == applied {
				t.Fatalf("state files %v", slices.Collect(maps.Keys(before)))
			}
			h.preview, h.g.messages = true, nil
			// A finished job would be cached, a queued one is claimed, and the
			// spent report moves app off the hosted tier, which applied routing
			// announces.
			h.queue("acme/app", githubLabel, time.Minute)
			h.g.runs["acme/app"] = append(h.g.runs["acme/app"], finished(6))
			h.restart()
			l := h.check()
			claimed := func(want float64) {
				t.Helper()
				if got := l.Observed["github"].ClaimedMinutes; got == nil || *got != want {
					t.Fatalf("claimed minutes %v, want %v: %+v", got, want, l)
				}
			}
			claimed(10)
			h.g.billed = 3000
			l = h.check()
			claimed(10)
			app := slices.IndexFunc(l.Routes, func(r routeLine) bool { return r.Repository == "acme/app" })
			if l.Apply || l.Errors != nil || l.Routes[app].Label != sharedPool || l.Routes[app].Written != nil {
				t.Fatalf("shadow line %+v", l)
			}

			var report bytes.Buffer
			if err := reportStatus(&report, h.c.a); err != nil || !strings.Contains(report.String(), "github: 10 claimed minutes") {
				t.Fatalf("status: %v\n%s", err, report.String())
			}
			// The cache is reused across checks, seeded from the applied one.
			want := map[bool]int{true: 1}[applied]
			if h.g.listed[5] != want || h.g.listed[6] != 1 {
				t.Fatalf("job listings %v", h.g.listed)
			}
			if !applied {
				var saved bytes.Buffer
				if err := localStatus(&saved, h.c.a, h.clock); err != nil || !strings.Contains(saved.String(), "only run --apply saves one") {
					t.Fatalf("local status: %v\n%s", err, saved.String())
				}
			}
			if got := stateFiles(t, h.state); !maps.Equal(got, before) {
				t.Fatalf("shadow wrote state: %v, want %v", got, before)
			}
			if len(h.g.messages) != 0 || len(h.g.posts) != 0 || !slices.Equal(h.g.writes, writes) {
				t.Fatalf("messages %q, requests %v, writes %v", h.g.messages, h.g.posts, h.g.writes)
			}
		})
	}
}

// A run waiting for approval since before last month takes the last included
// minutes. With no reserve the repository moves to the free pool.
func TestHostedFirstClaimsAnApprovalDelayedSinceBeforeLastMonth(t *testing.T) {
	t.Setenv("ZEROBILL_GITHUB_RESERVE_PERCENT", "0")
	h := newHostedFirst(t)
	h.g.billed = 2995 // team includes 3000
	h.want("five free minutes left", routed(githubLabel))

	run := h.queue("acme/app", githubLabel, time.Minute)
	run.status, run.created = "waiting", h.clock.AddDate(0, 0, -45)
	run.jobs[0]["status"] = "waiting"
	// The hosted-only route keeps the billed figure, as before.
	l := h.want("the waiting job claims them", routed(sharedPool))
	if l.Errors != nil || len(h.g.posts) != 0 {
		t.Fatalf("errors %v, posts %v", l.Errors, h.g.posts)
	}
}

func TestHostedFirstStudioOnlyColdStart(t *testing.T) {
	h := newHostedFirst(t)
	h.enrollment.config["studio_only"] = true
	h.enrollment.config["job_memory_mib"] = 4096
	h.enrollment.config["hosts"] = map[string]string{"studio": h.enrollment.path("studio.crt")}
	delete(h.enrollment.owner(0), "infrastructure_label")
	h.enrollment.save()
	h.g.billed, h.g.runners = 2850, ""
	h.restart()
	line := h.check()
	if got := h.g.variables["acme/app"]; got != sharedPool {
		t.Fatalf("no hosted minutes or live listener: got %q, want %q, errors %v", got, sharedPool, line.Errors)
	}
}

func TestHostedVariablesOnly(t *testing.T) {
	h := newHostedFirst(t)
	writer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer writer" || !strings.HasPrefix(r.URL.Path, "/repos/acme/app/actions/variables") {
			t.Errorf("unexpected writer request %s", r.URL.Path)
			w.WriteHeader(403)
			return
		}
		h.g.ServeHTTP(w, r)
	}))
	defer writer.Close()
	h.c.variables = github.New("writer")
	h.c.variables.BaseURL = writer.URL
	h.want("only enrolled variable", map[string]string{"acme/app": githubLabel})
	h.g.billed = 2850
	h.queue("acme/app", "zerobill-wait", 30*time.Minute)
	h.want("future jobs switch to the pool", map[string]string{"acme/app": sharedPool})
	if len(h.g.posts) != 0 || len(h.g.writes) != 2 {
		t.Fatalf("job requests %v, variable writes %v", h.g.posts, h.g.writes)
	}
}
