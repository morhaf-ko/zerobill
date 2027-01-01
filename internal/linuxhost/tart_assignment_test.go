//go:build darwin && arm64 && tarttrial

package linuxhost_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/demand"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/registration"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	githubPoll   = 10 * time.Second // between reads of one question
	githubVerify = 30 * time.Second // how long an eligibility check stands
)

// trialGitHub is the one real job of the assignment trial: it is verified queued,
// registered for once and followed until GitHub shows it passed and the runner
// gone. It sends no removal.
type trialGitHub struct {
	log               func(...any)
	client            *github.Client
	source            demand.Source
	registrar         *registration.Registrar
	repo              collect.TrustedRepo
	ownerID           int64
	want              supervisor.Job
	workflow, headSHA string
	host, runner      string // the runner is the host prefix and the guest name
	record            string // the registrar's record file

	registered, online    bool
	job                   *supervisor.Job // as GitHub put it on the runner
	polled, settledAt     time.Time
	verifiedAt            time.Time
	unsettled, ineligible error
}

type githubJob struct {
	ID         int64  `json:"id"`
	RunID      int64  `json:"run_id"`
	Attempt    int    `json:"run_attempt"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	RunnerID   int64  `json:"runner_id"`
	RunnerName string `json:"runner_name"`
}

func TestStdinToken(t *testing.T) {
	emptyR, emptyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	emptyW.Close()
	if _, err := stdinToken(emptyR); err == nil {
		t.Fatal("an empty pipe passed")
	}
	emptyR.Close()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("trial-token\n")); err != nil {
		t.Fatal(err)
	}
	w.Close()
	got, err := stdinToken(r)
	r.Close()
	if err != nil || got != "trial-token" {
		t.Fatalf("pipe token: %q %v", got, err)
	}

	file, err := os.CreateTemp(t.TempDir(), "token")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := stdinToken(file); err == nil {
		t.Fatal("a regular file passed")
	}
}

// stdinToken takes the token from a pipe or socket only, so it is in no
// argument, environment or file. No error holds any of it.
func stdinToken(in *os.File) (string, error) {
	info, err := in.Stat()
	if err != nil || info.Mode()&(os.ModeNamedPipe|os.ModeSocket) == 0 {
		return "", errors.New("pipe the token to the test binary on standard input")
	}
	raw, err := io.ReadAll(io.LimitReader(in, 4097))
	token := strings.TrimSuffix(string(raw), "\n")
	if err != nil || token == "" || len(raw) > 4096 || strings.ContainsFunc(token, func(c rune) bool { return c <= ' ' || c > '~' }) {
		return "", errors.New("standard input must hold the token alone, on one line")
	}
	return token, nil
}

// newTrialGitHub reads the settings that name the job. record is new for each
// registration: an existing one refuses the run.
func newTrialGitHub(t *testing.T, token, record, jobPrefix string) *trialGitHub {
	t.Helper()
	setting := func(name string) string {
		switch name {
		case "LABEL", "HEAD_SHA", "RUN_ID", "JOB_ID", "WORKFLOW_SHA":
			name = jobPrefix + name
		}
		v := os.Getenv("ZEROBILL_TART_TRIAL_" + name)
		if v == "" {
			t.Fatalf("set ZEROBILL_TART_TRIAL_%s", name)
		}
		return v
	}
	number := func(name string) int64 {
		n, err := strconv.ParseInt(setting(name), 10, 64)
		if err != nil || n <= 0 {
			t.Fatalf("ZEROBILL_TART_TRIAL_%s must be a positive number", name)
		}
		return n
	}
	name, label, host := setting("REPO"), setting("LABEL"), setting("HOST")
	owner, _, found := strings.Cut(name, "/")
	if !found || !regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`).MatchString(name) {
		t.Fatal("ZEROBILL_TART_TRIAL_REPO must be owner/name")
	}
	g := &trialGitHub{log: t.Log, ownerID: number("OWNER_ID"), workflow: setting("WORKFLOW"), headSHA: setting("HEAD_SHA"),
		want: supervisor.Job{Repo: number("REPO_ID"), Run: number("RUN_ID"), ID: number("JOB_ID"), Attempt: 1, Profile: "linux"}}
	g.repo = collect.TrustedRepo{ID: g.want.Repo, Name: name, Workflows: map[string][]string{g.workflow: {setting("WORKFLOW_SHA")}}}
	g.client = github.New(token).WithoutRedirects()
	g.client.EnableConditionalReads()
	g.client.EnableBackoff()
	g.source = demand.Source{Collector: &collect.Collector{GH: g.client, Owner: owner}, Profile: g.want.Profile,
		Scope: collect.QueueScope{OwnerID: g.ownerID, Label: label, Repos: []collect.TrustedRepo{g.repo}}}
	if err := registration.Init(record); err != nil {
		t.Fatalf("this Tart home already had a registration trial: %v", err)
	}
	// A record with nothing registered holds no evidence.
	t.Cleanup(func() {
		if !g.registered {
			os.Remove(record)
		}
	})
	registrar, err := registration.Open(registration.Config{Host: host, Owners: []demand.Source{g.source}}, record)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registrar.Close() })
	g.registrar, g.host, g.record = registrar, host, record
	return g
}

