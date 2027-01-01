package main

import (
	"maps"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	dynamic "github.com/morhaf-ko/zerobill/internal/controller"
)

// twoOwners starts the periodic writers of acme and bea, each with its own
// GitHub and state, reading one controller enrollment that holds accounts.
func twoOwners(t *testing.T, accounts map[string]map[string]string) (acme, bea *hostedFirstRun) {
	t.Helper()
	t.Setenv("ZEROBILL_BLACKSMITH", "true")
	acme = newHostedFirst(t)
	f := acme.enrollment
	second := newControllerFixture(t).owner(1)
	second["organization"] = true
	f.config["owners"] = []map[string]any{f.owner(0), second}
	f.config["billing_accounts"] = accounts
	f.save()

	g := &hostedFirstGitHub{t: t, org: "bea", variables: map[string]string{}, runners: listeners(1, false), billed: 100, runs: map[string][]*fakeRun{}}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	// Set here because newHostedFirst confirms GitHub's block alone.
	t.Setenv("ZEROBILL_SPENDING_BLOCKED_PROVIDERS", "github,blacksmith")
	acme.restart()
	t.Setenv("ZEROBILL_OWNER", "bea")
	t.Setenv("ZEROBILL_NOTIFY", srv.URL+"/hook")
	bea = &hostedFirstRun{t: t, g: g, url: srv.URL, state: t.TempDir(), clock: now, enrollment: f}
	bea.restart()
	return acme, bea
}

func TestHostedFirstSpendsEachBillingAccountForOneOwner(t *testing.T) {
	for name, tt := range map[string]struct {
		accounts  map[string]map[string]string
		acme, bea string // CI_RUNNER of each enrolled repository
	}{
		"shared account": {map[string]map[string]string{"github": {"pays": "acme"}}, githubLabel, sharedPool},
		"confirmed separate accounts": {map[string]map[string]string{"github": {"one": "acme", "two": "bea"}},
			githubLabel, githubLabel},
		"each provider designated on its own": {map[string]map[string]string{"github": {"pays": "acme"}, "blacksmith": {"pays": "bea"}},
			githubLabel, blacksmithLabel},
		"no evidence":   {nil, sharedPool, sharedPool},
		"unknown owner": {map[string]map[string]string{"github": {"pays": "other"}}, sharedPool, sharedPool},
		"one account under two spellings": {map[string]map[string]string{"github": {"pays": "acme", " Pays": "bea"}},
			sharedPool, sharedPool},
		"one owner on two accounts": {map[string]map[string]string{"github": {"one": "acme", "two": "acme", "three": "bea"}},
			sharedPool, githubLabel},
		"blank account": {map[string]map[string]string{"github": {"": "acme", "two": "bea"}}, sharedPool, githubLabel},
	} {
		t.Run(name, func(t *testing.T) {
			acme, bea := twoOwners(t, tt.accounts)
			for owner, h := range map[string]*hostedFirstRun{"acme": acme, "bea": bea} {
				want := tt.acme
				if owner == "bea" {
					want = tt.bea
				}
				// restart reads the environment, which holds one owner at a time.
				t.Setenv("ZEROBILL_OWNER", owner)
				h.restart()
				l := h.check()
				// Legacy routes keep every provider, designated or not.
				legacy := map[string]string{owner + "/app": want, owner + "/legacy": "home-ci",
					owner + "/vm": blacksmithLabel, owner + "/infra": "casa-infra"}
				if !maps.Equal(h.g.variables, legacy) || l.Errors != nil || len(h.g.posts) != 0 {
					t.Fatalf("%s: variables %v, want %v; requests %v, line %+v", owner, h.g.variables, legacy, h.g.posts, l)
				}
				for _, route := range l.Routes {
					if route.Repository == owner+"/app" && want == sharedPool && !strings.Contains(route.Reason, "github: billing_accounts") {
						t.Fatalf("%s: reason %q", owner, route.Reason)
					}
				}
			}
		})
	}
}

// A running writer drops or gains a provider on its next check. A config it can
// no longer read leaves the repository as it is.
func TestHostedFirstReadsTheDesignationEveryCheck(t *testing.T) {
	h := newHostedFirst(t)
	h.want("designated", routed(githubLabel))
	for _, step := range []struct {
		name     string
		accounts map[string]map[string]string
		want     string
	}{
		{"moved away", map[string]map[string]string{"github": {"acme-pays": "bea"}}, sharedPool},
		{"moved back", map[string]map[string]string{"github": {"acme-pays": "acme"}}, githubLabel},
		{"unreadable", map[string]map[string]string{"github": {"acme-pays": "bea"}, "githib": {}}, githubLabel},
	} {
		h.enrollment.config["billing_accounts"] = step.accounts
		h.enrollment.save()
		h.want(step.name, routed(step.want))
	}
}

// Periodic routing reads enrollment and billing designations with every secret
// and certificate the config names gone, which the controller cannot start without.
func TestPeriodicControllerReadsNeedNoCredential(t *testing.T) {
	f := newControllerFixture(t)
	f.config["billing_accounts"] = map[string]map[string]string{"github": {"acme-pays": "acme"}}
	path := f.save()
	for _, name := range []string{"acme.token", "acme.key", "bea.token", "bea.key", "controller.crt", "controller.key", "studio.crt", "casa.crt"} {
		if err := os.Remove(f.path(name)); err != nil {
			t.Fatal(err)
		}
	}
	scope, err := dynamic.EnrolledScope(path, "acme")
	if err != nil || scope.Label != sharedPool || len(scope.Repos) != 1 || scope.Repos[0].Name != "acme/app" {
		t.Fatalf("scope %+v, %v", scope, err)
	}
	if why := dynamic.Unbilled(path, "acme"); why["github"] != "" {
		t.Fatal(why)
	}
	if _, err := dynamic.Load(path); err == nil {
		t.Fatal("the controller loaded without its secrets")
	}
}
