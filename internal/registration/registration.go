// Package registration is the GitHub-backed linuxhost.Authority. It registers
// one-job runners scoped to a single repository, with each owner's own client.
//
// Only the host agent's driver, hostagent.OpenGuests, opens it, and only for a
// host config that sets start_guests. Its answers are only as
// good as GitHub's run, job and runner lists, which are not one snapshot: the
// host still has to exclude a listener before trusting Idle.
//
// A runner is ours only if the ID GitHub returned for our request is in the
// local record under the same name, owner and repository. The ID is written
// before the configuration is handed out. Anything else under one of our names
// is left alone. No request follows a redirect: a renamed repository fails
// closed.
//
// GitHub may give a listener another job than the one it was started for, also
// one that queued after the last check. The job it did give is checked when it is
// first seen. That is after the fact: nothing here stops it, and Runner answers
// as before. While the job, or what a runner did, is not shown to be reviewed,
// Scope and Register refuse the repository and a warning is logged.
//
// Remove uses GitHub's REST DELETE, which forces the removal. An owner opted
// into Config.Withdrawal never gets one: see Withdraw.
package registration

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/demand"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	// runnerGroup is the Default group, the only one a repository runner joins.
	runnerGroup  = 1
	maxRecords   = 256
	stateVersion = 1
)

var (
	hostName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	// GitHub gives these to self-hosted runners. A listener with any label
	// beyond them and the shared one could take work nobody verified.
	defaultLabels = []string{"self-hosted", "linux", "x64", "arm64"}
)

// Config comes from a local file the operator owns.
type Config struct {
	// Host is the linuxhost.Config.Host, which prefixes every runner name.
	Host string
	// Owners are read as demand reads them: enrollment, shared label and the one
	// profile. Each Collector needs its own owner's client. Open works on a
	// private copy of it and changes nothing on the caller's. The credential
	// needs Metadata, Actions and Contents read and Administration write.
	Owners []demand.Source
	// Withdrawal opts owners, by ID, into removal through the scale set SDK,
	// with the token for each. Nil, the default, keeps it off. The token needs
	// Administration write.
	Withdrawal map[int64]string
	// Web replaces https://github.com for that SDK. Only tests set it.
	Web string
}

// record is one registration name. It never holds the configuration.
type record struct {
	Owner, Repo int64
	At          time.Time
	// Runner is the ID GitHub returned. Zero means no configuration was handed
	// out for this name, so nothing of ours can listen under it.
	Runner  int64
	Removed bool // this registrar deleted it
	Gone    bool // GitHub listed no runner of this name, so it may be forgotten
	// Withdrawn means the SDK removal answered 204.
	Withdrawn bool `json:",omitempty"`
	// Seen is the job GitHub put on the runner, with what it takes to check it
	// again.
	Seen *collect.RunnerJob `json:",omitempty"`
	// Doubt says why work on the runner is not shown to be reviewed. While it is
	// set, the repository gets no runner and this record is not forgotten.
	Doubt string `json:",omitempty"`
}

type state struct {
	Version int
	Runners map[string]record
}

type owner struct {
	source demand.Source
	repos  map[int64]collect.TrustedRepo
	turn   chan struct{} // one caller at a time uses the client
}

// Registrar is safe for concurrent use.
type Registrar struct {
	names  *regexp.Regexp
	owners map[int64]*owner
	now    func() time.Time
	tokens map[int64]string // owners opted into SDK withdrawal
	web    string           // where the SDK finds GitHub

	mu    sync.Mutex // guards the record file
	path  string
	lock  *os.File
	state state
}

var _ linuxhost.Authority = (*Registrar)(nil)

// Init writes an empty record and refuses to replace one.
func Init(path string) error {
	raw, err := json.Marshal(state{Version: stateVersion})
	if err != nil {
		return err
	}
	return atomicfile.Create(path, raw)
}

