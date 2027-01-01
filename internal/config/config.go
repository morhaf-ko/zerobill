// Package config loads zerobill's configuration.
package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
	"gopkg.in/yaml.v3"
)

const (
	DefaultGitHubReservePercent     = 5
	DefaultBlacksmithReservePercent = 0
	DefaultAlertRemainingPercent    = 20
	DefaultCheckInterval            = 5 * time.Minute
	DefaultQueueTimeout             = 2 * time.Minute
	// MaxHostedJobMinutes is GitHub's default job timeout.
	MaxHostedJobMinutes = 360
	// WaitingLabel must never be assigned to a runner; it queues jobs without selecting paid capacity.
	WaitingLabel = "zerobill-wait"
)

// Config selects available capacity and the controller's checking and warning thresholds.
type Config struct {
	Owner                    string   `yaml:"owner"`
	HostedOnlyRepositories   []string `yaml:"hosted_only_repositories,omitempty"`
	FallbackOnlyRepositories []string `yaml:"fallback_only_repositories,omitempty"`
	// Hosted-first repositories spend confirmed free hosted minutes before the
	// shared self-hosted label. Nothing changes for a repository that is not listed.
	HostedFirstRepositories []string `yaml:"hosted_first_repositories,omitempty"`
	// HostedFirstLabel is the dynamic pool's own label, where enrolled jobs wait
	// once hosted minutes run out. HostedFirstController is the controller config
	// that enrolls those repositories.
	HostedFirstLabel      string `yaml:"hosted_first_label,omitempty"`
	HostedFirstController string `yaml:"hosted_first_controller,omitempty"`
	// SpendingBlockedProviders are the hosted providers the operator confirmed reject paid usage.
	SpendingBlockedProviders []string `yaml:"spending_blocked_providers,omitempty"`
	// HostedJobMinutes is claimed for each unfinished hosted job; zero is unset.
	HostedJobMinutes     int    `yaml:"hosted_job_minutes,omitempty"`
	SelfHostedLabel      string `yaml:"self_hosted_label,omitempty"`
	SelfHostedNamePrefix string `yaml:"self_hosted_name_prefix,omitempty"`
	SelfHostedOnDemand   bool   `yaml:"self_hosted_on_demand,omitempty"`
	// The fallback pool serves pinned CI routes and shared routes with no other free capacity.
	SelfHostedFallbackLabel      string        `yaml:"self_hosted_fallback_label,omitempty"`
	SelfHostedFallbackNamePrefix string        `yaml:"self_hosted_fallback_name_prefix,omitempty"`
	Blacksmith                   bool          `yaml:"blacksmith,omitempty"`
	GitHubReservePercent         int           `yaml:"github_reserve_percent"`
	BlacksmithReservePercent     int           `yaml:"blacksmith_reserve_percent"`
	AlertRemainingPercent        int           `yaml:"alert_remaining_percent"`
	CheckInterval                time.Duration `yaml:"check_interval"`
	QueueTimeout                 time.Duration `yaml:"queue_timeout"`
	Notify                       string        `yaml:"notify,omitempty"`
}

func Defaults() Config {
	return Config{GitHubReservePercent: DefaultGitHubReservePercent, BlacksmithReservePercent: DefaultBlacksmithReservePercent,
		AlertRemainingPercent: DefaultAlertRemainingPercent,
		CheckInterval:         DefaultCheckInterval, QueueTimeout: DefaultQueueTimeout}
}

// Path returns the config file: $XDG_CONFIG_HOME/zerobill/config.yaml, else
// ~/.config/zerobill/config.yaml on every platform, as the GitHub CLI does.
func Path() (string, error) {
	return xdg("XDG_CONFIG_HOME", ".config", "config.yaml")
}

// StateDir returns $XDG_STATE_HOME/zerobill, else ~/.local/state/zerobill.
func StateDir() (string, error) {
	return xdg("XDG_STATE_HOME", filepath.Join(".local", "state"), "")
}

func xdg(env, fallback, file string) (string, error) {
	base := os.Getenv(env)
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, fallback)
	}
	return filepath.Join(base, "zerobill", file), nil
}