func (g *trialGitHub) get(ctx context.Context, path string, out any) error {
	return g.client.WithContext(ctx).ConditionalGet("/repos/"+g.repo.Name+path, out)
}

// expect requires the expected job to be queued, alone, in its reviewed push run,
// in a repository that has no runner.
func (g *trialGitHub) expect(ctx context.Context) error {
	d, q, err := g.source.Read(ctx)
	if err != nil {
		return err
	}
	if len(q.Withheld) != 0 || len(d.Jobs) != 1 || d.Jobs[0].Key(g.ownerID) != g.want.Key(g.ownerID) || d.Jobs[0].Profile != g.want.Profile {
		return fmt.Errorf("the verified queue is not exactly the expected job: %d jobs, withheld %v", len(d.Jobs), q.Withheld)
	}
	var run struct {
		Event          string `json:"event"`
		Path           string `json:"path"`
		HeadSHA        string `json:"head_sha"`
		Attempt        int    `json:"run_attempt"`
		HeadRepository struct {
			ID int64 `json:"id"`
		} `json:"head_repository"`
	}
	var jobs struct {
		Total int         `json:"total_count"`
		Jobs  []githubJob `json:"jobs"`
	}
	var runners struct {
		Total *int `json:"total_count"`
	}
	path := fmt.Sprintf("/actions/runs/%d", g.want.Run)
	if err := errors.Join(g.get(ctx, path, &run), g.get(ctx, path+"/jobs?filter=latest&per_page=100", &jobs),
		g.get(ctx, "/actions/runners", &runners)); err != nil {
		return err
	}
	switch {
	case run.Event != "push" || run.Path != g.workflow || run.HeadSHA != g.headSHA || run.Attempt != g.want.Attempt || run.HeadRepository.ID != g.want.Repo:
		return errors.New("the run is not the expected first attempt of a push of that workflow and commit")
	case jobs.Total != 1 || len(jobs.Jobs) != 1 || jobs.Jobs[0].ID != g.want.ID || jobs.Jobs[0].Status != "queued" || jobs.Jobs[0].RunnerID != 0:
		return errors.New("the run does not hold the expected job alone and queued")
	case runners.Total == nil || *runners.Total != 0:
		return errors.New("the repository already has a runner")
	}
	return nil
}

// register makes the trial's one just-in-time runner, after expect. It is never
// asked for twice, also after an error.
func (g *trialGitHub) register(ctx context.Context, guest string) ([]byte, error) {
	if g.registered {
		return nil, errors.New("one registration per trial")
	}
	if err := g.expect(ctx); err != nil {
		return nil, err
	}
	g.registered, g.runner = true, g.host+"-"+guest
	return g.registrar.Register(ctx, g.ownerID, g.want.Repo, g.runner, g.want.Profile)
}

// running requires GitHub to show, right now, the expected job in progress on the
// runner it made for this trial. It asks once. Registrar.Runner also names a job
// that has finished, so its answer alone does not bracket a drain.
func (g *trialGitHub) running(ctx context.Context) error {
	raw, err := os.ReadFile(g.record)
	if err != nil {
		return err
	}
	var record struct {
		Runners map[string]struct{ Runner int64 }
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return err
	}
	id := record.Runners[g.runner].Runner
	var job githubJob
	if err := g.get(ctx, fmt.Sprintf("/actions/jobs/%d", g.want.ID), &job); err != nil {
		return err
	}
	if id <= 0 || job.ID != g.want.ID || job.RunID != g.want.Run || job.Attempt != g.want.Attempt ||
		job.Status != "in_progress" || job.RunnerID != id || job.RunnerName != g.runner {
		return fmt.Errorf("the job is not in progress on runner %d: %+v", id, job)
	}
	return nil
}