// Open takes over an initialized record.
func Open(cfg Config, path string) (*Registrar, error) {
	if !hostName.MatchString(cfg.Host) || len(cfg.Owners) == 0 {
		return nil, errors.New("registration: host name and owners required")
	}
	r := &Registrar{names: regexp.MustCompile("^" + cfg.Host + "-zb-[0-9]+$"), owners: map[int64]*owner{}, path: path, now: time.Now,
		tokens: maps.Clone(cfg.Withdrawal), web: cmp.Or(cfg.Web, "https://github.com")}
	clients, ids := map[*github.Client]bool{}, map[int64]bool{}
	for _, s := range cfg.Owners {
		c, scope := s.Collector, s.Scope
		switch {
		case c == nil || c.GH == nil || c.Owner == "" || s.Profile == "":
			return nil, errors.New("registration: every owner needs a collector, client, login and profile")
		case scope.OwnerID <= 0 || r.owners[scope.OwnerID] != nil || clients[c.GH]:
			return nil, errors.New("registration: every owner needs its own ID and client")
		case scope.Label == "" || strings.EqualFold(scope.Label, scope.InfraLabel) || hasFold(defaultLabels, scope.Label):
			return nil, errors.New("registration: the shared label must differ from the infrastructure and default labels")
		}
		private := *c
		private.GH = c.GH.WithoutRedirects()
		private.GH.EnableConditionalReads()
		private.GH.EnableBackoff()
		s.Collector = &private
		o := &owner{source: s, repos: map[int64]collect.TrustedRepo{}, turn: make(chan struct{}, 1)}
		for _, t := range scope.Repos {
			if t.ID <= 0 || ids[t.ID] || !github.InOwnerScope(c.Owner, t.Name) {
				return nil, errors.New("registration: repository without an ID, repeated or outside its owner")
			}
			ids[t.ID], o.repos[t.ID] = true, t
		}
		r.owners[scope.OwnerID], clients[c.GH] = o, true
	}
	if len(ids) == 0 {
		return nil, errors.New("registration: no repository is enrolled")
	}
	for id, token := range r.tokens {
		if r.owners[id] == nil || token == "" {
			return nil, fmt.Errorf("registration: withdrawal needs an enrolled owner and a token, owner %d", id)
		}
	}
	lock, err := atomicfile.Lock(path)
	if err != nil {
		return nil, err
	}
	if err := r.load(); err != nil {
		lock.Close()
		return nil, err
	}
	r.lock = lock
	return r, nil
}

// Close releases the record. It removes no runner.
func (r *Registrar) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lock == nil {
		return os.ErrClosed
	}
	lock := r.lock
	r.lock = nil
	return lock.Close()
}

func (r *Registrar) load() error {
	raw, err := os.ReadFile(r.path)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&r.state); err != nil {
		return fmt.Errorf("registration: record %s: %w", r.path, err)
	}
	if r.state.Version != stateVersion {
		return fmt.Errorf("registration: record %s: unsupported version %d", r.path, r.state.Version)
	}
	if r.state.Runners == nil {
		r.state.Runners = map[string]record{}
	}
	return nil
}

// lookup returns the record of name, zero if there is none.
func (r *Registrar) lookup(name string) (record, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lock == nil {
		return record{}, os.ErrClosed
	}
	return r.state.Runners[name], nil
}

// put durably records name, or changes nothing. To stay bounded it forgets the
// oldest name GitHub no longer lists.
func (r *Registrar) put(name string, rec record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lock == nil {
		return os.ErrClosed
	}
	before, had := r.state.Runners[name]
	var oldest string
	var dropped record
	if !had && len(r.state.Runners) >= maxRecords {
		for n, old := range r.state.Runners {
			if old.Gone && old.Doubt == "" && (oldest == "" || old.At.Before(dropped.At)) {
				oldest, dropped = n, old
			}
		}
		if oldest == "" {
			return errors.New("registration: the record is full of registrations not seen to be gone")
		}
		delete(r.state.Runners, oldest)
	}
	r.state.Runners[name] = rec
	raw, err := json.Marshal(r.state)
	if err == nil {
		err = atomicfile.Write(r.path, raw)
	}
	if err != nil {
		if had {
			r.state.Runners[name] = before
		} else {
			delete(r.state.Runners, name)
		}
		if oldest != "" {
			r.state.Runners[oldest] = dropped
		}
	}
	return err
}