// Load reads and checks the config at path.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no config at %s; run zerobill init", path)
	}
	if err != nil {
		return nil, err
	}
	c := Defaults()
	var file struct {
		Owner                    string        `yaml:"owner"`
		HostedOnlyRepositories   []string      `yaml:"hosted_only_repositories"`
		FallbackOnlyRepositories []string      `yaml:"fallback_only_repositories"`
		HostedFirstRepositories  []string      `yaml:"hosted_first_repositories"`
		HostedFirstLabel         string        `yaml:"hosted_first_label"`
		HostedFirstController    string        `yaml:"hosted_first_controller"`
		SpendingBlockedProviders []string      `yaml:"spending_blocked_providers"`
		HostedJobMinutes         int           `yaml:"hosted_job_minutes"`
		SelfHostedLabel          string        `yaml:"self_hosted_label"`
		SelfHostedNamePrefix     string        `yaml:"self_hosted_name_prefix"`
		SelfHostedOnDemand       bool          `yaml:"self_hosted_on_demand"`
		FallbackLabel            string        `yaml:"self_hosted_fallback_label"`
		FallbackNamePrefix       string        `yaml:"self_hosted_fallback_name_prefix"`
		Blacksmith               bool          `yaml:"blacksmith"`
		Notify                   string        `yaml:"notify"`
		ReservePercent           yaml.Node     `yaml:"reserve_percent"`
		GitHubReservePercent     yaml.Node     `yaml:"github_reserve_percent"`
		BlacksmithReservePercent yaml.Node     `yaml:"blacksmith_reserve_percent"`
		AlertRemainingPercent    yaml.Node     `yaml:"alert_remaining_percent"`
		CheckInterval            time.Duration `yaml:"check_interval"`
		QueueTimeout             time.Duration `yaml:"queue_timeout"`
	}
	file.CheckInterval, file.QueueTimeout = c.CheckInterval, c.QueueTimeout
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&file); err != nil {
		if strings.Contains(err.Error(), "field runner not found") {
			return nil, fmt.Errorf("%s: rename runner to self_hosted_label; it identifies your optional self-hosted GitHub Actions runners", path)
		}
		return nil, fmt.Errorf("%s: %w; see examples/config.yaml for supported settings", path, err)
	}
	c.Owner, c.SelfHostedLabel, c.Blacksmith, c.Notify = file.Owner, file.SelfHostedLabel, file.Blacksmith, file.Notify
	c.CheckInterval, c.QueueTimeout = file.CheckInterval, file.QueueTimeout
	c.HostedOnlyRepositories = file.HostedOnlyRepositories
	c.FallbackOnlyRepositories = file.FallbackOnlyRepositories
	c.HostedFirstRepositories = file.HostedFirstRepositories
	c.HostedFirstLabel, c.HostedFirstController = file.HostedFirstLabel, file.HostedFirstController
	c.SpendingBlockedProviders, c.HostedJobMinutes = file.SpendingBlockedProviders, file.HostedJobMinutes
	c.SelfHostedNamePrefix = file.SelfHostedNamePrefix
	c.SelfHostedOnDemand = file.SelfHostedOnDemand
	c.SelfHostedFallbackLabel, c.SelfHostedFallbackNamePrefix = file.FallbackLabel, file.FallbackNamePrefix
	for _, field := range []struct {
		name    string
		node    yaml.Node
		targets []*int
	}{
		{"reserve_percent", file.ReservePercent, []*int{&c.GitHubReservePercent, &c.BlacksmithReservePercent}},
		{"github_reserve_percent", file.GitHubReservePercent, []*int{&c.GitHubReservePercent}},
		{"blacksmith_reserve_percent", file.BlacksmithReservePercent, []*int{&c.BlacksmithReservePercent}},
		{"alert_remaining_percent", file.AlertRemainingPercent, []*int{&c.AlertRemainingPercent}},
	} {
		if field.node.Kind == 0 {
			continue
		}
		var n int
		if field.node.Tag != "!!int" || field.node.Decode(&n) != nil || !validPercent(n) {
			return nil, fmt.Errorf("%s: %s must be an integer between 0 and 99", path, field.name)
		}
		for _, target := range field.targets {
			*target = n
		}
	}

	if err := c.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// FromEnv reads ZEROBILL_* settings for containers and reports false when
