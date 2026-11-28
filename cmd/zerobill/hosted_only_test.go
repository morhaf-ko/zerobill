package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/config"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

func TestHostedOnlyRepositoryRouting(t *testing.T) {
	c, vars := newTestController(t, true)
	t.Setenv("ZEROBILL_OWNER", "acme")
	t.Setenv("ZEROBILL_SELF_HOSTED_LABEL", "home-ci")
	t.Setenv("ZEROBILL_BLACKSMITH", "true")
	t.Setenv("ZEROBILL_HOSTED_ONLY_REPOSITORIES", "App")
	cfg, _, err := config.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	c.a.cfg = cfg
	c.a.providers, c.a.routes = build(cfg, 2000)
	vars.values["acme/app/CI_RUNNER"] = "home-ci"

	r := result(policy.State{Online: true, Registered: true})
	r.States["github"] = policy.State{UsedMinutes: 2000}
	l := step(t, c, 0, r)
	if got := vars.values["acme/app/CI_RUNNER"]; got != blacksmithLabel {
		t.Fatalf("scoped CI = %q, want Blacksmith (routes %+v)", got, l.Routes)
	}
	if got := vars.values["acme/bots/CI_RUNNER"]; got != "home-ci" {
		t.Fatalf("ordinary CI = %q, want Forge", got)
	}

	r.States["blacksmith"] = policy.State{UsedMinutes: 3000}
	r.States["github"] = policy.State{}
	step(t, c, time.Minute, r)
	if got := vars.values["acme/app/CI_RUNNER"]; got != githubLabel {
		t.Fatalf("scoped CI = %q, want GitHub while it has capacity", got)
	}

	r.States["github"] = policy.State{UsedMinutes: 2000}
	r.WaitingError = errors.New("waiting queue read failed")
	l = step(t, c, 2*time.Minute, r)
	if l.Errors["waiting recovery"] == "" || l.Errors["write"] != "" {
		t.Fatalf("waiting discovery must report errors without blocking capacity writes: %+v", l.Errors)
	}
	if got := vars.values["acme/app/CI_RUNNER"]; got != config.WaitingLabel {
		t.Fatalf("scoped CI = %q, want waiting when both quotas are exhausted", got)
	}
	if got := vars.values["acme/bots/CI_RUNNER"]; got != "home-ci" {
		t.Fatalf("ordinary CI = %q, want Forge", got)
	}
}

func TestHostedOnlyRecoveryLeavesForgeRunQueuedAtQuota(t *testing.T) {
	c, vars := newTestController(t, true)
	t.Setenv("ZEROBILL_OWNER", "acme")
	t.Setenv("ZEROBILL_SELF_HOSTED_LABEL", "home-ci")
	t.Setenv("ZEROBILL_BLACKSMITH", "true")
	t.Setenv("ZEROBILL_HOSTED_ONLY_REPOSITORIES", "app")
	cfg, _, err := config.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	c.a.cfg = cfg
	c.a.providers, c.a.routes = build(cfg, 2000)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/actions/variables") {
			vars.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("unexpected GitHub mutation: %s %s", r.Method, r.URL.Path)
		}
		io.WriteString(w, `{"status":"queued","run_attempt":1}`)
	}))
	t.Cleanup(gh.Close)
	c.a.gh.BaseURL = gh.URL

	r := result(policy.State{Registered: true, OldestQueued: 20 * time.Minute})
	r.States["github"] = policy.State{UsedMinutes: 2000}
	r.States["blacksmith"] = policy.State{UsedMinutes: 3000}
	r.Movable = map[string][]collect.Run{"runner": {{Repo: "acme/app", ID: 1, Attempt: 1, Label: "home-ci"}}}
	step(t, c, 0, r)
	if got := vars.values["acme/app/CI_RUNNER"]; got != config.WaitingLabel {
		t.Fatalf("scoped recovery route = %q, want waiting", got)
	}
}