// session is one caller's turn with an owner's client.
type session struct {
	*collect.Collector
	ownerID int64
	source  demand.Source
	repo    collect.TrustedRepo
	done    func()
}

func (r *Registrar) session(ctx context.Context, ownerID, repoID int64) (session, error) {
	o := r.owners[ownerID]
	if o == nil {
		return session{}, fmt.Errorf("registration: owner %d is not enrolled", ownerID)
	}
	t, ok := o.repos[repoID]
	if !ok {
		return session{}, fmt.Errorf("registration: repository %d is not enrolled by owner %d", repoID, ownerID)
	}
	select {
	case o.turn <- struct{}{}:
	case <-ctx.Done():
		return session{}, ctx.Err()
	}
	c := *o.source.Collector
	c.GH = c.GH.WithContext(ctx)
	return session{Collector: &c, ownerID: ownerID, source: o.source, repo: t, done: func() { <-o.turn }}, nil
}

// verify says why a job is not shown to be reviewed work, empty when it is.
func (s session) verify(j collect.RunnerJob) string {
	why, err := s.VerifyAssigned(s.ownerID, s.source.Scope.Label, s.repo, j.Work)
	if err != nil {
		return "the evidence for its job cannot be read"
	}
	return why
}

// review returns rec with what GitHub now shows of the runner's work. ours are
// the jobs that name its ID or its name. unexplained says why there should be a
// job when none is shown.
func (s session) review(name string, rec record, ours []collect.RunnerJob, unexplained string) record {
	if rec.Seen != nil && rec.Doubt != "" {
		if rec.Doubt = s.verify(*rec.Seen); rec.Doubt != "" {
			return rec
		}
	}
	for _, j := range ours {
		if j.RunnerID != rec.Runner || !strings.EqualFold(j.RunnerName, name) {
			rec.Seen, rec.Doubt = nil, "a job names only one of the runner's ID and name"
			return rec
		}
		if rec.Seen != nil && rec.Seen.JobID == j.JobID && rec.Seen.Attempt == j.Attempt {
			continue
		}
		if rec.Seen, rec.Doubt = &j, s.verify(j); rec.Doubt != "" {
			return rec
		}
	}
	if rec.Seen == nil && len(ours) == 0 && unexplained != "" {
		rec.Doubt = unexplained
	}
	return rec
}

// held refuses a repository while work on one of its runners is in doubt. A job
// on record is checked again, without reading the queue.
func (r *Registrar) held(s session) error {
	r.mu.Lock()
	doubted := maps.Clone(r.state.Runners)
	r.mu.Unlock()
	maps.DeleteFunc(doubted, func(_ string, rec record) bool { return rec.Repo != s.repo.ID || rec.Doubt == "" })
	for _, name := range slices.Sorted(maps.Keys(doubted)) {
		rec := doubted[name]
		if rec.Seen != nil {
			rec.Doubt = s.verify(*rec.Seen)
		}
		if rec.Doubt != "" {
			return fmt.Errorf("registration: repository %d is held, work on %s is not verified: %s", s.repo.ID, name, rec.Doubt)
		}
		if err := r.put(name, rec); err != nil {
			return err
		}
	}
	return nil
}

// trusted refuses a held repository and then applies the verified queue's checks
// to it: it is still the reviewed one and private, and every queued job a
// listener there could take runs a reviewed workflow.
func (r *Registrar) trusted(s session) error {
	if err := r.held(s); err != nil {
		return err
	}
	q, err := s.VerifiedQueue(collect.QueueScope{OwnerID: s.ownerID, Label: s.source.Scope.Label, Repos: []collect.TrustedRepo{s.repo}})
	if err != nil {
		return fmt.Errorf("registration: %w", err)
	}
	if reason := q.Withheld[s.repo.ID]; reason != "" {
		return fmt.Errorf("registration: repository %d withheld: %s", s.repo.ID, reason)
	}
	return nil
}