// ZEROBILL_OWNER is unset.
func FromEnv() (*Config, bool, error) {
	c := Defaults()
	c.Owner, c.SelfHostedLabel, c.Notify = os.Getenv("ZEROBILL_OWNER"), os.Getenv("ZEROBILL_SELF_HOSTED_LABEL"), os.Getenv("ZEROBILL_NOTIFY")
	if c.Owner == "" {
		return nil, false, nil
	}
	c.SelfHostedNamePrefix = os.Getenv("ZEROBILL_SELF_HOSTED_NAME_PREFIX")
	c.SelfHostedFallbackLabel = os.Getenv("ZEROBILL_SELF_HOSTED_FALLBACK_LABEL")
	c.SelfHostedFallbackNamePrefix = os.Getenv("ZEROBILL_SELF_HOSTED_FALLBACK_NAME_PREFIX")
	c.HostedOnlyRepositories = repositoryList(os.Getenv("ZEROBILL_HOSTED_ONLY_REPOSITORIES"))
	c.FallbackOnlyRepositories = repositoryList(os.Getenv("ZEROBILL_FALLBACK_ONLY_REPOSITORIES"))
	c.HostedFirstRepositories = repositoryList(os.Getenv("ZEROBILL_HOSTED_FIRST_REPOSITORIES"))
	c.HostedFirstLabel = os.Getenv("ZEROBILL_HOSTED_FIRST_LABEL")
	c.HostedFirstController = os.Getenv("ZEROBILL_HOSTED_FIRST_CONTROLLER")
	c.SpendingBlockedProviders = repositoryList(os.Getenv("ZEROBILL_SPENDING_BLOCKED_PROVIDERS"))
	if v := os.Getenv("ZEROBILL_HOSTED_JOB_MINUTES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, true, errors.New("ZEROBILL_HOSTED_JOB_MINUTES must be a whole number of minutes")
		}
		c.HostedJobMinutes = n
	}
	if os.Getenv("ZEROBILL_RUNNER") != "" {
		return nil, true, errors.New("rename ZEROBILL_RUNNER to ZEROBILL_SELF_HOSTED_LABEL")
	}
	for name, value := range map[string]*time.Duration{"ZEROBILL_CHECK_INTERVAL": &c.CheckInterval, "ZEROBILL_QUEUE_TIMEOUT": &c.QueueTimeout} {
		if v := os.Getenv(name); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil {
				return nil, true, fmt.Errorf("%s: use a duration such as 1m or 5m", name)
			}
			*value = d
		}
	}
	for _, field := range []struct {
		name    string
		targets []*int
	}{
		{"ZEROBILL_RESERVE_PERCENT", []*int{&c.GitHubReservePercent, &c.BlacksmithReservePercent}},
		{"ZEROBILL_GITHUB_RESERVE_PERCENT", []*int{&c.GitHubReservePercent}},
		{"ZEROBILL_BLACKSMITH_RESERVE_PERCENT", []*int{&c.BlacksmithReservePercent}},
		{"ZEROBILL_ALERT_REMAINING_PERCENT", []*int{&c.AlertRemainingPercent}},
	} {
		v := os.Getenv(field.name)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || !validPercent(n) {
			return nil, true, fmt.Errorf("%s must be an integer between 0 and 99", field.name)
		}
		for _, target := range field.targets {
			*target = n
		}
	}
	for _, setting := range []struct {
		name  string
		value *bool
	}{
		{"ZEROBILL_BLACKSMITH", &c.Blacksmith},
		{"ZEROBILL_SELF_HOSTED_ON_DEMAND", &c.SelfHostedOnDemand},
	} {
		switch v := os.Getenv(setting.name); v {
		case "", "false":
		case "true":
			*setting.value = true
		default:
			return nil, true, fmt.Errorf("%s is %q; use true or false", setting.name, v)
		}
	}
	if err := c.check(); err != nil {
		return nil, true, fmt.Errorf("environment: %w", err)
	}
	return &c, true, nil
}

func repositoryList(raw string) []string {
	if raw == "" {
		return nil
	}
	names := strings.Split(raw, ",")
	for i, name := range names {
		names[i] = strings.TrimSpace(name)
	}
	return names
}

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// HostedRunnerLabel reports whether a runs-on label selects a hosted runner.
func HostedRunnerLabel(label string) bool { return hostedRunnerLabel.MatchString(label) }

