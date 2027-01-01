package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/demand"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
)

const (
	secret = "c3ludGhldGljLWppdC1jb25maWc="
	ci     = ".github/workflows/ci.yml"
	name   = "studio-zb-1"
)

type m = map[string]any

type fakeRun struct {
	updated time.Time
	id      int64
	status  string
	jobs    []m
}

// fake is one owner's GitHub: one private repository that accepts one token.
type fake struct {
	mu            sync.Mutex
	srv           *httptest.Server
	full, token   string
	ownerID, id   int64
	repo          m
	runs          []fakeRun
	runners       []m
	blob          string
	next          int64
	pageSize      int
	fail          map[string]int // status by "METHOD path suffix"
	rewrite       func(path string, body m)
	posted        []m
	deleted       []string
	lost          bool // GitHub makes the runner but the answer is lost
	answer        string
	onDelete      func() int // runs before a removal; a status refuses it
	completedRead int
	redirect      map[string]int // status by "METHOD path suffix"
	redirected    int            // requests answered with a redirect
	moved         int            // requests that followed one
}

func newFake(t *testing.T, login string, ownerID, repoID int64) *fake {
	f := &fake{full: login + "/app", token: "token-" + login, ownerID: ownerID, id: repoID, blob: "reviewed", next: 100, fail: map[string]int{},
		repo: m{"id": repoID, "full_name": login + "/app", "private": true, "visibility": "private", "owner": m{"id": ownerID}}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if got := r.Header.Get("Authorization"); got != "Bearer "+f.token {
			t.Errorf("%s: wrong credential", r.URL.Path)
		}
		f.serve(t, w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/moved/") {
		// The target would accept anything, so following it looks like success.
		f.moved++
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(m{"runner": runnerJSON(101, name, "shared"), "encoded_jit_config": secret})
		return
	}
	for key, code := range f.redirect {
		method, suffix, _ := strings.Cut(key, " ")
		if r.Method == method && strings.HasSuffix(r.URL.Path, suffix) {
			f.redirected++
			w.Header().Set("Location", f.srv.URL+"/moved"+r.URL.RequestURI())
			w.WriteHeader(code)
			return
		}
	}
	for key, code := range f.fail {
		method, suffix, _ := strings.Cut(key, " ")
		if r.Method == method && strings.HasSuffix(r.URL.Path, suffix) {
			w.WriteHeader(code)
			return
		}
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/repos/"+f.full)
	if !ok {
		t.Errorf("request outside the owner: %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	send := func(body m) {
		if f.rewrite != nil {
			f.rewrite(rest, body)
		}
		_ = json.NewEncoder(w).Encode(body)
	}
	switch {
	case rest == "":
		send(f.repo)
	case rest == "/contents/"+ci:
		send(m{"sha": f.blob})
	case rest == "/actions/runs":
		status := r.URL.Query().Get("status")
		if status == "completed" {
			f.completedRead++
		}
		runs := []m{}
		for _, run := range f.runs {
			if status == "" || run.status == status {
				runs = append(runs, m{"id": run.id, "updated_at": run.updated, "run_attempt": 1, "status": run.status, "event": "push", "path": ci,
					"head_sha": "abc", "head_repository": m{"id": f.id}})
			}
		}
		send(m{"total_count": len(runs), "workflow_runs": runs})
	case strings.HasPrefix(rest, "/actions/runs/"):
		for _, run := range f.runs {
			if rest == fmt.Sprintf("/actions/runs/%d/jobs", run.id) {
				send(m{"total_count": len(run.jobs), "jobs": run.jobs})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case rest == "/actions/runners" && r.Method == http.MethodGet:
		page, size := 1, len(f.runners)
		if n, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil {
			page = n
		}
		if f.pageSize > 0 {
			size = f.pageSize
		}
		from, to := min((page-1)*size, len(f.runners)), min(page*size, len(f.runners))
		if to < len(f.runners) {
			w.Header().Set("Link", fmt.Sprintf(`<%s%s?per_page=100&page=%d>; rel="next"`, f.srv.URL, r.URL.Path, page+1))
		}
		send(m{"total_count": len(f.runners), "runners": append([]m{}, f.runners[from:to]...)})
	case rest == "/actions/runners/generate-jitconfig" && r.Method == http.MethodPost:
		var body m
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		f.posted = append(f.posted, body)
		f.next++
		made := runnerJSON(f.next, body["name"].(string), "shared")
		f.runners = append(f.runners, made)
		switch {
		case f.lost:
			w.WriteHeader(http.StatusBadGateway)
		case f.answer != "":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, f.answer)
		default:
			w.WriteHeader(http.StatusCreated)
			send(m{"runner": made, "encoded_jit_config": secret})
		}
	case strings.HasPrefix(rest, "/actions/runners/") && r.Method == http.MethodDelete:
		if f.onDelete != nil {
			if code := f.onDelete(); code != 0 {
				w.WriteHeader(code)
				return
			}
		}
		id := strings.TrimPrefix(rest, "/actions/runners/")
		f.deleted = append(f.deleted, id)
		f.runners = slices.DeleteFunc(f.runners, func(x m) bool { return fmt.Sprint(x["id"]) == id })
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	}
}

func runnerJSON(id int64, name, shared string) m {
	return m{"id": id, "name": name, "status": "online", "busy": false,
		"labels": []m{{"name": "self-hosted"}, {"name": "Linux"}, {"name": "X64"}, {"name": shared}}}
}

func (f *fake) set(change func(*fake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// assign puts an in_progress job on the runner.
func (f *fake) assign(runnerID int64, runner string) {
	f.runs = []fakeRun{{id: 7, status: "in_progress", jobs: []m{{"id": 8, "run_attempt": 1, "status": "in_progress",
		"labels": []string{"shared"}, "runner_id": runnerID, "runner_name": runner}}}}
}

// finish completes the run and removes the one-job runner, as GitHub does.
func (f *fake) finish() {
	f.runs[0].status, f.runs[0].jobs[0]["status"] = "completed", "completed"
	f.runners = slices.DeleteFunc(f.runners, func(x m) bool { return x["id"] == f.runs[0].jobs[0]["runner_id"] })
}

func (f *fake) source() demand.Source {
	gh := github.New(f.token)
	gh.BaseURL = f.srv.URL
	login, _, _ := strings.Cut(f.full, "/")
	return demand.Source{Collector: &collect.Collector{GH: gh, Owner: login}, Profile: "standard",
		Scope: collect.QueueScope{OwnerID: f.ownerID, Label: "shared", InfraLabel: "infra",
			Repos: []collect.TrustedRepo{{ID: f.id, Name: f.full, Workflows: map[string][]string{ci: {"reviewed"}}}}}}
}

func newRecord(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "runners.json")
	if err := Init(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func open(t *testing.T, path string, fakes ...*fake) *Registrar {
	t.Helper()
	cfg := Config{Host: "studio"}
	for _, f := range fakes {
		cfg.Owners = append(cfg.Owners, f.source())
	}
	r, err := Open(cfg, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func setup(t *testing.T) (*fake, *Registrar, string) {
	f, path := newFake(t, "acme", 1, 10), newRecord(t)
	return f, open(t, path, f), path
}

func register(t *testing.T, r *Registrar) {
	t.Helper()
	jit, err := r.Register(t.Context(), 1, 10, name, "standard")
	if err != nil || string(jit) != secret {
		t.Fatalf("register: %q, %v", jit, err)
	}
}

func read(t *testing.T, r *Registrar) linuxhost.Runner {
	t.Helper()
	got, err := r.Runner(t.Context(), 1, 10, name)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOneJobAcrossRestart(t *testing.T) {
	f, r, path := setup(t)
	if s, err := r.Scope(t.Context(), 1, 10); err != nil || !s.Private || !s.Trusted || s.Owner != 1 || s.CheckedAt.IsZero() {
		t.Fatalf("scope %+v, %v", s, err)
	}
	register(t, r)
	body, _ := json.Marshal(f.posted)
	if string(body) != `[{"labels":["self-hosted","linux","shared"],"name":"studio-zb-1","runner_group_id":1}]` {
		t.Fatalf("posted %s", body)
	}
	if raw, err := os.ReadFile(path); err != nil || strings.Contains(string(raw), secret) || !strings.Contains(string(raw), `"Runner":101`) {
		t.Fatalf("record %s, %v", raw, err)
	}
	if got := read(t, r); !got.Registered || !got.Online || !got.Idle || got.Busy || got.Job != nil {
		t.Fatalf("listening: %+v", got)
	}

	r.Close()
	r = open(t, path, f)
	f.set(func(f *fake) { f.assign(101, name) })
	got := read(t, r)
	if !got.Busy || got.Idle || got.Job == nil || got.Job.Repo != 10 || got.Job.Run != 7 || got.Job.ID != 8 || got.Job.Attempt != 1 || got.Job.Profile != "standard" {
		t.Fatalf("assigned: %+v", got)
	}
	if err := r.Remove(t.Context(), 1, 10, name); !errors.Is(err, linuxhost.ErrBusy) || len(f.deleted) != 0 {
		t.Fatalf("remove while assigned: %v, deleted %v", err, f.deleted)
	}

	f.set((*fake).finish)
	r.Close()
	r = open(t, path, f)
	got = read(t, r)
	if got.Registered || got.Busy || !got.Idle || got.Job == nil || got.Job.ID != 8 {
		t.Fatalf("finished: %+v", got)
	}
	if err := r.Remove(t.Context(), 1, 10, name); err != nil || len(f.deleted) != 0 {
		t.Fatalf("remove after finishing: %v, deleted %v", err, f.deleted)
	}
}

func TestRemovesOnlyItsOwnIDAcrossPages(t *testing.T) {
	f, r, path := setup(t)
	f.set(func(f *fake) { f.runners, f.pageSize = []m{runnerJSON(5, "studio-zb-10", "shared")}, 1 })
	register(t, r)
	r.Close()
	r = open(t, path, f)
	if err := r.Remove(t.Context(), 1, 10, name); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.deleted, []string{"101"}) || len(f.runners) != 1 {
		t.Fatalf("deleted %v, left %v", f.deleted, f.runners)
	}
	// It removed an idle runner itself, so there is no job to search for.
	if got := read(t, r); got.Registered || !got.Idle || got.Job != nil || f.completedRead != 0 {
		t.Fatalf("after removal: %+v, %d history reads", got, f.completedRead)
	}
}

func TestUnprovenRegistrationIsNeitherIdleNorRemoved(t *testing.T) {
	for label, arrange := range map[string]func(t *testing.T, f *fake, r *Registrar){
		"never recorded": func(_ *testing.T, f *fake, _ *Registrar) {
			f.set(func(f *fake) { f.runners = []m{runnerJSON(5, name, "shared")} })
		},
		"lost answer": func(t *testing.T, f *fake, r *Registrar) {
			f.set(func(f *fake) { f.lost = true })
			if jit, err := r.Register(t.Context(), 1, 10, name, "standard"); err == nil || jit != nil {
				t.Fatal("a lost answer registered")
			}
			if _, err := r.Register(t.Context(), 1, 10, name, "standard"); err == nil || len(f.posted) != 1 {
				t.Fatalf("the unresolved name was registered again: %v", f.posted)
			}
		},
		"another ID under the name": func(t *testing.T, f *fake, r *Registrar) {
			register(t, r)
			f.set(func(f *fake) { f.runners = []m{runnerJSON(5, name, "shared")} })
		},
		"the ID under another name": func(t *testing.T, f *fake, r *Registrar) {
			register(t, r)
			f.set(func(f *fake) { f.runners = []m{runnerJSON(101, "other", "shared")} })
		},
		"two runners with the name": func(t *testing.T, f *fake, r *Registrar) {
			register(t, r)
			f.set(func(f *fake) { f.runners = append(f.runners, runnerJSON(5, strings.ToUpper(name), "shared")) })
		},
	} {
		t.Run(label, func(t *testing.T) {
			f, r, _ := setup(t)
			arrange(t, f, r)
			if got, err := r.Runner(t.Context(), 1, 10, name); err == nil {
				t.Fatalf("answered %+v", got)
			}
			if err := r.Remove(t.Context(), 1, 10, name); err == nil || len(f.deleted) != 0 {
				t.Fatalf("remove: %v, deleted %v", err, f.deleted)
			}
			// A job on the name still keeps the guest.
			f.set(func(f *fake) { f.assign(5, name) })
			got, err := r.Runner(t.Context(), 1, 10, name)
			if err != nil || !got.Busy || got.Idle || got.Online {
				t.Fatalf("with a job: %+v, %v", got, err)
			}
			if err := r.Remove(t.Context(), 1, 10, name); !errors.Is(err, linuxhost.ErrBusy) || len(f.deleted) != 0 {
				t.Fatalf("remove with a job: %v, deleted %v", err, f.deleted)
			}
		})
	}
}

func TestMissingEvidenceIsNeverIdle(t *testing.T) {
	queued := func(f *fake) {
		f.runs = []fakeRun{{id: 7, status: "in_progress", jobs: []m{{"id": 8, "run_attempt": 1, "status": "queued", "labels": []string{"shared"}}}}}
	}
	for label, change := range map[string]func(*fake){
		"repository unreadable": func(f *fake) { f.fail["GET /app"] = 404 },
		"repository replaced":   func(f *fake) { f.repo["id"] = 11 },
		"repository moved":      func(f *fake) { f.repo["owner"] = m{"id": 2} },
		"runners forbidden":     func(f *fake) { f.fail["GET /actions/runners"] = 403 },
		"runners failing":       func(f *fake) { f.fail["GET /actions/runners"] = 500 },
		"runners truncated": func(f *fake) {
			f.rewrite = func(path string, body m) {
				if path == "/actions/runners" {
					body["total_count"] = 2
				}
			}
		},
		"runners uncounted": func(f *fake) {
			f.rewrite = func(path string, body m) {
				if path == "/actions/runners" {
					delete(body, "total_count")
				}
			}
		},
		"runs failing": func(f *fake) { f.fail["GET /actions/runs"] = 500 },
		"jobs failing": func(f *fake) { queued(f); f.fail["GET /jobs"] = 500 },
		"jobs unlisted": func(f *fake) {
			queued(f)
			f.fail["GET /jobs"] = 404
		},
		"a running job names no runner": func(f *fake) {
			queued(f)
			f.runs[0].jobs[0]["status"] = "in_progress"
		},
		"a job from another attempt": func(f *fake) {
			queued(f)
			f.runs[0].jobs[0]["run_attempt"] = 2
		},
	} {
		t.Run(label, func(t *testing.T) {
			f, r, _ := setup(t)
			register(t, r)
			f.set(change)
			got, err := r.Runner(t.Context(), 1, 10, name)
			if err == nil && (got.Idle || got.Busy) {
				t.Fatalf("answered %+v", got)
			}
			if err := r.Remove(t.Context(), 1, 10, name); err == nil || len(f.deleted) != 0 {
				t.Fatalf("remove: %v, deleted %v", err, f.deleted)
			}
		})
	}
}

func TestJobRacingRemoval(t *testing.T) {
	f, r, _ := setup(t)
	register(t, r)
	f.set(func(f *fake) {
		f.onDelete = func() int {
			f.assign(101, name)
			f.runners[0]["busy"] = true
			return http.StatusUnprocessableEntity
		}
	})
	if err := r.Remove(t.Context(), 1, 10, name); !errors.Is(err, linuxhost.ErrBusy) {
		t.Fatalf("remove: %v", err)
	}
	// The runner's busy flag counts before any job record names it.
	f.set(func(f *fake) { f.runs, f.onDelete = nil, nil })
	if got := read(t, r); !got.Busy || got.Idle {
		t.Fatalf("busy runner: %+v", got)
	}
}

func TestRefusedRemovalIsNotSuccess(t *testing.T) {
	f, r, path := setup(t)
	register(t, r)
	for _, code := range []int{403, 404, 422, 500} {
		f.set(func(f *fake) { f.onDelete = func() int { return code } })
		if err := r.Remove(t.Context(), 1, 10, name); err == nil || errors.Is(err, linuxhost.ErrBusy) {
			t.Fatalf("status %d: %v", code, err)
		}
	}
	// GitHub removes the runner and the reply is lost. The next call finds it
	// gone, so its slot can empty, but the repository stays held.
	f.set(func(f *fake) { f.onDelete = func() int { f.runners = nil; return 502 } })
	if err := r.Remove(t.Context(), 1, 10, name); err == nil {
		t.Fatal("a lost reply was success")
	}
	if err := r.Remove(t.Context(), 1, 10, name); err != nil {
		t.Fatalf("remove of an absent runner: %v", err)
	}
	r.Close()
	if _, err := open(t, path, f).Scope(t.Context(), 1, 10); err == nil || !strings.Contains(err.Error(), "is held") {
		t.Fatalf("scope after a lost reply: %v", err)
	}
}

func TestFinishedJobSkipsHistoryBeforeRegistration(t *testing.T) {
	f, r, _ := setup(t)
	register(t, r)
	f.set(func(f *fake) {
		f.assign(101, name)
		f.finish()
		f.runs = append([]fakeRun{{id: 9, status: "completed", updated: time.Now().Add(-time.Hour)}}, f.runs...)
		f.fail["GET /runs/9/jobs"] = 500
	})
	if got := read(t, r); !got.Idle || got.Job == nil || got.Job.ID != 8 {
		t.Fatalf("%+v", got)
	}
}

func TestMissingFinishedJobsAreAnError(t *testing.T) {
	f, r, _ := setup(t)
	register(t, r)
	f.set(func(f *fake) { f.assign(101, name); f.finish(); f.fail["GET /jobs"] = 500 })
	if got, err := r.Runner(t.Context(), 1, 10, name); err == nil {
		t.Fatalf("answered %+v", got)
	}
}

// A run GitHub cannot list jobs for must not hold a finished runner's slot.
func TestUnlistedCompletedRunIsSkipped(t *testing.T) {
	f, r, _ := setup(t)
	register(t, r)
	f.set(func(f *fake) {
		f.assign(101, name)
		f.finish()
		f.runs = append([]fakeRun{{id: 9, status: "completed"}}, f.runs...)
		f.fail["GET /runs/9/jobs"] = 404
	})
	if got := read(t, r); !got.Idle || got.Job == nil || got.Job.ID != 8 {
		t.Fatalf("%+v", got)
	}
}

func TestLabelDrift(t *testing.T) {
	f, r, _ := setup(t)
	register(t, r)
	f.set(func(f *fake) { f.runners[0]["labels"] = append(f.runners[0]["labels"].([]m), m{"name": "gpu"}) })
	if got := read(t, r); !got.Registered || got.Online || got.Offline || !got.Idle {
		t.Fatalf("drifted: %+v", got)
	}
	// The ID still proves it is ours to remove.
	if err := r.Remove(t.Context(), 1, 10, name); err != nil || len(f.deleted) != 1 {
		t.Fatalf("remove: %v, %v", err, f.deleted)
	}
}

func TestRegisterRefusals(t *testing.T) {
	for label, tt := range map[string]struct {
		owner, repo   int64
		name, profile string
		change        func(*fake)
	}{
		"owner not enrolled":      {owner: 2},
		"repository not enrolled": {repo: 11},
		"another host's name":     {name: "casa-zb-1"},
		"not a runner name":       {name: "build-box"},
		"another profile":         {profile: "heavy"},
		"public":                  {change: func(f *fake) { f.repo["private"], f.repo["visibility"] = false, "public" }},
		"internal":                {change: func(f *fake) { f.repo["visibility"] = "internal" }},
		"archived":                {change: func(f *fake) { f.repo["archived"] = true }},
		"unreviewed workflow": {change: func(f *fake) {
			f.blob = "edited"
			f.runs = []fakeRun{{id: 7, status: "queued", jobs: []m{{"id": 8, "run_attempt": 1, "status": "queued", "labels": []string{"shared"}}}}}
		}},
		"unreadable queue": {change: func(f *fake) { f.fail["GET /actions/runs"] = 500 }},
	} {
		t.Run(label, func(t *testing.T) {
			f, r, _ := setup(t)
			if tt.change != nil {
				f.set(tt.change)
				if s, err := r.Scope(t.Context(), 1, 10); err == nil {
					t.Fatalf("scope %+v", s)
				}
			}
			jit, err := r.Register(t.Context(), or(tt.owner, 1), or(tt.repo, 10), or(tt.name, name), or(tt.profile, "standard"))
			if err == nil || jit != nil || len(f.posted) != 0 {
				t.Fatalf("registered: %v, posted %v", err, f.posted)
			}
		})
	}
}

func or[T comparable](v, fallback T) T {
	var zero T
	if v == zero {
		return fallback
	}
	return v
}

// A registration GitHub refused leaves nothing, so the host can free the slot.
func TestRefusedRegistrationReleases(t *testing.T) {
	f, r, _ := setup(t)
	f.set(func(f *fake) { f.fail["POST /generate-jitconfig"] = 422 })
	if _, err := r.Register(t.Context(), 1, 10, name, "standard"); err == nil {
		t.Fatal("registered")
	}
	if got := read(t, r); got.Registered || got.Busy || !got.Idle {
		t.Fatalf("%+v", got)
	}
}

func TestBadAnswerWithholdsTheConfiguration(t *testing.T) {
	made := func(labels, config string) string {
		return fmt.Sprintf(`{"runner":{"id":101,"name":%q,"labels":[%s]},"encoded_jit_config":%s}`, name, labels, config)
	}
	labels := `{"name":"self-hosted"},{"name":"linux"},{"name":"shared"}`
	for label, tt := range map[string]struct {
		answer  string
		removed bool // the ID was learned, so the runner can be removed
	}{
		"cut off":        {answer: `{"encoded_jit_config":"` + secret},
		"not a string":   {answer: made(labels, `{"`+secret+`":1}`)},
		"not identified": {answer: `{"encoded_jit_config":"` + secret + `"}`},
		"no labels":      {answer: made("", `"`+secret+`"`), removed: true},
		"no config":      {answer: made(labels, `""`), removed: true},
	} {
		t.Run(label, func(t *testing.T) {
			f, r, path := setup(t)
			f.set(func(f *fake) { f.answer = tt.answer })
			jit, err := r.Register(t.Context(), 1, 10, name, "standard")
			if err == nil || jit != nil || strings.Contains(err.Error(), secret) {
				t.Fatalf("register: %q, %v", jit, err)
			}
			if raw, _ := os.ReadFile(path); strings.Contains(string(raw), secret) {
				t.Fatal("the record holds the configuration")
			}
			err = r.Remove(t.Context(), 1, 10, name)
			if (err == nil) != tt.removed || (len(f.deleted) == 1) != tt.removed {
				t.Fatalf("remove: %v, deleted %v", err, f.deleted)
			}
		})
	}
}

// No configuration is handed out unless the runner's ID is on disk, whether the
// record fails before GitHub is asked or after it answered.
func TestUnwritableRecordHandsOutNothing(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	for label, posted := range map[string]int{"before the request": 0, "after the answer": 1} {
		t.Run(label, func(t *testing.T) {
			f, r, path := setup(t)
			dir := filepath.Dir(path)
			defer os.Chmod(dir, 0o700)
			lock := func() {
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Error(err)
				}
			}
			if posted == 0 {
				lock()
			} else {
				f.rewrite = func(path string, _ m) {
					if strings.HasSuffix(path, "/generate-jitconfig") {
						lock()
					}
				}
			}
			if jit, err := r.Register(t.Context(), 1, 10, name, "standard"); err == nil || jit != nil || len(f.posted) != posted {
				t.Fatalf("registered: %v, %d requests", err, len(f.posted))
			}
			// Without a saved ID the runner GitHub made is not removed.
			if err := r.Remove(t.Context(), 1, 10, name); posted == 1 && err == nil || len(f.deleted) != 0 {
				t.Fatalf("remove: %v, deleted %v", err, f.deleted)
			}
		})
	}
}

func TestOwnersStaySeparateUnderConcurrency(t *testing.T) {
	acme, other := newFake(t, "acme", 1, 10), newFake(t, "other", 2, 20)
	r := open(t, newRecord(t), acme, other)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			owner, repo, runner := int64(1), int64(10), fmt.Sprintf("studio-zb-%d", i)
			if i%2 == 1 {
				owner, repo = 2, 20
			}
			if _, err := r.Scope(t.Context(), owner, repo); err != nil {
				t.Error(err)
			}
			if _, err := r.Register(t.Context(), owner, repo, runner, "standard"); err != nil {
				t.Error(err)
			}
			if got, err := r.Runner(t.Context(), owner, repo, runner); err != nil || !got.Idle {
				t.Error(got, err)
			}
		})
	}
	wg.Wait()
	// Another owner's repository cannot claim a recorded name.
	if _, err := r.Runner(t.Context(), 2, 20, "studio-zb-0"); err == nil {
		t.Fatal("answered across owners")
	}
	if err := r.Remove(t.Context(), 2, 20, "studio-zb-0"); err == nil || len(other.deleted) != 0 {
		t.Fatalf("removed across owners: %v", other.deleted)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.Scope(ctx, 1, 10); err == nil {
		t.Fatal("a cancelled call answered")
	}
}

func TestRecordStaysBounded(t *testing.T) {
	_, r, _ := setup(t)
	at := time.Now()
	for i := range maxRecords {
		r.state.Runners[fmt.Sprintf("studio-zb-%d", i)] = record{Owner: 1, Repo: 10, At: at.Add(time.Duration(i))}
	}
	next := record{Owner: 1, Repo: 10, At: at}
	if err := r.put("studio-zb-900", next); err == nil {
		t.Fatal("forgot a registration not seen to be gone")
	}
	for _, i := range []int{4, 3} {
		rec := r.state.Runners[fmt.Sprintf("studio-zb-%d", i)]
		rec.Gone = true
		r.state.Runners[fmt.Sprintf("studio-zb-%d", i)] = rec
	}
	if err := r.put("studio-zb-900", next); err != nil {
		t.Fatal(err)
	}
	_, three := r.state.Runners["studio-zb-3"]
	_, four := r.state.Runners["studio-zb-4"]
	if three || !four || len(r.state.Runners) != maxRecords {
		t.Fatal("did not forget exactly the oldest gone name")
	}
}

// A renamed repository answers with a redirect. Following it would send a write
// to a path nobody enrolled, or turn a DELETE into a GET that looks done.
func TestRedirectsFailClosed(t *testing.T) {
	codes := []int{http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect}
	for _, code := range codes {
		t.Run(fmt.Sprintf("register %d", code), func(t *testing.T) {
			f, r, _ := setup(t)
			f.set(func(f *fake) { f.redirect = map[string]int{"POST /generate-jitconfig": code} })
			again := func() {
				t.Helper()
				if jit, err := r.Register(t.Context(), 1, 10, name, "standard"); err == nil || jit != nil {
					t.Fatalf("registered: %v", err)
				}
			}
			again()
			again()
			// Even after GitHub is seen to list nothing, the name is not sent twice.
			read(t, r)
			again()
			if f.redirected != 1 || f.moved != 0 {
				t.Fatalf("%d posts, %d at the target", f.redirected, f.moved)
			}
			if err := r.Remove(t.Context(), 1, 10, name); err != nil || len(f.deleted) != 0 {
				t.Fatalf("remove: %v, deleted %v", err, f.deleted)
			}
		})
		t.Run(fmt.Sprintf("remove %d", code), func(t *testing.T) {
			f, r, path := setup(t)
			register(t, r)
			f.set(func(f *fake) { f.redirect = map[string]int{"DELETE /actions/runners/101": code} })
			for range 2 {
				if err := r.Remove(t.Context(), 1, 10, name); err == nil || errors.Is(err, linuxhost.ErrBusy) {
					t.Fatalf("remove: %v", err)
				}
			}
			if raw, _ := os.ReadFile(path); f.moved != 0 || len(f.deleted) != 0 || !strings.Contains(string(raw), `"Removed":false`) {
				t.Fatalf("%d at the target, deleted %v, record %s", f.moved, f.deleted, raw)
			}
		})
		for _, read := range []string{"GET /app", "GET /actions/runners", "GET /actions/runs", "GET /jobs", "GET /ci.yml"} {
			t.Run(fmt.Sprintf("%s %d", read, code), func(t *testing.T) {
				f, r, _ := setup(t)
				register(t, r)
				f.set(func(f *fake) {
					f.runs = []fakeRun{{id: 7, status: "queued", jobs: []m{{"id": 8, "run_attempt": 1, "status": "queued", "labels": []string{"shared"}}}}}
				})
				if _, err := r.Scope(t.Context(), 1, 10); err != nil {
					t.Fatal(err)
				}
				f.set(func(f *fake) { f.redirect = map[string]int{read: code} })
				_, scopeErr := r.Scope(t.Context(), 1, 10)
				_, runnerErr := r.Runner(t.Context(), 1, 10, name)
				removeErr := r.Remove(t.Context(), 1, 10, name)
				// Only one of trust and runner state reads each of these two.
				switch read {
				case "GET /actions/runners":
					scopeErr = cmpErr(scopeErr)
				case "GET /ci.yml":
					runnerErr, removeErr = cmpErr(runnerErr), cmpErr(removeErr)
				}
				if scopeErr == nil || runnerErr == nil || removeErr == nil {
					t.Fatalf("scope %v, runner %v, remove %v", scopeErr, runnerErr, removeErr)
				}
				if f.redirected == 0 || f.moved != 0 || read != "GET /ci.yml" && len(f.deleted) != 0 {
					t.Fatalf("%d redirects, %d followed, deleted %v", f.redirected, f.moved, f.deleted)
				}
			})
		}
	}
}

// cmpErr stands in for an error from a call that does not make the read.
func cmpErr(error) error { return errors.New("not read") }

func TestOpenLeavesTheCallersClientAlone(t *testing.T) {
	f := newFake(t, "acme", 1, 10)
	source := f.source()
	gh := source.Collector.GH
	transport := gh.HTTP
	r, err := Open(Config{Host: "studio", Owners: []demand.Source{source}}, newRecord(t))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if source.Collector.GH != gh || gh.HTTP != transport || transport.CheckRedirect != nil {
		t.Fatal("the caller's client changed")
	}
	f.set(func(f *fake) { f.redirect = map[string]int{"GET /app": http.StatusMovedPermanently} })
	var out m
	if err := gh.Get("/repos/acme/app", &out); err != nil || f.moved != 1 {
		t.Fatalf("the caller's client no longer follows redirects: %v", err)
	}
}

func TestOpenRejectsSharedOrBroadScopes(t *testing.T) {
	acme, other := newFake(t, "acme", 1, 10), newFake(t, "other", 2, 20)
	for label, change := range map[string]func(c *Config){
		"host":            func(c *Config) { c.Host = "Studio box" },
		"no owners":       func(c *Config) { c.Owners = nil },
		"shared client":   func(c *Config) { c.Owners[1].Collector.GH = c.Owners[0].Collector.GH },
		"same owner":      func(c *Config) { c.Owners[1].Scope.OwnerID = 1 },
		"shared repo":     func(c *Config) { c.Owners[1].Scope.Repos[0].ID = 10 },
		"foreign repo":    func(c *Config) { c.Owners[1].Scope.Repos[0].Name = "acme/app" },
		"default label":   func(c *Config) { c.Owners[0].Scope.Label = "Linux" },
		"infrastructure":  func(c *Config) { c.Owners[0].Scope.Label = "infra" },
		"no profile":      func(c *Config) { c.Owners[0].Profile = "" },
		"no repositories": func(c *Config) { c.Owners[0].Scope.Repos, c.Owners[1].Scope.Repos = nil, nil },
	} {
		t.Run(label, func(t *testing.T) {
			cfg := Config{Host: "studio", Owners: []demand.Source{acme.source(), other.source()}}
			change(&cfg)
			if r, err := Open(cfg, newRecord(t)); err == nil {
				r.Close()
				t.Fatal("opened")
			}
		})
	}
}