// Scope answers only for a repository that passes every check. Anything else is
// an error that says why.
func (r *Registrar) Scope(ctx context.Context, ownerID, repoID int64) (linuxhost.Scope, error) {
	s, err := r.session(ctx, ownerID, repoID)
	if err != nil {
		return linuxhost.Scope{}, err
	}
	defer s.done()
	at := r.now()
	if err := r.trusted(s); err != nil {
		return linuxhost.Scope{}, err
	}
	return linuxhost.Scope{Owner: ownerID, Private: true, Trusted: true, CheckedAt: at}, nil
}

type runner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Busy   bool   `json:"busy"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func hasFold(labels []string, label string) bool {
	return slices.ContainsFunc(labels, func(l string) bool { return strings.EqualFold(l, label) })
}

// eligible reports that the runner has the registered labels and no label that
// could give it other work.
func eligible(x runner, shared string) bool {
	var names []string
	for _, l := range x.Labels {
		if !strings.EqualFold(l.Name, shared) && !hasFold(defaultLabels, l.Name) {
			return false
		}
		names = append(names, l.Name)
	}
	return hasFold(names, shared) && hasFold(names, "self-hosted") && hasFold(names, "linux")
}

// Register creates one just-in-time runner scoped to the repository. The caller
// owns the returned configuration; nothing here keeps it. A name GitHub never
// identified a runner for is not sent twice.
func (r *Registrar) Register(ctx context.Context, ownerID, repoID int64, name, profile string) ([]byte, error) {
	if !r.names.MatchString(name) {
		return nil, fmt.Errorf("registration: %q is not one of this host's runner names", name)
	}
	s, err := r.session(ctx, ownerID, repoID)
	if err != nil {
		return nil, err
	}
	defer s.done()
	if profile != s.source.Profile {
		return nil, fmt.Errorf("registration: profile %q is not enrolled on the shared label", profile)
	}
	if err := r.trusted(s); err != nil {
		return nil, err
	}
	rec, err := r.lookup(name)
	if err != nil {
		return nil, err
	}
	// A runner that was identified and then left may give its name back, as
	// guest numbers restart with a new supervisor ledger.
	if !rec.At.IsZero() && !(rec.Gone && rec.Runner > 0 && rec.Doubt == "") {
		return nil, fmt.Errorf("registration: %s is already registered or unresolved", name)
	}
	rec = record{Owner: ownerID, Repo: repoID, At: r.now()}
	if err := r.put(name, rec); err != nil {
		return nil, err
	}
	var created struct {
		Runner runner `json:"runner"`
		Config string `json:"encoded_jit_config"`
	}
	body := map[string]any{"name": name, "runner_group_id": runnerGroup,
		"labels": []string{"self-hosted", "linux", s.source.Scope.Label}}
	if err := s.GH.Post("/repos/"+s.repo.Name+"/actions/runners/generate-jitconfig", body, &created); err != nil {
		return nil, fmt.Errorf("registration: register %s: %w", name, err)
	}
	if created.Runner.ID <= 0 || created.Runner.Name != name {
		return nil, fmt.Errorf("registration: GitHub did not identify the runner it made for %s", name)
	}
	rec.Runner = created.Runner.ID
	if err := r.put(name, rec); err != nil {
		return nil, err
	}
	if !eligible(created.Runner, s.source.Scope.Label) || created.Config == "" {
		return nil, fmt.Errorf("registration: %s was made without its labels or configuration", name)
	}
	return []byte(created.Config), nil
}

// identity reports an error unless the enrolled path still is that repository of
// that owner. Visibility is left to trusted: a repository made public still has
// runners to remove.
func (s session) identity() error {
	var repo struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
		Owner    struct {
			ID int64 `json:"id"`
		} `json:"owner"`
	}
	if err := s.GH.ConditionalGet("/repos/"+s.repo.Name, &repo); err != nil {
		return fmt.Errorf("registration: repository %d: %w", s.repo.ID, err)
	}
	if repo.ID != s.repo.ID || repo.Owner.ID != s.ownerID || !strings.EqualFold(repo.FullName, s.repo.Name) {
		return fmt.Errorf("registration: repository %d was renamed, replaced or transferred", s.repo.ID)
	}
	return nil
}

// listed returns the repository's runners that have the name or the ID. It reads
// every page and fails unless they add up to GitHub's count.
func (s session) listed(name string, id int64) ([]runner, error) {
	var found []runner
	total, seen := -1, map[int64]bool{}
	err := s.GH.ConditionalPaginate("/repos/"+s.repo.Name+"/actions/runners?per_page=100", func(body []byte) error {
		var page struct {
			Total   *int     `json:"total_count"`
			Runners []runner `json:"runners"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		if page.Total == nil || total >= 0 && *page.Total != total {
			return errors.New("the runner list is uncounted or changed while it was read")
		}
		total = *page.Total
		for _, x := range page.Runners {
			if x.ID <= 0 || x.Name == "" || seen[x.ID] {
				return errors.New("the runner list has an unidentified or repeated runner")
			}
			seen[x.ID] = true
			if x.ID == id || strings.EqualFold(x.Name, name) {
				found = append(found, x)
			}
		}
		return nil
	})
	if err == nil && len(seen) != total {
		err = errors.New("the runner list is truncated")
	}
	if err != nil {
		return nil, fmt.Errorf("registration: runners of repository %d: %w", s.repo.ID, err)
	}
	return found, nil
}