// poll follows the runner. A failed read leaves what was known; only another job
// is an error.
func (g *trialGitHub) poll(ctx context.Context) error {
	if time.Since(g.polled) < githubPoll {
		return nil
	}
	g.polled = time.Now()
	seen, err := g.registrar.Runner(ctx, g.ownerID, g.want.Repo, g.runner)
	switch {
	case err != nil:
		g.log(err)
	case seen.Job != nil && *seen.Job != g.want:
		return fmt.Errorf("GitHub gave the runner job %s, not the expected one", seen.Job.Key(g.ownerID))
	default:
		g.online = g.online || seen.Online
		if seen.Job != nil {
			g.job = seen.Job
		}
	}
	return nil
}

// settled requires GitHub to show that the expected job passed on this runner,
// the runner gone and no unverified work on it. It waits, as ErrPending, only for
// what GitHub may still be catching up on.
func (g *trialGitHub) settled(ctx context.Context) error {
	if time.Since(g.settledAt) < githubPoll {
		return g.unsettled
	}
	g.settledAt = time.Now()
	g.unsettled = func() error {
		var job githubJob
		if err := g.get(ctx, fmt.Sprintf("/actions/jobs/%d", g.want.ID), &job); err != nil {
			return fmt.Errorf("%w: %w", supervisor.ErrPending, err)
		}
		switch {
		case job.Status != "completed":
			return fmt.Errorf("%w: GitHub shows the job %s", supervisor.ErrPending, job.Status)
		case job.ID != g.want.ID || job.RunID != g.want.Run || job.Attempt != g.want.Attempt || job.Conclusion != "success" || job.RunnerName != g.runner:
			return fmt.Errorf("the job did not pass on this runner: %+v", job)
		}
		seen, err := g.registrar.Runner(ctx, g.ownerID, g.want.Repo, g.runner)
		if err == nil && (seen.Registered || seen.Busy) {
			err = errors.New("GitHub still lists the runner")
		}
		if err == nil {
			_, err = g.registrar.Scope(ctx, g.ownerID, g.want.Repo)
		}
		if err != nil {
			return fmt.Errorf("%w: %w", supervisor.ErrPending, err)
		}
		return nil
	}()
	return g.unsettled
}

func (g *trialGitHub) verify(ctx context.Context, owner, repo int64) error {
	if owner != g.ownerID || repo != g.want.Repo {
		return errors.New("not the trial repository")
	}
	if time.Since(g.verifiedAt) >= githubVerify {
		g.verifiedAt = time.Now()
		_, g.ineligible = g.registrar.Scope(ctx, owner, repo)
	}
	return g.ineligible
}

