package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPaths(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/cfg")
	t.Setenv("XDG_STATE_HOME", "/state")
	if p, _ := Path(); p != "/cfg/zerobill/config.yaml" {
		t.Fatalf("config path %s", p)
	}
	if p, _ := StateDir(); p != "/state/zerobill" {
		t.Fatalf("state dir %s", p)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "/home/ada")
	if p, _ := Path(); p != "/home/ada/.config/zerobill/config.yaml" {
		t.Fatalf("default config path %s", p)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		p := filepath.Join(dir, "config.yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	c, err := Load(write("owner: acme\nself_hosted_label: home-ci\nblacksmith: true\n"))
	if err != nil || !reflect.DeepEqual(*c, Config{Owner: "acme", SelfHostedLabel: "home-ci", Blacksmith: true, GitHubReservePercent: DefaultGitHubReservePercent, BlacksmithReservePercent: DefaultBlacksmithReservePercent, AlertRemainingPercent: DefaultAlertRemainingPercent, CheckInterval: DefaultCheckInterval, QueueTimeout: 2 * time.Minute}) {
		t.Fatalf("got %+v %v", c, err)
	}
	c, err = Load(write("owner: acme\nqueue_timeout: 7m\n"))
	if err != nil || c.QueueTimeout != 7*time.Minute {
		t.Fatalf("YAML override: got %+v %v, want queue timeout 7m", c, err)
	}
	for body, want := range map[string]string{
		"self_hosted_label: home-ci\n":     "owner is required",
		"owner: acme\nmode: switch\n":      "supported settings",
		"owner: acme\nnotify: ntfy.sh/x\n": "notify must be an http or https URL",
		"owner: [\n":                       "config.yaml",
	} {
		if _, err := Load(write(body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", body, err, want)
		}
	}
	if _, err := Load(filepath.Join(dir, "missing.yaml")); err == nil || !strings.Contains(err.Error(), "zerobill init") {
		t.Errorf("missing file: %v", err)
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv("ZEROBILL_QUEUE_TIMEOUT", "")
	t.Setenv("ZEROBILL_RESERVE_PERCENT", "")
	t.Setenv("ZEROBILL_OWNER", "")
	if _, ok, err := FromEnv(); ok || err != nil {
		t.Fatalf("unset owner: %v %v", ok, err)
	}
	t.Setenv("ZEROBILL_OWNER", "acme")
	t.Setenv("ZEROBILL_SELF_HOSTED_LABEL", "home-ci")
	t.Setenv("ZEROBILL_BLACKSMITH", "true")
	t.Setenv("ZEROBILL_NOTIFY", "https://ntfy.sh/x")
	c, ok, err := FromEnv()
	if !ok || err != nil || !reflect.DeepEqual(*c, Config{Owner: "acme", SelfHostedLabel: "home-ci", Blacksmith: true, Notify: "https://ntfy.sh/x", GitHubReservePercent: DefaultGitHubReservePercent, BlacksmithReservePercent: DefaultBlacksmithReservePercent, AlertRemainingPercent: DefaultAlertRemainingPercent, CheckInterval: DefaultCheckInterval, QueueTimeout: 2 * time.Minute}) {
		t.Fatalf("got %+v %v %v", c, ok, err)
	}
	t.Setenv("ZEROBILL_QUEUE_TIMEOUT", "7m")
	c, ok, err = FromEnv()
	if !ok || err != nil || c.QueueTimeout != 7*time.Minute {
		t.Fatalf("environment override: got %+v %v %v, want queue timeout 7m", c, ok, err)
	}
	t.Setenv("ZEROBILL_BLACKSMITH", "yes")
	if _, _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "use true or false") {
		t.Fatalf("bad bool: %v", err)
	}
}

func TestSelfHostedFallbackConfiguration(t *testing.T) {
	for _, tt := range []struct{ label, prefix, want string }{
		{"spare-ci", "spare-ci-runner-", ""},
		{"", "", ""},
		{"", "spare-ci-runner-", "needs self_hosted_fallback_label"},
		{"home-ci", "", "must differ"},
		{WaitingLabel, "", "reserved"},
		{"spare-ci", "home-ci-runner-spare-", "must not overlap"},
	} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, fmt.Appendf(nil, "owner: acme\nself_hosted_label: home-ci\nself_hosted_name_prefix: home-ci-runner-\nself_hosted_fallback_label: %q\nself_hosted_fallback_name_prefix: %q\n", tt.label, tt.prefix), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ZEROBILL_OWNER", "acme")
		t.Setenv("ZEROBILL_SELF_HOSTED_LABEL", "home-ci")
		t.Setenv("ZEROBILL_SELF_HOSTED_NAME_PREFIX", "home-ci-runner-")
		t.Setenv("ZEROBILL_SELF_HOSTED_FALLBACK_LABEL", tt.label)
		t.Setenv("ZEROBILL_SELF_HOSTED_FALLBACK_NAME_PREFIX", tt.prefix)
		file, fileErr := Load(path)
		env, _, envErr := FromEnv()
		for _, got := range []struct {
			c   *Config
			err error
		}{{file, fileErr}, {env, envErr}} {
			if tt.want != "" {
				if got.err == nil || !strings.Contains(got.err.Error(), tt.want) {
					t.Fatalf("%+v: error %v", tt, got.err)
				}
			} else if got.err != nil || got.c.SelfHostedFallbackLabel != tt.label || got.c.SelfHostedFallbackNamePrefix != tt.prefix {
				t.Fatalf("%+v: config %+v, error %v", tt, got.c, got.err)
			}
		}
	}
}

func TestSelfHostedNamePrefixConfiguration(t *testing.T) {
	const prefix = "home-ci-runner-"
	t.Run("YAML", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("owner: acme\nself_hosted_label: home-ci\nself_hosted_name_prefix: "+prefix+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if err != nil || c.SelfHostedNamePrefix != prefix {
			t.Fatalf("load: %+v %v, want prefix %q", c, err, prefix)
		}
	})
	t.Run("environment", func(t *testing.T) {
		t.Setenv("ZEROBILL_OWNER", "acme")
		t.Setenv("ZEROBILL_SELF_HOSTED_LABEL", "home-ci")
		t.Setenv("ZEROBILL_SELF_HOSTED_NAME_PREFIX", prefix)
		c, ok, err := FromEnv()
		if !ok || err != nil || c.SelfHostedNamePrefix != prefix {
			t.Fatalf("environment: %+v %v, want prefix %q", c, err, prefix)
		}
	})
}

func TestReservePercent(t *testing.T) {
	for _, tt := range []struct {
		value string
		want  int
		valid bool
	}{
		{"", 5, true}, {"0", 0, true}, {"25", 25, true}, {"99", 99, true},
		{"-1", 0, false}, {"100", 0, false}, {"1.5", 0, false}, {"1.0", 0, false}, {".nan", 0, false}, {"ten", 0, false},
	} {
		t.Run("value="+tt.value, func(t *testing.T) {
			t.Setenv("ZEROBILL_OWNER", "acme")
			t.Setenv("ZEROBILL_BLACKSMITH", "")
			t.Setenv("ZEROBILL_NOTIFY", "")
			t.Setenv("ZEROBILL_RESERVE_PERCENT", tt.value)
			c, _, err := FromEnv()
			if (err == nil) != tt.valid || (err == nil && (c.GitHubReservePercent != tt.want || tt.value != "" && c.BlacksmithReservePercent != tt.want)) {
				t.Fatalf("env: %+v %v", c, err)
			}
			body := "owner: acme\n"
			if tt.value != "" {
				body += "reserve_percent: " + tt.value + "\n"
			}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			c, err = Load(path)
			if (err == nil) != tt.valid || (err == nil && (c.GitHubReservePercent != tt.want || tt.value != "" && c.BlacksmithReservePercent != tt.want)) {
				t.Fatalf("file: %+v %v", c, err)
			}
		})
	}
}

func TestRejectNullReserve(t *testing.T) {
	for _, value := range []string{"null", "~", ""} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("owner: acme\nreserve_percent: "+value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "reserve_percent must be an integer") {
			t.Errorf("%q: want integer error, got %v", value, err)
		}
	}
}

func TestOptionalSettings(t *testing.T) {
	for _, tt := range []struct {
		key, env, value string
		valid           bool
	}{
		{"github_reserve_percent", "ZEROBILL_GITHUB_RESERVE_PERCENT", "0", true},
		{"github_reserve_percent", "ZEROBILL_GITHUB_RESERVE_PERCENT", "100", false},
		{"github_reserve_percent", "ZEROBILL_GITHUB_RESERVE_PERCENT", "1.0", false},
		{"blacksmith_reserve_percent", "ZEROBILL_BLACKSMITH_RESERVE_PERCENT", "99", true},
		{"blacksmith_reserve_percent", "ZEROBILL_BLACKSMITH_RESERVE_PERCENT", "-1", false},
		{"blacksmith_reserve_percent", "ZEROBILL_BLACKSMITH_RESERVE_PERCENT", "null", false},
		{"alert_remaining_percent", "ZEROBILL_ALERT_REMAINING_PERCENT", "5", true},
		{"alert_remaining_percent", "ZEROBILL_ALERT_REMAINING_PERCENT", "0", true},
		{"alert_remaining_percent", "ZEROBILL_ALERT_REMAINING_PERCENT", "100", false},
		{"alert_remaining_percent", "ZEROBILL_ALERT_REMAINING_PERCENT", "-1", false},
		{"alert_remaining_percent", "ZEROBILL_ALERT_REMAINING_PERCENT", "1.5", false},
		{"alert_remaining_percent", "ZEROBILL_ALERT_REMAINING_PERCENT", "null", false},
		{"check_interval", "ZEROBILL_CHECK_INTERVAL", "1m", true},
		{"check_interval", "ZEROBILL_CHECK_INTERVAL", "1h", true},
		{"check_interval", "ZEROBILL_CHECK_INTERVAL", "59s", false},
		{"check_interval", "ZEROBILL_CHECK_INTERVAL", "0", false},
		{"queue_timeout", "ZEROBILL_QUEUE_TIMEOUT", "2m", true},
		{"queue_timeout", "ZEROBILL_QUEUE_TIMEOUT", "61m", false},
		{"queue_timeout", "ZEROBILL_QUEUE_TIMEOUT", "soon", false},
	} {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte("owner: acme\n"+tt.key+": "+tt.value+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := Load(path)
			if (err == nil) != tt.valid {
				t.Fatalf("file: %+v %v", file, err)
			}
			t.Setenv("ZEROBILL_OWNER", "acme")
			t.Setenv(tt.env, tt.value)
			env, _, err := FromEnv()
			if (err == nil) != tt.valid {
				t.Fatalf("env: %+v %v", env, err)
			}
			if tt.valid && !reflect.DeepEqual(file, env) {
				t.Fatalf("different config: file %+v env %+v", file, env)
			}
		})
	}
}

func TestLegacyRunnerExplainsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("owner: acme\nrunner: home-ci\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "rename runner to self_hosted_label") {
		t.Fatalf("file: %v", err)
	}
	t.Setenv("ZEROBILL_OWNER", "acme")
	t.Setenv("ZEROBILL_RUNNER", "home-ci")
	if _, _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "rename ZEROBILL_RUNNER") {
		t.Fatalf("env: %v", err)
	}
}

func TestCommentedConfigRoundTrip(t *testing.T) {
	for _, full := range []bool{false, true} {
		c := Defaults()
		c.Owner = "acme"
		if full {
			c.Owner = "owner: quoted"
			c.SelfHostedLabel, c.Blacksmith = "home-ci", true
			c.SelfHostedNamePrefix = "home-ci-runner-"
			c.CheckInterval, c.QueueTimeout = time.Minute, 7*time.Minute
			c.GitHubReservePercent, c.BlacksmithReservePercent, c.AlertRemainingPercent = 0, 12, 5
			c.Notify = "https://ntfy.sh/topic#fragment"
		}
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := Create(path, c); err != nil {
			t.Fatal(err)
		}
		got, err := Load(path)
		if err != nil || !reflect.DeepEqual(*got, c) {
			t.Fatalf("round trip: %+v %v want %+v", got, err, c)
		}
		raw, _ := os.ReadFile(path)
		for _, field := range []string{"self_hosted_label", "self_hosted_name_prefix", "blacksmith", "github_reserve_percent", "blacksmith_reserve_percent", "alert_remaining_percent", "check_interval", "queue_timeout", "notify"} {
			if !full && !strings.Contains(string(raw), "# "+field+":") {
				t.Fatalf("missing commented option %s", field)
			}
		}
	}
}

func TestHostedOnlyRepositoryConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("owner: acme\nhosted_only_repositories: [App, another-api]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZEROBILL_OWNER", "acme")
	t.Setenv("ZEROBILL_HOSTED_ONLY_REPOSITORIES", "App, another-api")
	env, ok, err := FromEnv()
	want := []string{"App", "another-api"}
	if !ok || err != nil || !reflect.DeepEqual(file.HostedOnlyRepositories, want) || !reflect.DeepEqual(env.HostedOnlyRepositories, want) {
		t.Fatalf("file %+v environment %+v (%v)", file, env, err)
	}
	for _, invalid := range []string{"acme/app", "app,APP", "app,", ".."} {
		t.Setenv("ZEROBILL_HOSTED_ONLY_REPOSITORIES", invalid)
		if _, _, err := FromEnv(); err == nil {
			t.Errorf("accepted invalid list %q", invalid)
		}
	}
}

func TestSelfHostedOnDemandConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("owner: acme\nself_hosted_label: home-ci\nself_hosted_on_demand: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil || !cfg.SelfHostedOnDemand {
		t.Fatalf("YAML opt-in: %+v, %v", cfg, err)
	}

	t.Setenv("ZEROBILL_OWNER", "acme")
	t.Setenv("ZEROBILL_SELF_HOSTED_LABEL", "home-ci")
	for _, value := range []string{"", "false", "true", "invalid"} {
		t.Setenv("ZEROBILL_SELF_HOSTED_ON_DEMAND", value)
		cfg, ok, err := FromEnv()
		if value == "invalid" {
			if err == nil || !strings.Contains(err.Error(), "ZEROBILL_SELF_HOSTED_ON_DEMAND") {
				t.Errorf("invalid opt-in: %v", err)
			}
			continue
		}
		if err != nil || !ok || cfg.SelfHostedOnDemand != (value == "true") {
			t.Errorf("environment opt-in %q: %+v, %v", value, cfg, err)
		}
	}
}

