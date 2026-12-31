package feasibility

// These fixtures back docs/native-lifecycle.md. A loopback server plays the
// Actions service, so they show what the pinned SDK sends and how it reads an
// answer. They cannot show what GitHub does.

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	s "github.com/actions/scaleset"
	l "github.com/actions/scaleset/listener"
)

type reply struct {
	status int
	body   string
}

var (
	removed = reply{204, ""}
	outage  = reply{500, ""}
	stop    = reply{400, ""} // ends a listener run
)

func exception(status int, name string) reply {
	return reply{status, `{"typeName":"` + name + `","message":"fixture"}`}
}

// service answers each request with the next reply queued for its method and
// last path element, and repeats the final one.
type service struct {
	mu      sync.Mutex
	replies map[string][]reply
	calls   []string
	bodies  map[string][]string
}

func (f *service) count(key string) int { return len(f.bodiesFor(key)) }

func (f *service) bodiesFor(key string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.bodies[key])
}

func newService(t *testing.T, replies map[string][]reply) (*service, *s.Client) {
	t.Helper()
	f := &service{replies: replies, bodies: map[string][]string{}}
	var url string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/runners/registration-token"):
			w.WriteHeader(201)
			io.WriteString(w, `{"token":"fixture"}`)
			return
		case strings.HasSuffix(r.URL.Path, "/actions/runner-registration"):
			claims := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4102444800}`))
			io.WriteString(w, `{"url":"`+url+`/tenant/","token":"eyJhbGciOiJIUzI1NiJ9.`+claims+`.c2ln"}`)
			return
		}
		key := r.Method + " " + r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, key)
		f.bodies[key] = append(f.bodies[key], string(body))
		if key == "POST sessions" {
			io.WriteString(w, `{"sessionId":"00000000-0000-0000-0000-000000000001","messageQueueUrl":"`+url+
				`/queue","messageQueueAccessToken":"fixture","statistics":{"totalAssignedJobs":0}}`)
			return
		}
		next := f.replies[key]
		if len(next) == 0 {
			t.Errorf("unexpected request %q", key)
			w.WriteHeader(400)
			return
		}
		if len(next) > 1 {
			f.replies[key] = next[1:]
		}
		// The SDK reads an exception name only from a JSON answer.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(next[0].status)
		io.WriteString(w, next[0].body)
	}))
	t.Cleanup(server.Close)
	url = server.URL
	client, err := s.NewClientWithPersonalAccessToken(
		s.NewClientWithPersonalAccessTokenConfig{GitHubConfigURL: url + "/owner/repo", PersonalAccessToken: "fixture"},
		s.WithRetry(s.RetryConfig{Max: 1, WaitMin: time.Nanosecond, WaitMax: time.Nanosecond}))
	if err != nil {
		t.Fatal(err)
	}
	return f, client
}

// Only nil and RunnerNotFoundError say the registration is gone. A bare 404
// also reads as NotFoundError, so NotFoundError alone proves nothing.
func TestRemovalAnswers(t *testing.T) {
	for name, tc := range map[string]struct {
		reply                 reply
		gone, busy, bare, bad bool
	}{
		"removed":       {reply: removed, gone: true},
		"job holds it":  {reply: exception(400, "JobStillRunningException"), busy: true},
		"no such agent": {reply: exception(404, "AgentNotFoundException"), gone: true, bare: true},
		"bare 404":      {reply: reply{404, ""}, bare: true},
		"outage":        {reply: outage, bad: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, client := newService(t, map[string][]reply{"DELETE 41": {tc.reply}})
			err := client.RemoveRunner(context.Background(), 41)
			gone := err == nil || errors.Is(err, s.RunnerNotFoundError)
			busy, bare := errors.Is(err, s.JobStillRunningError), errors.Is(err, s.NotFoundError)
			if gone != tc.gone || busy != tc.busy || bare != tc.bare || tc.bad && err == nil {
				t.Fatalf("gone %v busy %v not found %v: %v", gone, busy, bare, err)
			}
		})
	}
}

// A removal whose answer was lost is sent again, and then reads as not found.
func TestRemovalIsResent(t *testing.T) {
	f, client := newService(t, map[string][]reply{"DELETE 41": {outage, exception(404, "AgentNotFoundException")}})
	if err := client.RemoveRunner(context.Background(), 41); !errors.Is(err, s.RunnerNotFoundError) || f.count("DELETE 41") != 2 {
		t.Fatal(f.calls, err)
	}
}