// Hosted runner labels and their versioned variants resolve through runs-on
// even when ZeroBill has no usable hosted capacity.
var hostedRunnerLabel = regexp.MustCompile(`(?i)^(?:` +
	`ubuntu-(?:latest|slim|[0-9]{2}\.[0-9]{2}(?:-arm)?)|` +
	`windows-(?:latest|[0-9]{2,4}(?:-vs[0-9]{4})?(?:-arm)?)|` +
	`ubuntu-latest-(?:4|8|16)-cores|windows-latest-8-cores|` +
	`macos-(?:latest|[0-9]+)(?:-intel|-large|-xlarge)?|` +
	`xcode-[0-9]+(?:\.[0-9]+)*(?:-xlarge)?|` +
	`blacksmith-[0-9]+vcpu-.+)$`)

func (c *Config) check() error {
	if c.Owner == "" {
		return errors.New("owner is required")
	}
	if len(c.FallbackOnlyRepositories) != 0 {
		label := strings.TrimSpace(c.SelfHostedFallbackLabel)
		switch {
		case label == "":
			return errors.New("fallback_only_repositories needs self_hosted_fallback_label")
		case hostedRunnerLabel.MatchString(label):
			return errors.New("fallback_only_repositories needs a self-hosted fallback label, not a hosted runner label")
		case strings.EqualFold(label, c.SelfHostedLabel), strings.EqualFold(label, WaitingLabel):
			return errors.New("fallback_only_repositories needs a label distinct from the primary and waiting labels")
		}
	}
	if len(c.HostedFirstRepositories) != 0 {
		switch {
		case c.HostedFirstLabel == "":
			return errors.New("hosted_first_repositories needs hosted_first_label, a new label only the controller's listeners carry")
		case c.HostedFirstController == "":
			return errors.New("hosted_first_repositories needs hosted_first_controller, the path of the controller config that enrolls them")
		case c.HostedJobMinutes == 0:
			return errors.New("hosted_first_repositories needs hosted_job_minutes, the minutes to claim for each unfinished hosted job")
		}
	}
	if err := c.checkSharedLabel(); err != nil {
		return err
	}
	if c.HostedJobMinutes < 0 || c.HostedJobMinutes > MaxHostedJobMinutes {
		return fmt.Errorf("hosted_job_minutes must be between 1 and %d", MaxHostedJobMinutes)
	}
	for _, name := range c.SpendingBlockedProviders {
		if name != "github" && name != "blacksmith" {
			return fmt.Errorf("spending_blocked_providers accepts github and blacksmith, not %q", name)
		}
	}
	seen := map[string]string{}
	for _, list := range []struct {
		setting string
		names   []string
	}{
		{"hosted_only_repositories", c.HostedOnlyRepositories},
		{"fallback_only_repositories", c.FallbackOnlyRepositories},
		{"hosted_first_repositories", c.HostedFirstRepositories},
	} {
		for _, name := range list.names {
			lower := strings.ToLower(name)
			previous := seen[lower]
			if !repositoryName.MatchString(name) || name == "." || name == ".." || previous == list.setting {
				return fmt.Errorf("%s must contain unique repository names under the configured owner: %q", list.setting, name)
			}
			if previous != "" {
				return fmt.Errorf("%q cannot appear in both %s and %s", name, previous, list.setting)
			}
			seen[lower] = list.setting
		}
	}
	if !validPercent(c.GitHubReservePercent) {
		return errors.New("github_reserve_percent must be an integer between 0 and 99")
	}
	if !validPercent(c.BlacksmithReservePercent) {
		return errors.New("blacksmith_reserve_percent must be an integer between 0 and 99")
	}
	if !validPercent(c.AlertRemainingPercent) {
		return errors.New("alert_remaining_percent must be an integer between 0 and 99; zero disables warnings")
	}
	if c.SelfHostedLabel == WaitingLabel {
		return fmt.Errorf("self_hosted_label cannot be %s; this label is reserved for waiting jobs", WaitingLabel)
	}
	switch c.SelfHostedFallbackLabel {
	case "":
		if c.SelfHostedFallbackNamePrefix != "" {
			return errors.New("self_hosted_fallback_name_prefix needs self_hosted_fallback_label")
		}
	case WaitingLabel:
		return fmt.Errorf("self_hosted_fallback_label cannot be %s; this label is reserved for waiting jobs", WaitingLabel)
	case c.SelfHostedLabel:
		return errors.New("self_hosted_fallback_label must differ from self_hosted_label")
	}
	// A runner matching both pools would make one look online when only the other is.
	if a, b := c.SelfHostedNamePrefix, c.SelfHostedFallbackNamePrefix; a != "" && b != "" && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a)) {
		return errors.New("self_hosted_name_prefix and self_hosted_fallback_name_prefix must not overlap")
	}
	for _, field := range []struct {
		name  string
		value time.Duration
	}{
		{"check_interval", c.CheckInterval}, {"queue_timeout", c.QueueTimeout},
	} {
		if field.value < time.Minute || field.value > time.Hour {
			return fmt.Errorf("%s must be a duration between 1m and 1h", field.name)
		}
	}
	if u, err := url.Parse(c.Notify); c.Notify != "" && (err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "") {
		return errors.New("notify must be an http or https URL")
	}
	return nil
}

