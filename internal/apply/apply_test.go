package apply

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

func TestSetWritesOnlyChangedVariables(t *testing.T) {
	values := map[string]string{"CI_RUNNER": "home-ci", "LIGHT_RUNNER": "ubuntu-24.04"}
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const base = "/repos/acme/app/actions/variables"
		var in struct{ Name, Value string }
		if r.Method != http.MethodGet {
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Errorf("%s %s: %v", r.Method, r.URL.Path, err)
			}
			writes = append(writes, r.Method+" "+r.URL.Path)
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, base+"/"):
			v, ok := values[strings.TrimPrefix(r.URL.Path, base+"/")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprintf(w, `{"value":%q}`, v)
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, base+"/"):
			values[in.Name] = in.Value
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == base:
			values[in.Name] = in.Value
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	defer srv.Close()
	gh := github.New("t")
	gh.BaseURL = srv.URL
	w := &Writer{GH: gh}
	var wrote []string
	for _, name := range []string{"CI_RUNNER", "RELEASE_RUNNER", "LIGHT_RUNNER"} {
		changed, err := w.Set("acme/app", name, "ubuntu-24.04")
		if err != nil {
			t.Fatal(err)
		}
		if changed {
			wrote = append(wrote, name)
		}
	}
	if want := []string{"CI_RUNNER", "RELEASE_RUNNER"}; !slices.Equal(wrote, want) {
		t.Fatalf("written %v, want %v", wrote, want)
	}
	if want := []string{"PATCH /repos/acme/app/actions/variables/CI_RUNNER", "POST /repos/acme/app/actions/variables"}; !slices.Equal(writes, want) {
		t.Fatalf("requests %v, want %v", writes, want)
	}
	writes = nil
	if changed, err := w.Set("acme/app", "CI_RUNNER", "ubuntu-24.04"); changed || err != nil || len(writes) != 0 {
		t.Fatalf("second set wrote %v %v: %v", changed, writes, err)
	}
}

func TestStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "applied.json")
	if st, err := LoadState(path); err != nil || len(st.Routes) != 0 {
		t.Fatalf("missing file: %+v %v", st, err)
	}
	at := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	want := State{
		Routes:    map[string]policy.Applied{"default": {Provider: "home", Label: "home-ci", Since: at}},
		Stalled:   map[string]time.Time{"home": at},
		Cancelled: map[string]Moved{"acme/app#1": {Run: collect.Run{Repo: "acme/app", ID: 1, Attempt: 1}, At: at}},
	}
	if err := SaveState(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadState(path)
	if err != nil || got.Routes["default"] != want.Routes["default"] || !got.Stalled["home"].Equal(at) || !reflect.DeepEqual(got.Cancelled, want.Cancelled) {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestReconcileRetriesFailedVariableAndRepairsDrift(t *testing.T) {
	values := map[string]string{"CI_RUNNER": "old", "BOT_RUNNER": "old"}
	reads := map[string]int{}
	failBOT := true
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		if r.Method == http.MethodGet {
			reads[name]++
			_ = json.NewEncoder(rw).Encode(map[string]string{"value": values[name]})
			return
		}
		if name == "BOT_RUNNER" && failBOT {
			rw.WriteHeader(500)
			return
		}
		values[name] = "home"
		rw.WriteHeader(204)
	}))
	defer server.Close()
	gh := github.New("token")
	gh.BaseURL = server.URL
	w := &Writer{GH: gh}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	check := func(name string, at time.Duration, force, wantWrite, wantError bool) {
		t.Helper()
		got, err := w.Reconcile("org/repo", name, "home", now.Add(at), force)
		if got != wantWrite || (err != nil) != wantError {
			t.Fatalf("%s at %s: wrote=%v error=%v", name, at, got, err)
		}
	}
	check("CI_RUNNER", 0, false, true, false)
	check("BOT_RUNNER", 0, false, false, true)
	failBOT = false
	check("CI_RUNNER", time.Minute, false, false, false)
	check("BOT_RUNNER", time.Minute, false, true, false)
	if reads["CI_RUNNER"] != 1 || reads["BOT_RUNNER"] != 2 {
		t.Fatalf("variable reads: %v", reads)
	}
	values["CI_RUNNER"] = "drift"
	check("CI_RUNNER", 4*time.Minute, false, false, false)
	check("CI_RUNNER", 5*time.Minute, false, true, false)
	values["BOT_RUNNER"] = "drift"
	check("BOT_RUNNER", 2*time.Minute, true, true, false)
}