// A registration whose answer was lost is sent again. The name stored before
// the first request is what finds and removes the orphan.
func TestLostRegistrationIsFoundByName(t *testing.T) {
	ctx := context.Background()
	f, client := newService(t, map[string][]reply{
		"POST generatejitconfig": {outage, exception(409, "AgentExistsException")},
		"GET agents":             {{200, `{"count":1,"value":[{"id":41,"name":"zb-1"}]}`}, {200, `{"count":0,"value":[]}`}},
		"DELETE 41":              {removed},
	})
	_, err := client.GenerateJitRunnerConfig(ctx, &s.RunnerScaleSetJitRunnerSetting{Name: "zb-1"}, 1)
	if !errors.Is(err, s.RunnerExistsError) || f.count("POST generatejitconfig") != 2 {
		t.Fatal(f.calls, err)
	}
	runner, err := client.GetRunnerByName(ctx, "zb-1")
	if err != nil || runner == nil || runner.ID != 41 {
		t.Fatal(runner, err)
	}
	if err := client.RemoveRunner(ctx, int64(runner.ID)); err != nil {
		t.Fatal(err)
	}
	if runner, err = client.GetRunnerByName(ctx, "zb-1"); runner != nil || err != nil {
		t.Fatal(runner, err)
	}
}

// Acquisition is resent after a server error and can return a subset. The
// session offers no call that gives an acquired job back or lists them. A new
// SDK method here means the lifecycle decision needs another look.
func TestAcquisition(t *testing.T) {
	f, client := newService(t, map[string][]reply{"POST acquirejobs": {outage, {200, `{"count":1,"value":[9]}`}}})
	session, err := client.MessageSessionClient(context.Background(), 1, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	got, err := session.AcquireJobs(context.Background(), []int64{9, 10})
	if sent := f.bodiesFor("POST acquirejobs"); err != nil || !slices.Equal(got, []int64{9}) || len(sent) != 2 || sent[0] != sent[1] {
		t.Fatal(got, sent, err)
	}
	var methods []string
	for kind, i := reflect.TypeOf(session), 0; i < kind.NumMethod(); i++ {
		methods = append(methods, kind.Method(i).Name)
	}
	if want := []string{"AcquireJobs", "Close", "DeleteMessage", "GetMessage", "Session"}; !slices.Equal(methods, want) {
		t.Fatal(methods)
	}
}

type acquirer struct{ session *s.MessageSessionClient }

func (a acquirer) Scale(ctx context.Context, m *s.RunnerScaleSetMessage) error {
	if m == nil || len(m.JobAvailableMessages) == 0 {
		return nil
	}
	var ids []int64
	for _, job := range m.JobAvailableMessages {
		ids = append(ids, job.RunnerRequestID)
	}
	_, err := a.session.AcquireJobs(ctx, ids)
	return err
}

// The listener deletes an offer the service only partly granted. Nothing
// documents a new offer for the remaining job.
func TestPartlyAcquiredOfferIsDeleted(t *testing.T) {
	offer := `{"messageId":7,"messageType":"RunnerScaleSetJobMessages","statistics":{"totalAssignedJobs":1},` +
		`"body":"[{\"messageType\":\"JobAvailable\",\"runnerRequestId\":9},{\"messageType\":\"JobAvailable\",\"runnerRequestId\":10}]"}`
	f, client := newService(t, map[string][]reply{
		"GET queue":        {{200, offer}, stop},
		"POST acquirejobs": {{200, `{"count":1,"value":[9]}`}},
		"DELETE 7":         {removed},
	})
	session, err := client.MessageSessionClient(context.Background(), 1, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := l.New(session, l.Config{ScaleSetID: 1, MaxRunners: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Run(context.Background(), acquirer{session}); !errors.Is(err, s.BadRequestError) {
		t.Fatal(err)
	}
	if want := []string{"POST sessions", "GET queue", "POST acquirejobs", "DELETE 7", "GET queue"}; !slices.Equal(f.calls, want) {
		t.Fatal(f.calls)
	}
}