// observe reads one registration and returns its record. A listed runner that
// cannot be proved ours and shows no job is an error, so whenever the answer is
// registered and idle, the record's ID is that runner's.
func (r *Registrar) observe(s session, name string) (linuxhost.Runner, record, error) {
	none := linuxhost.Runner{}
	out := linuxhost.Runner{CheckedAt: r.now()}
	rec, err := r.lookup(name)
	if err != nil {
		return none, rec, err
	}
	known := !rec.At.IsZero()
	if known && (rec.Owner != s.ownerID || rec.Repo != s.repo.ID) {
		return none, rec, fmt.Errorf("registration: %s is recorded for another repository", name)
	}
	if err := s.identity(); err != nil {
		return none, rec, err
	}
	// Runners are read before jobs: one that is gone can get no further job.
	listed, err := s.listed(name, rec.Runner)
	if err != nil {
		return none, rec, err
	}
	jobs, gap, err := s.RunnerJobs(s.repo.Name)
	if err != nil {
		return none, rec, fmt.Errorf("registration: jobs of repository %d: %w", s.repo.ID, err)
	}

	proven := len(listed) == 1 && rec.Runner > 0 && listed[0].ID == rec.Runner && listed[0].Name == name
	out.Registered = len(listed) > 0
	for _, x := range listed {
		out.Busy = out.Busy || x.Busy
	}
	var job *collect.RunnerJob
	var ours []collect.RunnerJob
	for _, j := range jobs {
		byID := rec.Runner > 0 && j.RunnerID == rec.Runner
		byName := strings.EqualFold(j.RunnerName, name)
		// Either match keeps the guest; only both name its job.
		out.Busy = out.Busy || (byID || byName) && !j.Done
		if byID && byName || (byID || byName) && !j.Done {
			ours = append(ours, j)
		}
		if byID && byName && (job == nil || !j.Done) {
			job = &j
		}
	}
	if out.Registered && !proven && !out.Busy {
		return none, rec, fmt.Errorf("registration: cannot prove that the runner GitHub lists as %s is this registration", name)
	}
	out.Online = proven && listed[0].Status == "online" && eligible(listed[0], s.source.Scope.Label)
	out.Offline = proven && listed[0].Status == "offline"
	out.Idle = !out.Busy && gap == ""

	// A one-job runner that left by itself may have finished its job already.
	if job == nil && !out.Registered && !out.Busy && rec.Runner > 0 && !rec.Removed {
		if job, err = s.FinishedJob(s.repo.Name, rec.Runner, name, rec.At); err != nil {
			return none, rec, fmt.Errorf("registration: finished jobs of repository %d: %w", s.repo.ID, err)
		}
		if job != nil {
			ours = append(ours, *job)
		}
	}
	if job != nil {
		out.Job = &supervisor.Job{Repo: s.repo.ID, Run: job.RunID, ID: job.JobID, Attempt: job.Attempt, Profile: s.source.Profile}
	}
	next := rec
	// A one-job runner still listed under its ID and idle has run nothing, so a
	// doubt raised without a job was GitHub lagging behind.
	if proven && out.Idle && len(ours) == 0 && rec.Seen == nil {
		next.Doubt = ""
	}
	// Without an ID no configuration was handed out, so no work is ours.
	if rec.Runner > 0 {
		var unexplained string
		switch {
		case out.Busy:
			unexplained = "GitHub shows the runner busy and no job of its own"
		case !out.Registered && !rec.Removed:
			// A job can delete its own run, so this is not taken for no job.
			unexplained = "the runner left and GitHub shows no job it ran"
		}
		next = s.review(name, next, ours, unexplained)
	}
	if next.Doubt != "" && next.Doubt != rec.Doubt {
		var run, id int64
		if next.Seen != nil {
			run, id = next.Seen.RunID, next.Seen.JobID
		}
		slog.Warn("registration: unverified work on a runner, its repository gets no new one",
			"runner", name, "repository", s.repo.ID, "run", run, "job", id, "reason", next.Doubt)
	}
	next.Gone = next.Gone || known && !out.Registered
	if next.Gone != rec.Gone || next.Doubt != rec.Doubt || next.Seen != rec.Seen {
		if err := r.put(name, next); err != nil {
			return none, rec, err
		}
	}
	return out, next, nil
}