var labelName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// SharedLabel reports whether label can name the dynamic pool: a new self-hosted
// label, not one that hosted runners, every self-hosted runner or waiting jobs use.
func SharedLabel(label string) bool {
	l := strings.ToLower(label)
	return labelName.MatchString(label) && l != WaitingLabel &&
		!slices.Contains([]string{"self-hosted", "linux", "x64", "arm64"}, l) &&
		!slices.ContainsFunc([]string{"ubuntu-", "windows-", "macos-", "blacksmith-"}, func(p string) bool { return strings.HasPrefix(l, p) })
}

// The controller names its listeners studio-zb-N and casa-zb-N.
var listenerNames = []string{"studio-zb-", "casa-zb-"}

// checkSharedLabel keeps the dynamic pool apart from the existing ones. A job
// from another route, or a listener counted as another pool's runner, would mix them.
func (c *Config) checkSharedLabel() error {
	label := c.HostedFirstLabel
	if label == "" {
		return nil
	}
	if !SharedLabel(label) || hostedRunnerLabel.MatchString(label) {
		return errors.New("hosted_first_label must be a new self-hosted label, not a hosted, default or waiting label")
	}
	if strings.EqualFold(label, strings.TrimSpace(c.SelfHostedLabel)) || strings.EqualFold(label, strings.TrimSpace(c.SelfHostedFallbackLabel)) {
		return errors.New("hosted_first_label must differ from self_hosted_label and self_hosted_fallback_label")
	}
	for _, prefix := range []string{c.SelfHostedNamePrefix, c.SelfHostedFallbackNamePrefix} {
		if prefix != "" && slices.ContainsFunc(listenerNames, func(n string) bool { return strings.HasPrefix(n, prefix) || strings.HasPrefix(prefix, n) }) {
			return fmt.Errorf("runner name prefix %q matches the controller's listeners, which would count as that pool", prefix)
		}
	}
	return nil
}

func validPercent(n int) bool { return n >= 0 && n <= 99 }

