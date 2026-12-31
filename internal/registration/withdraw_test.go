package registration

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/morhaf-ko/zerobill/internal/demand"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
)

var adminToken = "eyJhbGciOiJIUzI1NiJ9." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4102444800}`)) + ".c2ln"

type answer struct {
	status int
	body   string
}

func exception(status int, name string) answer {
	return answer{status, `{"typeName":"` + name + `","message":"fixture"}`}
}

// actions plays the two GitHub services the pinned SDK calls for one repository,
// over the runners of a fake. Its fields are guarded by the fake's lock.
type actions struct {
	f     *fake
	srv   *httptest.Server
	calls []string          // token, connect, lookup, remove or moved
	reply map[string]answer // replaces the answer of one step
	lost  bool              // the removal happens and its answer does not arrive
	after func()            // runs with a removal
}

func newActions(t *testing.T, f *fake) *actions {
	a := &actions{f: f, reply: map[string]answer{}}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		const agents = "/tenant/_apis/distributedtask/pools/0/agents/"
		step, want, id := "", "Bearer "+adminToken, int64(0)
		switch rest, isAgent := strings.CutPrefix(r.URL.Path, agents); {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/repos/"+f.full+"/actions/runners/registration-token":
			step, want = "token", "Bearer "+f.token
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/actions/runner-registration":
			step, want = "connect", "RemoteAuth registration"
		case isAgent:
			step = map[string]string{http.MethodGet: "lookup", http.MethodDelete: "remove"}[r.Method]
			id, _ = strconv.ParseInt(rest, 10, 64)
		case strings.HasPrefix(r.URL.Path, "/moved"):
			a.calls = append(a.calls, "moved")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if step == "" || r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		a.calls = append(a.calls, step)
		respond := func(x answer) {
			w.Header().Set("Content-Type", "application/json")
			if x.status >= 300 && x.status < 400 {
				w.Header().Set("Location", a.srv.URL+"/moved")
			}
			w.WriteHeader(x.status)
			io.WriteString(w, x.body)
		}
		if x, ok := a.reply[step]; ok {
			respond(x)
			return
		}
		at := slices.IndexFunc(f.runners, func(x m) bool { return x["id"] == id })
		switch {
		case step == "token":
			respond(answer{201, `{"token":"registration"}`})
		case step == "connect":
			respond(answer{200, `{"url":"` + a.srv.URL + `/tenant/","token":"` + adminToken + `"}`})
		case at < 0:
			respond(exception(404, "AgentNotFoundException"))
		case step == "lookup":
			respond(answer{200, fmt.Sprintf(`{"id":%d,"name":%q}`, id, f.runners[at]["name"])})
		default:
			f.runners = slices.Delete(f.runners, at, at+1)
			if a.after != nil {
				a.after()
			}
			if a.lost {
				panic(http.ErrAbortHandler)
			}
			respond(answer{204, ""})
		}
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *actions) count(step string) (n int) {
	a.f.mu.Lock()
	defer a.f.mu.Unlock()
	for _, call := range a.calls {
		if call == step {
			n++
		}
	}
	return n
}

func openWithdrawing(t *testing.T, path string, f *fake, a *actions) *Registrar {
	t.Helper()
	r, err := Open(Config{Host: "studio", Owners: []demand.Source{f.source()}, Withdrawal: map[int64]string{f.ownerID: f.token}}, path)
	if err != nil {
		t.Fatal(err)
	}
	r.web = a.srv.URL
	t.Cleanup(func() { r.Close() })
	return r
}

// withdrawing is a registered runner of an owner opted into SDK withdrawal.
func withdrawing(t *testing.T) (*fake, *actions, *Registrar, string) {
	f, path := newFake(t, "acme", 1, 10), newRecord(t)
	a := newActions(t, f)
	r := openWithdrawing(t, path, f, a)
	register(t, r)
	return f, a, r, path
}

func confirmed(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secretive := range []string{secret, adminToken, "token-"} {
		if strings.Contains(string(raw), secretive) {
			t.Fatalf("the record holds %q", secretive)
		}
	}
	return strings.Contains(string(raw), `"Withdrawn":true`)
}

// unconfirmed requires an error that is not busy, carries no credential and
// leaves no confirmation behind.
func unconfirmed(t *testing.T, path string, err error) {
	t.Helper()
	if err == nil || errors.Is(err, linuxhost.ErrBusy) {
		t.Fatalf("withdraw: %v", err)
	}
	for _, secretive := range []string{adminToken, "token-acme", "registration\"", "typeName"} {
		if strings.Contains(err.Error(), secretive) {
			t.Fatalf("the error holds %q: %v", secretive, err)
		}
	}
	if confirmed(t, path) {
		t.Fatal("the removal was recorded as confirmed")
	}
}

func TestWithdrawalIsOffByDefault(t *testing.T) {
	f, r, path := setup(t)
	a := newActions(t, f)
	r.web = a.srv.URL
	register(t, r)
	if err := r.Withdraw(t.Context(), 1, 10, name); err == nil {
		t.Fatal("withdrew without being enabled")
	}
	if err := r.Remove(t.Context(), 1, 10, name); err != nil || len(f.deleted) != 1 || len(a.calls) != 0 {
		t.Fatalf("remove: %v, REST %v, SDK %v", err, f.deleted, a.calls)
	}
	if confirmed(t, path) {
		t.Fatal("a REST removal was recorded as confirmed")
	}
}

func TestWithdrawConfirmsOnce(t *testing.T) {
	f, a, r, path := withdrawing(t)
	if err := r.Withdraw(t.Context(), 1, 10, name); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(a.calls, []string{"token", "connect", "lookup", "remove"}) || len(f.deleted) != 0 || !confirmed(t, path) {
		t.Fatalf("SDK %v, REST %v", a.calls, f.deleted)
	}
	// After a restart the record answers, and nothing is asked to remove again.
	r.Close()
	r = openWithdrawing(t, path, f, a)
	if err := errors.Join(r.Withdraw(t.Context(), 1, 10, name), r.Remove(t.Context(), 1, 10, name)); err != nil || len(a.calls) != 4 {
		t.Fatalf("again: %v, %v", err, a.calls)
	}
}

func TestWithdrawKeepsABusyRunner(t *testing.T) {
	f, a, r, path := withdrawing(t)
	// Assigned and not started: no job record or busy flag shows it yet.
	a.reply["remove"] = exception(400, "JobStillRunningException")
	for _, remove := range []func() error{
		func() error { return r.Withdraw(t.Context(), 1, 10, name) },
		func() error { return r.Remove(t.Context(), 1, 10, name) },
	} {
		if err := remove(); !errors.Is(err, linuxhost.ErrBusy) || confirmed(t, path) {
			t.Fatalf("%v", err)
		}
	}
	// Once GitHub shows the job, nothing is asked of the service.
	f.set(func(f *fake) { f.assign(101, name) })
	if err := r.Withdraw(t.Context(), 1, 10, name); !errors.Is(err, linuxhost.ErrBusy) || a.count("remove") != 2 || len(f.deleted) != 0 {
		t.Fatalf("%v, %v", err, a.calls)
	}
}

func TestUnclearAnswersConfirmNothing(t *testing.T) {
	for label, tt := range map[string]struct {
		step  string
		reply answer
	}{
		"wrong scope":          {"token", answer{404, `{"message":"Not Found"}`}},
		"token refused":        {"token", answer{403, ""}},
		"token redirected":     {"token", answer{307, ""}},
		"connect refused":      {"connect", answer{401, ""}},
		"connect redirected":   {"connect", answer{308, ""}},
		"lookup gone":          {"lookup", exception(404, "AgentNotFoundException")},
		"lookup bare 404":      {"lookup", answer{404, ""}},
		"lookup outage":        {"lookup", answer{500, ""}},
		"lookup redirected":    {"lookup", answer{301, ""}},
		"lookup empty":         {"lookup", answer{200, `null`}},
		"another name":         {"lookup", answer{200, `{"id":101,"name":"studio-zb-10"}`}},
		"another case":         {"lookup", answer{200, `{"id":101,"name":"STUDIO-ZB-1"}`}},
		"another ID":           {"lookup", answer{200, `{"id":102,"name":"studio-zb-1"}`}},
		"a scale set runner":   {"lookup", answer{200, `{"id":101,"name":"studio-zb-1","runnerScaleSetId":7}`}},
		"removal gone":         {"remove", exception(404, "AgentNotFoundException")},
		"removal bare 404":     {"remove", answer{404, ""}},
		"removal forbidden":    {"remove", answer{403, ""}},
		"removal outage":       {"remove", answer{500, ""}},
		"removal unavailable":  {"remove", answer{503, ""}},
		"removal rate limited": {"remove", answer{429, ""}},
		"removal answered 200": {"remove", answer{200, ""}},
		"removal moved 301":    {"remove", answer{301, ""}},
		"removal moved 307":    {"remove", answer{307, ""}},
		"removal moved 308":    {"remove", answer{308, ""}},
	} {
		t.Run(label, func(t *testing.T) {
			f, a, r, path := withdrawing(t)
			a.reply[tt.step] = tt.reply
			unconfirmed(t, path, r.Withdraw(t.Context(), 1, 10, name))
			// One request per call: no retry, no followed redirect, no REST DELETE.
			removals := 0
			if tt.step == "remove" {
				removals = 1
			}
			if a.count(tt.step) != 1 || a.count("remove") != removals || a.count("moved") != 0 || len(f.deleted) != 0 {
				t.Fatalf("SDK %v, REST %v", a.calls, f.deleted)
			}
			// The ordinary removal is the same guarded one, and asks again from the start.
			unconfirmed(t, path, r.Remove(t.Context(), 1, 10, name))
			if a.count("token") != 2 || a.count("remove") != 2*removals || len(f.deleted) != 0 {
				t.Fatalf("SDK %v, REST %v", a.calls, f.deleted)
			}
		})
	}
}

func TestLostRemovalStaysUnconfirmed(t *testing.T) {
	f, a, r, path := withdrawing(t)
	a.lost = true
	unconfirmed(t, path, r.Withdraw(t.Context(), 1, 10, name))
	// An aborted response orders nothing, so read the fake under its lock.
	left := 0
	f.set(func(f *fake) { left = len(f.runners) })
	if left != 0 || a.count("remove") != 1 {
		t.Fatalf("the fixture did not remove exactly once: %v", a.calls)
	}
	// GitHub now lists nothing, which is not a confirmation, and survives a restart.
	r.Close()
	r = openWithdrawing(t, path, f, a)
	for range 2 {
		unconfirmed(t, path, r.Withdraw(t.Context(), 1, 10, name))
	}
	if a.count("token") != 1 || a.count("remove") != 1 {
		t.Fatalf("asked again about a runner GitHub does not list: %v", a.calls)
	}
}

func TestUnsavedConfirmationIsNotOne(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	_, a, r, path := withdrawing(t)
	dir := filepath.Dir(path)
	defer os.Chmod(dir, 0o700)
	a.after = func() {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Error(err)
		}
	}
	unconfirmed(t, path, r.Withdraw(t.Context(), 1, 10, name))
	unconfirmed(t, path, r.Withdraw(t.Context(), 1, 10, name))
}

func TestStaleIdentityIsNeverRemoved(t *testing.T) {
	for label, change := range map[string]func(*fake){
		"repository replaced":     func(f *fake) { f.repo["id"] = 11 },
		"repository transferred":  func(f *fake) { f.repo["owner"] = m{"id": 2} },
		"repository renamed":      func(f *fake) { f.repo["full_name"] = "acme/other" },
		"another ID under name":   func(f *fake) { f.runners = []m{runnerJSON(5, name, "shared")} },
		"ID under another name":   func(f *fake) { f.runners = []m{runnerJSON(101, "other", "shared")} },
		"registration disappears": func(f *fake) { f.runners = nil },
		"jobs unreadable":         func(f *fake) { f.fail["GET /actions/runs"] = 500 },
		"a job names no runner": func(f *fake) {
			f.runs = []fakeRun{{id: 7, status: "in_progress", jobs: []m{{"id": 8, "run_attempt": 1, "status": "in_progress", "labels": []string{"shared"}}}}}
		},
	} {
		t.Run(label, func(t *testing.T) {
			f, a, r, path := withdrawing(t)
			f.set(change)
			unconfirmed(t, path, r.Withdraw(t.Context(), 1, 10, name))
			if len(a.calls) != 0 || len(f.deleted) != 0 {
				t.Fatalf("SDK %v, REST %v", a.calls, f.deleted)
			}
		})
	}
}

func TestWithdrawalScope(t *testing.T) {
	acme, other, path := newFake(t, "acme", 1, 10), newFake(t, "other", 2, 20), newRecord(t)
	a := newActions(t, acme)
	for label, tokens := range map[string]map[int64]string{"unenrolled owner": {3: "x"}, "empty token": {1: ""}} {
		if r, err := Open(Config{Host: "studio", Owners: []demand.Source{acme.source()}, Withdrawal: tokens}, path); err == nil {
			r.Close()
			t.Fatal(label, "opened")
		}
	}
	r, err := Open(Config{Host: "studio", Owners: []demand.Source{acme.source(), other.source()}, Withdrawal: map[int64]string{1: acme.token}}, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	r.web = a.srv.URL
	register(t, r)
	// Another owner or repository cannot reach the name, and an owner that did
	// not opt in cannot withdraw.
	for _, id := range [][2]int64{{2, 20}, {2, 10}, {1, 20}, {3, 10}} {
		if err := r.Withdraw(t.Context(), id[0], id[1], name); err == nil {
			t.Fatal("withdrew across scopes", id)
		}
	}
	if err := r.Withdraw(t.Context(), 1, 10, "casa-zb-1"); err == nil || len(a.calls) != 0 || len(other.deleted) != 0 {
		t.Fatalf("%v, %v", err, a.calls)
	}
}