// Runner reports GitHub's view of one registration name.
func (r *Registrar) Runner(ctx context.Context, ownerID, repoID int64, name string) (linuxhost.Runner, error) {
	if !r.names.MatchString(name) {
		return linuxhost.Runner{}, fmt.Errorf("registration: %q is not one of this host's runner names", name)
	}
	s, err := r.session(ctx, ownerID, repoID)
	if err != nil {
		return linuxhost.Runner{}, err
	}
	defer s.done()
	out, _, err := r.observe(s, name)
	return out, err
}

// Remove deletes the runner this registrar made under name, by its ID, after a
// read that shows it has no job. A name GitHub no longer lists is already done.
// For an owner opted into SDK withdrawal it is Withdraw.
func (r *Registrar) Remove(ctx context.Context, ownerID, repoID int64, name string) error {
	if !r.names.MatchString(name) {
		return fmt.Errorf("registration: %q is not one of this host's runner names", name)
	}
	if r.tokens[ownerID] != "" {
		return r.Withdraw(ctx, ownerID, repoID, name)
	}
	s, err := r.session(ctx, ownerID, repoID)
	if err != nil {
		return err
	}
	defer s.done()
	seen, rec, err := r.observe(s, name)
	switch {
	case err != nil:
		return err
	case seen.Busy:
		return linuxhost.ErrBusy
	case !seen.Idle:
		return fmt.Errorf("registration: GitHub cannot show that %s has no job", name)
	case !seen.Registered:
		return nil
	}
	if err := s.GH.Send(http.MethodDelete, fmt.Sprintf("/repos/%s/actions/runners/%d", s.repo.Name, rec.Runner), nil); err != nil {
		// A job may have arrived since the read. The answer alone cannot say so.
		if again, _, readErr := r.observe(s, name); readErr == nil && again.Busy {
			return linuxhost.ErrBusy
		}
		return fmt.Errorf("registration: remove %s: %w", name, err)
	}
	rec.Removed, rec.Gone = true, true
	return r.put(name, rec)
}