// TestTartAssignment gives the supervised slot one real job of a dedicated
// private repository, drains while it runs and ends resumed and empty. It
// registers a runner on GitHub, once. See docs/testing.md.
func TestTartAssignment(t *testing.T) {
	if os.Getenv("ZEROBILL_TART_TRIAL") != "assignment" {
		t.Skip("set ZEROBILL_TART_TRIAL=assignment")
	}
	token, err := stdinToken(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	slot, before := openSlot(t)
	g := newTrialGitHub(t, token, filepath.Join(slot.home, "zerobill-registration.json"), "")
	var second *trialGitHub
	if os.Getenv("ZEROBILL_TART_TRIAL_SECOND_JOB_ID") != "" {
		second = newTrialGitHub(t, token, filepath.Join(slot.home, "zerobill-registration-second.json"), "SECOND_")
		if second.want.ID == g.want.ID || second.source.Scope.Label == g.source.Scope.Label {
			t.Fatal("the second job must use a distinct ID and trial label")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	if err := g.expect(ctx); err != nil {
		t.Fatal(err)
	}
	if second != nil {
		if err := second.expect(ctx); err != nil {
			t.Fatalf("second job must be queued before the trial: %v", err)
		}
	}
	slot.github, slot.marker = g, fmt.Sprintf("passed %d %d %s\n", g.want.Run, g.want.Attempt, g.headSHA)
	r := newTrial(t, slot, g.ownerID, g.want.Repo)
	start := time.Now()
	r.until(ctx, "first sample", func(supervisor.Report) bool { return true })
	r.until(ctx, "booted guest", func(supervisor.Report) bool { return slot.vm != nil && slot.vm.ready }, g.want)
	name := startTrialAssignment(t, ctx, r, g)
	// The drain must fall while the job runs, so GitHub is asked on both sides.
	if err := g.running(ctx); err != nil {
		t.Fatalf("not draining: %v", err)
	}
	r.drain(false)
	if err := g.running(ctx); err != nil {
		t.Fatalf("the drain is held but was not shown to fall while the job ran: %v", err)
	}
	if slot.vm.reaped() {
		t.Fatal("the guest stopped before the drain")
	}
	if r.s.Released(time.Now(), "ai") {
		t.Fatal("a receipt while the job runs")
	}
	var waiting []supervisor.Job
	if second != nil {
		waiting = append(waiting, second.want)
	}
	r.until(ctx, "release receipt", func(report supervisor.Report) bool {
		if report.Started != "" {
			t.Fatalf("guest %s started under a drain", report.Started)
		}
		released := r.s.Released(time.Now(), "ai")
		if released && slot.vm != nil {
			t.Fatalf("a receipt while clone %s is kept", slot.vm.name)
		}
		return released
	}, waiting...)
	releasedMemory, err := readMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("available memory at the drain receipt: %d MiB (%d before the trial)", releasedMemory.AvailableMiB, before.AvailableMiB)
	if _, err := preflight(ctx); err != nil {
		t.Fatalf("not resuming, the drain stays held: %v", err)
	}
	d, q, err := g.source.Read(ctx)
	if err != nil || len(d.Jobs) != 0 || len(q.Withheld) != 0 {
		t.Fatalf("the queue is not empty: %d jobs, withheld %v, %v", len(d.Jobs), q.Withheld, err)
	}
	if second != nil {
		if err := second.expect(ctx); err != nil {
			t.Fatalf("second job did not stay queued through drain: %v", err)
		}
		slot.github = second
		slot.marker = fmt.Sprintf("passed %d %d %s\n", second.want.Run, second.want.Attempt, second.headSHA)
		r.drain(true)
		r.until(ctx, "second guest after resume", func(supervisor.Report) bool { return slot.vm != nil && slot.vm.ready }, second.want)
		startTrialAssignment(t, ctx, r, second)
		r.until(ctx, "second job finished and guest removed", func(supervisor.Report) bool {
			return slot.vm == nil && slot.inventory() && !second.settledAt.IsZero() && second.unsettled == nil
		})
		if err := slot.identify(ctx, false); err != nil {
			t.Fatal(err)
		}
		t.Logf("both jobs passed; drain released the first guest and the resumed slot is empty")
		return
	}
	r.drain(true)
	r.until(ctx, "open and empty slot", func(report supervisor.Report) bool {
		r.offer() // real demand, now none, for the next Tick
		status := r.status()
		if report.Started != "" {
			t.Fatalf("guest %s started without demand", report.Started)
		}
		return report.Reason == "no demand" && status.Closed == "" && len(status.Guests) == 0 && status.Strays == 0 && !status.Unverified && slot.inventory()
	})
	if err := slot.identify(ctx, false); err != nil {
		t.Fatal(err)
	}
	after, err := readMemory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("job %d passed, %s gone, %s deleted and slot resumed empty after %s; %d MiB available, %d before the trial",
		g.want.ID, g.runner, name, time.Since(start).Round(time.Second), after.AvailableMiB, before.AvailableMiB)
}

func startTrialAssignment(t *testing.T, ctx context.Context, r *trial, g *trialGitHub) string {
	t.Helper()
	slot := r.slot
	key := g.want.Key(g.ownerID)
	name := slot.vm.name
	t.Logf("clone %s ready, registering %s-%s; inspect both on failure", name, g.host, slot.vm.guest.Name)
	if err := slot.verified(ctx); err != nil {
		t.Fatal(err)
	}
	config, err := g.register(ctx, slot.vm.guest.Name)
	if err == nil {
		err = slot.verified(ctx)
	}
	if err == nil {
		err = slot.give(ctx, config)
	}
	clear(config)
	if err != nil {
		t.Fatal(err)
	}
	r.until(ctx, "assigned job", func(supervisor.Report) bool {
		guests := r.status().Guests
		return len(guests) == 1 && guests[0].Running == key
	}, g.want)
	return name
}
