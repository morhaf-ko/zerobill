package demand

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/dispatch"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const workflow = ".github/workflows/ci.yml"

// repo answers GitHub's REST reads for one private repository with one run.
type repo struct {
	name        string
	id, ownerID int64
	attempt     int
	jobs        []map[string]any
	blob        string
	down        bool
}

type hub struct {
	t     *testing.T
	repos map[string]*repo
}

func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			h.t.Error(err)
		}
	}
	if r.URL.Path == "/orgs/acme/repos" {
		var all []map[string]any
		for _, name := range slices.Sorted(maps.Keys(h.repos)) {
			if strings.HasPrefix(name, "acme/") {
				all = append(all, map[string]any{"full_name": name, "private": true, "owner": map[string]any{"login": "acme"}})
			}
		}
		reply(all)
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/repos/"), "/", 3)
	p := h.repos[parts[0]+"/"+parts[1]]
	switch {
	case p == nil:
		h.t.Errorf("unexpected request %s", r.URL)
		http.NotFound(w, r)
	case p.down:
		w.WriteHeader(500)
	case len(parts) == 2:
		reply(map[string]any{"id": p.id, "full_name": p.name, "private": true, "visibility": "private", "owner": map[string]any{"id": p.ownerID}})
	case parts[2] == "contents/"+workflow:
		reply(map[string]any{"sha": p.blob})
	case parts[2] == "actions/runs":
		runs := []map[string]any{}
		if status := r.URL.Query().Get("status"); (status == "" || status == "queued") && len(p.jobs) > 0 {
			runs = append(runs, map[string]any{"id": p.id, "run_attempt": p.attempt, "status": "queued", "event": "push",
				"path": workflow, "head_sha": "abc", "head_repository": map[string]any{"id": p.id}})
		}
		reply(map[string]any{"total_count": len(runs), "workflow_runs": runs})
	default:
		reply(map[string]any{"total_count": len(p.jobs), "jobs": p.jobs})
	}
}

func (p *repo) queue(label string, ids ...int64) {
	for _, id := range ids {
		p.jobs = append(p.jobs, map[string]any{"id": id, "run_attempt": p.attempt, "status": "queued", "labels": []string{label},
			"created_at": time.Unix(900_000+id, 0).UTC().Format(time.RFC3339)})
	}
}

// fakeHost keeps synthetic guests in memory under a real supervisor.
type fakeHost struct {
	obs     supervisor.Observation
	guests  map[string]bool
	started []supervisor.Guest
}

func (f *fakeHost) Observe(context.Context) (supervisor.Observation, error) {
	o := f.obs
	for _, name := range slices.Sorted(maps.Keys(f.guests)) {
		o.Guests = append(o.Guests, supervisor.GuestState{Name: name, Ready: true})
	}
	return o, nil
}
func (*fakeHost) Verify(context.Context, int64, int64) error { return nil }
func (f *fakeHost) Start(_ context.Context, g supervisor.Guest) error {
	f.guests[g.Name], f.started = true, append(f.started, g)
	return nil
}
func (*fakeHost) Withdraw(context.Context, string) (bool, error) { return false, nil }
func (f *fakeHost) Destroy(_ context.Context, name string) error {
	delete(f.guests, name)
	return nil
}

type world struct {
	t           *testing.T
	now         time.Time
	app, tool   *repo // one enrolled repository for each owner
	infra       *repo // fallback-only, never enrolled
	sources     []Source
	dispatcher  *dispatch.Dispatcher
	supervisors map[string]*supervisor.Supervisor
	hosts       map[string]*fakeHost
}

func (w *world) Status(_ context.Context, host string) (supervisor.Status, error) {
	st, err := w.supervisors[host].Status()
	st.Now = w.now // as control's agent stamps it
	return st, err
}

func (w *world) Send(_ context.Context, host string, raw, sig []byte) error {
	return w.supervisors[host].Accept(w.now, raw, sig)
}