func TestFallbackOnlyRepositoryConfiguration(t *testing.T) {
	t.Setenv("ZEROBILL_OWNER", "acme")
	t.Setenv("ZEROBILL_SELF_HOSTED_LABEL", "home-ci")
	t.Setenv("ZEROBILL_SELF_HOSTED_FALLBACK_LABEL", "spare-ci")
	t.Setenv("ZEROBILL_HOSTED_ONLY_REPOSITORIES", "example-app")
	t.Setenv("ZEROBILL_FALLBACK_ONLY_REPOSITORIES", "Example-Infra, another-repo")
	cfg, ok, err := FromEnv()
	want := []string{"Example-Infra", "another-repo"}
	if err != nil || !ok || !reflect.DeepEqual(cfg.FallbackOnlyRepositories, want) {
		t.Fatalf("environment %+v (%v)", cfg, err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := Create(path, *cfg); err != nil {
		t.Fatal(err)
	}
	file, err := Load(path)
	if err != nil || !reflect.DeepEqual(file.FallbackOnlyRepositories, want) {
		t.Fatalf("file %+v (%v)", file, err)
	}

	t.Setenv("ZEROBILL_SELF_HOSTED_FALLBACK_LABEL", "ubuntu-24.04-example-ci")
	if _, _, err := FromEnv(); err != nil {
		t.Fatalf("rejected a custom fallback label: %v", err)
	}

	for _, tt := range []struct {
		list, label, want string
	}{
		{"acme/example-infra", "spare-ci", "unique repository names"},
		{"example-infra,EXAMPLE-INFRA", "spare-ci", "unique repository names"},
		{"example-infra,", "spare-ci", "unique repository names"},
		{"EXAMPLE-APP", "spare-ci", "cannot appear in both"},
		{"example-infra", "", "needs self_hosted_fallback_label"},
		{"example-infra", "UBUNTU-LATEST", "hosted runner label"},
		{"example-infra", "ubuntu-24.04-arm", "hosted runner label"},
		{"example-infra", "ubuntu-latest-4-cores", "hosted runner label"},
		{"example-infra", "windows-latest-8-cores", "hosted runner label"},
		{"example-infra", "windows-11-vs2026-arm", "hosted runner label"},
		{"example-infra", "macos-26-xlarge", "hosted runner label"},
		{"example-infra", "xcode-27", "hosted runner label"},
		{"example-infra", "blacksmith-2vcpu-ubuntu-2404", "hosted runner label"},
		{"example-infra", "HOME-CI", "distinct from the primary and waiting labels"},
		{"example-infra", "ZEROBILL-WAIT", "distinct from the primary and waiting labels"},
	} {
		t.Setenv("ZEROBILL_FALLBACK_ONLY_REPOSITORIES", tt.list)
		t.Setenv("ZEROBILL_SELF_HOSTED_FALLBACK_LABEL", tt.label)
		if _, _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("list %q with label %q returned %v, want %q", tt.list, tt.label, err, tt.want)
		}
	}
}

func TestHostedFirstEnrollment(t *testing.T) {
	const base = "owner: acme\nself_hosted_label: home-ci\nself_hosted_fallback_label: casa-infra\n"
	load := func(body string) (*Config, error) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	const pool = "hosted_first_label: zb-shared\nhosted_first_controller: /etc/zb/controller.yaml\n"
	enrolled := base + pool + "hosted_first_repositories: [app]\nhosted_job_minutes: 10\n"
	c, err := load(enrolled + "spending_blocked_providers: [github]\n")
	if err != nil || len(c.HostedFirstRepositories) != 1 || c.HostedJobMinutes != 10 || len(c.SpendingBlockedProviders) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err = load(base); err != nil || c.HostedFirstRepositories != nil || c.SpendingBlockedProviders != nil || c.HostedJobMinutes != 0 {
		t.Fatalf("enrollment must be opt-in: %+v %v", c, err)
	}
	labelled := func(label string) string {
		return base + "hosted_first_label: " + label + "\n"
	}
	for body, want := range map[string]string{
		base + "hosted_first_repositories: [app]\nhosted_job_minutes: 10\n":                                "hosted_first_label",
		base + "hosted_first_label: zb-shared\nhosted_first_repositories: [app]\nhosted_job_minutes: 10\n": "hosted_first_controller",
		base + pool + "hosted_first_repositories: [app]\n":                                                 "hosted_job_minutes",
		base + pool + "hosted_first_repositories: [app]\nhosted_job_minutes: 361\n":                        "between 1 and 360",
		labelled("HOME-CI"):       "must differ",
		labelled("Casa-Infra"):    "must differ",
		labelled("ZeroBill-Wait"): "new self-hosted label",
		labelled("ubuntu-latest"): "new self-hosted label",
		labelled("xcode-27"):      "new self-hosted label",
		labelled("Linux"):         "new self-hosted label",
		labelled("zb-shared") + "self_hosted_name_prefix: studio-\n":                                                      "listeners",
		labelled("zb-shared") + "self_hosted_fallback_name_prefix: casa-zb-1\n":                                           "listeners",
		base + "spending_blocked_providers: [self-hosted]\n":                                                              "github and blacksmith",
		base + pool + "hosted_first_repositories: [infra]\nfallback_only_repositories: [Infra]\nhosted_job_minutes: 10\n": "cannot appear in both",
		base + pool + "hosted_first_repositories: [vm]\nhosted_only_repositories: [vm]\nhosted_job_minutes: 10\n":         "cannot appear in both",
		base + pool + "hosted_first_repositories: [acme/app]\nhosted_job_minutes: 10\n":                                   "repository names",
	} {
		if _, err := load(body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", body, err, want)
		}
	}
	for name, value := range map[string]string{
		"ZEROBILL_OWNER": "acme", "ZEROBILL_SELF_HOSTED_LABEL": "home-ci", "ZEROBILL_HOSTED_FIRST_REPOSITORIES": "app, api",
		"ZEROBILL_SPENDING_BLOCKED_PROVIDERS": "github,blacksmith", "ZEROBILL_HOSTED_JOB_MINUTES": "7",
		"ZEROBILL_HOSTED_FIRST_LABEL": "zb-shared", "ZEROBILL_HOSTED_FIRST_CONTROLLER": "/etc/zb/controller.yaml",
	} {
		t.Setenv(name, value)
	}
	env, _, err := FromEnv()
	if err != nil || len(env.HostedFirstRepositories) != 2 || len(env.SpendingBlockedProviders) != 2 || env.HostedJobMinutes != 7 {
		t.Fatalf("%+v %v", env, err)
	}
	created := filepath.Join(t.TempDir(), "config.yaml")
	if err := Create(created, *env); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(created); err != nil || got.HostedFirstLabel != "zb-shared" || got.HostedFirstController != env.HostedFirstController || got.HostedJobMinutes != 7 || len(got.HostedFirstRepositories) != 2 || len(got.SpendingBlockedProviders) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
}
