package discover

import "testing"

func TestReachesPool(t *testing.T) {
	for name, tt := range map[string]struct {
		on, runsOn       string
		reaches, refused bool
	}{
		"reviewed push":           {"[push, workflow_dispatch]", "${{ vars.CI_RUNNER }}", true, false},
		"pool label":              {"push", "ZB-Shared", true, false},
		"hosted pull request":     {"pull_request", "ubuntu-latest", false, false},
		"other self-hosted":       {"pull_request", "[self-hosted, macOS]", false, false},
		"default labels":          {"pull_request", "[self-hosted, linux]", true, true},
		"matrix":                  {"{push: {}, schedule: []}", "${{ matrix.os }}", true, true},
		"conditional variable":    {"pull_request", "${{ github.actor == 'bot' && vars.BOT_RUNNER || vars.CI_RUNNER }}", true, true},
		"another variable":        {"pull_request", "${{ vars.BOT_RUNNER }}", false, false},
		"runner group":            {"pull_request", "{group: builders}", true, true},
		"pull request dispatcher": {"pull_request_target", "${{ vars.CI_RUNNER }}", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			raw := "on: " + tt.on + "\njobs:\n  build:\n    runs-on: " + tt.runsOn + "\n"
			if tt.runsOn[0] == '$' {
				raw = "on: " + tt.on + "\njobs:\n  build:\n    runs-on: \"" + tt.runsOn + "\"\n"
			}
			reaches, why := reachesPool([]byte(raw), "zb-shared")
			if reaches != tt.reaches || (why != "") != tt.refused {
				t.Fatalf("reaches %t, refused %q", reaches, why)
			}
		})
	}
}