func key(b byte) ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = b
	return ed25519.NewKeyFromSeed(seed)
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, now: time.Unix(1_000_000, 0),
		app:         &repo{name: "acme/app", id: 10, ownerID: 1, attempt: 1, blob: "reviewed"},
		tool:        &repo{name: "solo/tool", id: 20, ownerID: 2, attempt: 1, blob: "reviewed"},
		infra:       &repo{name: "acme/infra", id: 30, ownerID: 1, attempt: 1},
		supervisors: map[string]*supervisor.Supervisor{}, hosts: map[string]*fakeHost{},
	}
	srv := httptest.NewServer(&hub{t: t, repos: map[string]*repo{w.app.name: w.app, w.tool.name: w.tool, w.infra.name: w.infra}})
	t.Cleanup(srv.Close)
	for _, p := range []*repo{w.app, w.tool} {
		owner, _, _ := strings.Cut(p.name, "/")
		gh := github.New("token-" + strconv.FormatInt(p.ownerID, 10))
		gh.BaseURL = srv.URL
		scope := collect.QueueScope{OwnerID: p.ownerID, Label: "shared", Repos: []collect.TrustedRepo{
			{ID: p.id, Name: p.name, Workflows: map[string][]string{workflow: {"reviewed"}}},
		}}
		if owner == "acme" {
			scope.InfraLabel = "casa"
		}
		w.sources = append(w.sources, Source{Profile: "linux", Scope: scope,
			Collector: &collect.Collector{GH: gh, Owner: owner, Org: owner == "acme"}})
	}

	dir := t.TempDir()
	owners := map[int64]supervisor.Owner{
		1: {Key: key(1).Public().(ed25519.PublicKey), Repos: []int64{10}},
		2: {Key: key(2).Public().(ed25519.PublicKey), Repos: []int64{20}},
	}
	for _, name := range []string{dispatch.Studio, dispatch.Casa} {
		c := supervisor.Config{
			Host: name, Owners: owners, Launcher: key(9).Public().(ed25519.PublicKey),
			Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}},
			Linux:    3, OSMarginMiB: 2048, ServiceLimit: 100 * time.Millisecond, ServiceRecover: 50 * time.Millisecond,
		}
		if name == dispatch.Casa {
			c.Profiles = map[string]supervisor.Profile{"linux": {RAMMiB: 2304, CPUs: 1, OverheadMiB: 256}}
			c.Linux, c.SharedMiB = 2, 5120
		}
		path := filepath.Join(dir, name+".json")
		if err := supervisor.Init(path); err != nil {
			t.Fatal(err)
		}
		w.hosts[name] = &fakeHost{guests: map[string]bool{}, obs: supervisor.Observation{
			Boot: name + "-boot", AvailableMiB: 1 << 16, CPUs: 16, ServiceLatency: time.Millisecond, Complete: true,
		}}
		s, err := supervisor.Open(c, path, w.hosts[name])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		w.supervisors[name] = s
	}
	path := filepath.Join(dir, "dispatch.json")
	if err := dispatch.Init(path); err != nil {
		t.Fatal(err)
	}
	d, err := dispatch.Open(dispatch.Config{Writer: "controller", Needs: map[string]int{"linux": 2048}, Owners: map[int64]dispatch.Owner{
		1: {Key: key(1), Repos: []int64{10}, Infrastructure: true},
		2: {Key: key(2), Repos: []int64{20}},
	}}, path, w)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	w.dispatcher = d
	w.hostTick() // first samples
	return w
}

func (w *world) hostTick() {
	w.t.Helper()
	w.now = w.now.Add(5 * time.Second)
	for name, s := range w.supervisors {
		f := w.hosts[name]
		f.obs.At, f.obs.Watchdog = w.now, w.now
		if _, err := s.Tick(context.Background(), w.now); err != nil {
			w.t.Fatal(err)
		}
	}
}

// steps polls every owner from GitHub, dispatches and ticks both hosts.
func (w *world) steps(n int) {
	w.t.Helper()
	for range n {
		demand := map[int64]dispatch.Demand{}
		for _, s := range w.sources {
			if d, _, err := s.Read(context.Background()); err == nil {
				demand[s.Scope.OwnerID] = d
			}
		}
		if _, err := w.dispatcher.Tick(context.Background(), w.now, demand); err != nil {
			w.t.Fatal(err)
		}
		w.hostTick()
	}
}

func (w *world) guests(studio, casa int) {
	w.t.Helper()
	if s, c := len(w.hosts[dispatch.Studio].guests), len(w.hosts[dispatch.Casa].guests); s != studio || c != casa {
		w.t.Fatalf("%d studio and %d casa guests, want %d and %d", s, c, studio, casa)
	}
}

func (w *world) started() (jobs []supervisor.Job) {
	for _, name := range []string{dispatch.Studio, dispatch.Casa} {
		for _, g := range w.hosts[name].started {
			jobs = append(jobs, g.Want)
		}
	}
	return jobs
}

