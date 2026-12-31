package registration

import (
	"fmt"
	"strings"
	"testing"

	"github.com/morhaf-ko/zerobill/internal/demand"
)

const other = "studio-zb-2"

// work is a running job of another run than any the registrar was asked for.
func (f *fake) work(labels ...string) {
	f.runs = []fakeRun{{id: 70, status: "in_progress", jobs: []m{{"id": 80, "run_attempt": 1, "status": "in_progress",
		"labels": labels, "runner_id": int64(101), "runner_name": name}}}}
}

// refused reports that the repository gets no runner because of work on name.
func refused(t *testing.T, f *fake, r *Registrar, want string) {
	t.Helper()
	posted := len(f.posted)
	if s, err := r.Scope(t.Context(), 1, 10); err == nil || !strings.Contains(err.Error(), "held") || !strings.Contains(err.Error(), want) {
		t.Fatalf("scope %+v, %v, want held for %q", s, err, want)
	}
	if jit, err := r.Register(t.Context(), 1, 10, other, "standard"); err == nil || jit != nil || len(f.posted) != posted {
		t.Fatalf("registered past held work: %v", err)
	}
}

func allowed(t *testing.T, r *Registrar) {
	t.Helper()
	if _, err := r.Scope(t.Context(), 1, 10); err != nil {
		t.Fatal(err)
	}
}

// The queue was reviewed when the runner was made. A job from an edited workflow
// reaches it before the next check.
func TestUnreviewedJobAssignedBetweenPolls(t *testing.T) {
	for label, finishUnseen := range map[string]bool{"seen running": false, "finished unseen": true} {
		t.Run(label, func(t *testing.T) {
			f, r, path := setup(t)
			allowed(t, r)
			register(t, r)
			f.set(func(f *fake) { f.blob = "edited"; f.work("shared") })
			if !finishUnseen {
				// The accepted job is reported and kept as any other.
				got := read(t, r)
				if !got.Busy || got.Idle || got.Job == nil || got.Job.Run != 70 || got.Job.ID != 80 {
					t.Fatalf("assigned: %+v", got)
				}
				refused(t, f, r, "reviewed revisions")
				if err := r.Remove(t.Context(), 1, 10, name); err == nil || len(f.deleted) != 0 {
					t.Fatalf("remove while assigned: %v, deleted %v", err, f.deleted)
				}
			}
			f.set((*fake).finish)
			got := read(t, r)
			if got.Registered || got.Busy || !got.Idle || got.Job == nil || got.Job.ID != 80 {
				t.Fatalf("finished: %+v", got)
			}
			if err := r.Remove(t.Context(), 1, 10, name); err != nil || len(f.deleted) != 0 {
				t.Fatalf("remove after finishing: %v, deleted %v", err, f.deleted)
			}
			// Neither a restart nor a deleted run clears it.
			r.Close()
			r = open(t, path, f)
			f.set(func(f *fake) { f.runs = nil })
			refused(t, f, r, "reviewed revisions")

			// The operator reviews that revision.
			r.Close()
			source := f.source()
			source.Scope.Repos[0].Workflows[ci] = []string{"reviewed", "edited"}
			r, err := Open(Config{Host: "studio", Owners: []demand.Source{source}}, path)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			allowed(t, r)
		})
	}
}