// Reconcile remembers a write for five minutes, so Verify must read regardless and
// forget the memory when the value differs.
func TestVerifyReadsPastARememberedWrite(t *testing.T) {
	value, reads := "home-ci", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			var in struct{ Value string }
			_ = json.NewDecoder(r.Body).Decode(&in)
			value = in.Value
			w.WriteHeader(http.StatusNoContent)
			return
		}
		reads++
		fmt.Fprintf(w, `{"value":%q}`, value)
	}))
	defer srv.Close()
	gh := github.New("t")
	gh.BaseURL = srv.URL
	writer := &Writer{GH: gh}
	at := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	reconcile := func() bool {
		changed, err := writer.Reconcile("acme/app", "CI_RUNNER", "ubuntu-latest", at, false)
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	reconcile()
	value = "home-ci"
	if before := reads; reconcile() || reads != before {
		t.Fatalf("expected the remembered write to skip the read")
	}
	if err := writer.Verify("acme/app", "CI_RUNNER", "ubuntu-latest"); err == nil {
		t.Fatal("verified a value that is not there")
	}
	if !reconcile() || writer.Verify("acme/app", "CI_RUNNER", "ubuntu-latest") != nil {
		t.Fatalf("value %q was not repaired", value)
	}
}

func TestReadNeedsAListingToCallAVariableAbsent(t *testing.T) {
	type answer struct {
		status int
		body   string
	}
	missing := answer{http.StatusNotFound, ""}
	for name, tt := range map[string]struct {
		get    answer
		pages  []answer
		want   string
		absent bool
	}{
		"present":            {get: answer{200, `{"value":"x"}`}, want: "x"},
		"read fails":         {get: answer{500, ""}},
		"confirmed absent":   {get: missing, pages: []answer{{200, `{"total_count":1,"variables":[{"name":"OTHER"}]}`}}, absent: true},
		"no access":          {get: missing, pages: []answer{missing}},
		"listing forbidden":  {get: missing, pages: []answer{{403, ""}}},
		"listed after all":   {get: missing, pages: []answer{{200, `{"total_count":1,"variables":[{"name":"ci_runner"}]}`}}},
		"short listing":      {get: missing, pages: []answer{{200, `{"total_count":2,"variables":[{"name":"OTHER"}]}`}}},
		"no count":           {get: missing, pages: []answer{{200, `{"variables":[]}`}}},
		"on the second page": {get: missing, pages: []answer{{200, `{"total_count":2,"variables":[{"name":"A"}]}`}, {200, `{"total_count":2,"variables":[{"name":"CI_RUNNER"}]}`}}},
	} {
		t.Run(name, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reply := tt.get
				if r.URL.Path == "/repos/o/r/actions/variables" {
					page := 0
					if r.URL.Query().Get("page") == "2" {
						page = 1
					} else if len(tt.pages) > 1 {
						w.Header().Set("Link", "<"+srv.URL+r.URL.Path+`?page=2>; rel="next"`)
					}
					reply = tt.pages[page]
				}
				w.WriteHeader(reply.status)
				fmt.Fprint(w, reply.body)
			}))
			defer srv.Close()
			gh := github.New("t")
			gh.BaseURL = srv.URL
			got, err := (&Writer{GH: gh}).Read("o/r", "CI_RUNNER")
			switch {
			case tt.want != "":
				if err != nil || got == nil || *got != tt.want {
					t.Fatal(got, err)
				}
			case tt.absent:
				if err != nil || got != nil {
					t.Fatal(got, err)
				}
			case err == nil:
				t.Fatalf("guessed %v", got)
			}
		})
	}
}