// Create writes a validated config without replacing an existing file or symlink.
func Create(path string, c Config) error {
	if err := c.check(); err != nil {
		return err
	}
	var b bytes.Buffer
	raw, err := yaml.Marshal(map[string]string{"owner": c.Owner})
	if err != nil {
		return err
	}
	b.Write(raw)
	for _, field := range []struct {
		name      string
		value     any
		commented bool
		help      string
	}{
		{"self_hosted_label", defaultExample(c.SelfHostedLabel, "home-ci"), c.SelfHostedLabel == "", "Optional self-hosted GitHub Actions label. Find it in Settings > Actions > Runners.\nOnly include machines you want used automatically. Omit without your own runners."},
		{"self_hosted_name_prefix", defaultExample(c.SelfHostedNamePrefix, "home-ci-runner-"), c.SelfHostedNamePrefix == "", "Optional runner name prefix for the self-hosted label, such as an ARC scale set."},
		{"self_hosted_on_demand", c.SelfHostedOnDemand, !c.SelfHostedOnDemand, "Allow an empty pool that provisions runners per job."},
		{"self_hosted_fallback_label", defaultExample(c.SelfHostedFallbackLabel, "spare-ci"), c.SelfHostedFallbackLabel == "", "Optional second self-hosted label, used by fallback-only repositories or when the shared route has no other free capacity."},
		{"self_hosted_fallback_name_prefix", defaultExample(c.SelfHostedFallbackNamePrefix, "spare-ci-runner-"), c.SelfHostedFallbackNamePrefix == "", "Optional runner name prefix for the fallback label."},
		{"blacksmith", c.Blacksmith, !c.Blacksmith, "Enable only after installing the Blacksmith GitHub App."},
		{"hosted_only_repositories", repositoryExample(c.HostedOnlyRepositories, "example-app"), len(c.HostedOnlyRepositories) == 0, "Private repositories that restrict CI_RUNNER to hosted VMs. Use names without the owner."},
		{"fallback_only_repositories", repositoryExample(c.FallbackOnlyRepositories, "example-infra"), len(c.FallbackOnlyRepositories) == 0, "Private repositories that restrict CI_RUNNER to the fallback label. Use names without the owner."},
		{"hosted_first_repositories", repositoryExample(c.HostedFirstRepositories, "example-service"), len(c.HostedFirstRepositories) == 0, "Private Linux repositories whose CI_RUNNER spends confirmed free hosted minutes first, then waits on hosted_first_label."},
		{"hosted_first_label", defaultExample(c.HostedFirstLabel, "zerobill-shared"), c.HostedFirstLabel == "", "The dynamic-capacity controller's label. No other runner or route may use it. Required with hosted_first_repositories."},
		{"hosted_first_controller", defaultExample(c.HostedFirstController, "/etc/zerobill-controller/controller.yaml"), c.HostedFirstController == "", "The controller config that enrolls those repositories. See docs/controller.md. Required with hosted_first_repositories."},
		{"spending_blocked_providers", repositoryExample(c.SpendingBlockedProviders, "github"), len(c.SpendingBlockedProviders) == 0, "Hosted providers you confirmed reject paid usage. Hosted-first repositories use no other hosted provider."},
		{"hosted_job_minutes", cmp.Or(c.HostedJobMinutes, 10), c.HostedJobMinutes == 0, "Minutes claimed for each unfinished hosted job. Required with hosted_first_repositories."},
		{"github_reserve_percent", c.GitHubReservePercent, c.GitHubReservePercent == DefaultGitHubReservePercent, "Percentage of the GitHub Actions allowance to keep in reserve. Zero uses the full allowance.\nKeep a reserve, such as 5, unless a GitHub budget blocks paid usage. Unset means 5."},
		{"blacksmith_reserve_percent", c.BlacksmithReservePercent, c.BlacksmithReservePercent == DefaultBlacksmithReservePercent, "Percentage of the Blacksmith allowance to keep in reserve. Zero uses the full allowance."},
		{"alert_remaining_percent", c.AlertRemainingPercent, c.AlertRemainingPercent == DefaultAlertRemainingPercent, "Warn at this percentage of the full allowance remaining. Zero disables warnings.\nChoose a value above the reserves of enabled providers for advance notice."},
		{"check_interval", c.CheckInterval.String(), c.CheckInterval == DefaultCheckInterval, "Check runner availability and usage this often. Shorter intervals use more GitHub API requests."},
		{"queue_timeout", c.QueueTimeout.String(), c.QueueTimeout == DefaultQueueTimeout, "Treat self-hosted capacity as unavailable after a job waits this long."},
		{"notify", defaultExample(c.Notify, "https://ntfy.sh/your-topic"), c.Notify == "", "Optional routing-change and low-capacity alerts: ntfy, Discord or Slack webhook."},
	} {
		fmt.Fprintf(&b, "\n# %s\n", strings.ReplaceAll(field.help, "\n", "\n# "))
		raw, err := yaml.Marshal(map[string]any{field.name: field.value})
		if err != nil {
			return err
		}
		for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
			if field.commented {
				b.WriteString("# ")
			}
			fmt.Fprintln(&b, line)
		}
	}
	return atomicfile.Create(path, b.Bytes())
}

func defaultExample(value, example string) string {
	if value == "" {
		return example
	}
	return value
}

func repositoryExample(names []string, example string) []string {
	if len(names) == 0 {
		return []string{example}
	}
	return names
}