func TestAnotherReviewedJobIsNotHeld(t *testing.T) {
	f, r, _ := setup(t)
	register(t, r)
	// Not the job demand asked for, and it does not name the shared label.
	f.set(func(f *fake) { f.work("self-hosted", "Linux") })
	if got := read(t, r); !got.Busy || got.Job == nil || got.Job.ID != 80 {
		t.Fatalf("assigned: %+v", got)
	}
	allowed(t, r)
	f.set((*fake).finish)
	if got := read(t, r); !got.Idle || got.Job == nil {
		t.Fatalf("finished: %+v", got)
	}
	// Once checked, a job GitHub no longer shows raises no new doubt.
	f.set(func(f *fake) { f.runs = nil })
	read(t, r)
	allowed(t, r)
	if _, err := r.Register(t.Context(), 1, 10, other, "standard"); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableEvidenceHoldsUntilItIsRead(t *testing.T) {
	f, r, _ := setup(t)
	register(t, r)
	f.set(func(f *fake) { f.work("shared"); f.fail["GET /ci.yml"] = 403 })
	if got := read(t, r); !got.Busy || got.Job == nil {
		t.Fatalf("assigned: %+v", got)
	}
	refused(t, f, r, "cannot be read")
	f.set((*fake).finish)
	if got := read(t, r); !got.Idle || got.Job == nil {
		t.Fatalf("finished: %+v", got)
	}
	// The queue is empty and the run is gone, and the job is still checked.
	f.set(func(f *fake) { f.runs = nil })
	refused(t, f, r, "cannot be read")
	f.set(func(f *fake) { delete(f.fail, "GET /ci.yml") })
	allowed(t, r)
}

func TestAssignedJobChecks(t *testing.T) {
	for want, change := range map[string]func(*fake){
		"labels a shared listener has": func(f *fake) { f.work("shared", "gpu") },
		"not private":                  func(f *fake) { f.work("shared"); f.repo["private"] = false },
		"only one of":                  func(f *fake) { f.work("shared"); f.runs[0].jobs[0]["runner_id"] = 5 },
		"busy and no job":              func(f *fake) { f.runners[0]["busy"] = true },
		"fork": func(f *fake) {
			f.work("shared")
			f.rewrite = func(path string, body m) {
				if runs, ok := body["workflow_runs"].([]m); ok {
					for _, run := range runs {
						run["head_repository"] = m{"id": 99}
					}
				}
			}
		},
	} {
		t.Run(want, func(t *testing.T) {
			f, r, _ := setup(t)
			register(t, r)
			f.set(change)
			read(t, r)
			if _, err := r.Scope(t.Context(), 1, 10); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("scope: %v", err)
			}
		})
	}
}

// GitHub can show a runner busy before any job names it.
func TestBusyWithoutAJobClearsOnceTheJobIsChecked(t *testing.T) {
	f, r, _ := setup(t)
	register(t, r)
	f.set(func(f *fake) { f.runners[0]["busy"] = true })
	read(t, r)
	refused(t, f, r, "busy and no job")
	f.set(func(f *fake) { f.work("shared") })
	read(t, r)
	allowed(t, r)
}

// GitHub's lists are not one snapshot. A runner that is listed again and idle
// ran nothing.
func TestListedIdleRunnerClearsADoubtWithoutAJob(t *testing.T) {
	for label, lag := range map[string]func(*fake){
		"busy flag":           func(f *fake) { f.runners[0]["busy"] = true },
		"missing from a list": func(f *fake) { f.runners = nil },
	} {
		t.Run(label, func(t *testing.T) {
			f, r, _ := setup(t)
			register(t, r)
			listed := []m{runnerJSON(101, name, "shared")}
			f.set(lag)
			read(t, r)
			if _, err := r.Scope(t.Context(), 1, 10); err == nil {
				t.Fatal("not held")
			}
			f.set(func(f *fake) { f.runners = listed })
			read(t, r)
			allowed(t, r)
		})
	}
}

// A runner that left by itself with no job to show for it may have run anything.
func TestUnexplainedDepartureHoldsAndIsNotForgotten(t *testing.T) {
	f, r, path := setup(t)
	register(t, r)
	f.set(func(f *fake) { f.runners = nil })
	if got := read(t, r); got.Registered || got.Busy || !got.Idle {
		t.Fatalf("gone: %+v", got)
	}
	refused(t, f, r, "no job it ran")
	r.Close()
	elsewhere := newFake(t, "other", 2, 20)
	r = open(t, path, f, elsewhere)
	refused(t, f, r, "no job it ran")
	// Another repository is not held, and cannot take the name and its record.
	if _, err := r.Scope(t.Context(), 2, 20); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Register(t.Context(), 2, 20, name, "standard"); err == nil || len(elsewhere.posted) != 0 {
		t.Fatal("reused the name")
	}
	for i := range maxRecords - 1 {
		r.state.Runners[fmt.Sprintf("studio-zb-%d", i+100)] = record{Owner: 1, Repo: 10}
	}
	if err := r.put(other, record{Owner: 1, Repo: 10}); err == nil || r.state.Runners[name].Doubt == "" {
		t.Fatalf("forgot held work: %v", err)
	}
}