func TestAQueuedAttemptWakesOneGuestFromZero(t *testing.T) {
	w := newWorld(t)
	w.steps(3)
	w.guests(0, 0)

	w.app.queue("shared", 100)
	w.steps(6)
	w.guests(1, 0)
	want := []supervisor.Job{{Repo: 10, Run: 10, ID: 100, Attempt: 1, Profile: "linux"}}
	if got := w.started(); !slices.Equal(got, want) {
		t.Fatal(got)
	}

	// Cancelled: the unused listener keeps its idle grace, then the host returns
	// to zero.
	w.app.jobs = nil
	w.steps(3)
	w.guests(1, 0)
	w.steps(20)
	w.guests(0, 0)
	if got := w.started(); len(got) != 1 {
		t.Fatal(got)
	}
}

func TestARerunReplacesTheSupersededAttempt(t *testing.T) {
	w := newWorld(t)
	w.app.queue("shared", 100)
	w.steps(3)
	w.app.attempt, w.app.jobs = 2, nil
	w.app.queue("shared", 101)
	w.steps(20)
	w.guests(1, 0)
	got := w.started()
	if len(got) != 2 || got[1] != (supervisor.Job{Repo: 10, Run: 10, ID: 101, Attempt: 2, Profile: "linux"}) {
		t.Fatal(got)
	}
}

func TestUnverifiedWorkflowStartsNothing(t *testing.T) {
	w := newWorld(t)
	w.app.blob = "edited"
	w.app.queue("shared", 100)
	w.steps(6)
	w.guests(0, 0)
	if _, q, err := w.sources[0].Read(context.Background()); err != nil || q.Withheld[10] == "" {
		t.Fatal(q, err)
	}
}

func TestALaterWithheldPollWithdrawsTheListenerAndResumes(t *testing.T) {
	for name, tt := range map[string]struct{ spoil, restore func(*repo) }{
		"a sibling without labels": {
			func(p *repo) {
				p.jobs = append(p.jobs, map[string]any{"id": 101, "run_attempt": 1, "status": "queued"})
			},
			func(p *repo) { p.jobs = p.jobs[:1] },
		},
		"an edited workflow": {
			func(p *repo) { p.blob = "edited" },
			func(p *repo) { p.blob = "reviewed" },
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.app.queue("shared", 100)
			w.steps(3)
			w.guests(1, 0)

			tt.spoil(w.app)
			w.steps(1)
			w.guests(0, 0)
			w.steps(5)
			w.guests(0, 0)

			tt.restore(w.app)
			w.steps(4)
			w.guests(1, 0)
			job := supervisor.Job{Repo: 10, Run: 10, ID: 100, Attempt: 1, Profile: "linux"}
			if got := w.started(); !slices.Equal(got, []supervisor.Job{job, job}) {
				t.Fatal(got)
			}
		})
	}
}

func TestOneFailedOwnerDoesNotStallTheOther(t *testing.T) {
	w := newWorld(t)
	w.app.queue("shared", 100)
	w.tool.queue("shared", 200)
	w.tool.down = true
	w.steps(6)
	w.guests(1, 0)
	if got := w.started(); got[0].Repo != 10 {
		t.Fatal(got)
	}
}

func TestAnUnreadableInfrastructureOwnerKeepsCasaShut(t *testing.T) {
	w := newWorld(t)
	w.tool.queue("shared", 200, 201, 202, 203, 204)
	w.app.down, w.infra.down = true, true
	w.steps(10)
	w.guests(3, 0)
}

func TestInfrastructureCountReservesCasa(t *testing.T) {
	for name, tt := range map[string]struct {
		arrange func(*repo)
		casa    int
	}{
		"idle": {func(*repo) {}, 2},
		"one queued and one running": {func(p *repo) {
			p.queue("casa", 1, 2)
			p.jobs[1]["status"], p.jobs[1]["runner_id"] = "in_progress", 5
		}, 0},
		// A paused pool gets no new jobs: they wait on the reserved label and
		// hold no slot. One queued before the pause still does.
		"paused": {func(p *repo) {
			p.queue("zerobill-wait", 1, 2)
			p.queue("casa", 3)
		}, 1},
		"unreadable": {func(p *repo) { p.down = true }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			tt.arrange(w.infra)
			w.tool.queue("shared", 200, 201, 202, 203, 204)
			w.steps(10)
			w.guests(3, tt.casa)
		})
	}
}

// An owner that counts nothing must not look like a count of zero, or naming it
// as the infrastructure owner by mistake would open Casa.
func TestAnOwnerWithoutAnInfrastructureLabelReportsUnknown(t *testing.T) {
	w := newWorld(t)
	if d, _, err := w.sources[1].Read(context.Background()); err != nil || d.Infrastructure != -1 {
		t.Fatal(d, err)
	}
}

func TestReadStopsAtTheDeadline(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if d, _, err := w.sources[0].Read(ctx); err == nil || len(d.Jobs) != 0 {
		t.Fatal(d, err)
	}
}
