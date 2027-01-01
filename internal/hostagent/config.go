package hostagent

import (
	"bytes"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/controller"
	"github.com/morhaf-ko/zerobill/internal/demand"
	"github.com/morhaf-ko/zerobill/internal/dispatch"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/registration"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
	"gopkg.in/yaml.v3"
)

// The files a host keeps in its state directory.
const (
	ledgerFile    = "ledger.json"  // the supervisor's commitments
	slotsFile     = "slots.json"   // the guest driver's slot record
	runnersFile   = "runners.json" // the registrar's record
	heartbeatFile = "heartbeat"    // written by the watchdog process
	drainFile     = "drain.sock"   // where a local launcher drains the host
)

const (
	maxSlots  = 3 // the supervisor's Linux cap
	maxOwners = 2
	// Casa's two slots share 5120 MiB, and one of them runs infrastructure that
	// no supervisor accounts for. The pilot therefore manages one slot and takes
	// at most half.
	casaShareMiB = 2560
)

type file struct {
	Enabled               bool               `yaml:"enabled"`
	StartGuests           bool               `yaml:"start_guests"`
	Host                  string             `yaml:"host"`
	Controller            string             `yaml:"controller"`
	ControllerCertificate string             `yaml:"controller_certificate"`
	Certificate           string             `yaml:"certificate"`
	Key                   string             `yaml:"key"`
	State                 string             `yaml:"state"`
	LauncherPublicKey     string             `yaml:"launcher_public_key"`
	Label                 string             `yaml:"label"`
	Profile               string             `yaml:"profile"`
	CredentialDir         string             `yaml:"credential_dir"`
	Owners                []fileOwner        `yaml:"owners"`
	Profiles              map[string]profile `yaml:"profiles"`
	Slots                 []fileSlot         `yaml:"slots"`
	Systemctl             string             `yaml:"systemctl"`
	UserUnits             bool               `yaml:"user_units"`
	Tart                  *linuxhost.Tart    `yaml:"tart"`
	Limactl               string             `yaml:"limactl"`
	LimaBase              string             `yaml:"lima_base"`
	SharedMiB             int                `yaml:"shared_mib"`
	Conservative          bool               `yaml:"conservative_accounting"`
	AdditionalBackground  *backgroundVM      `yaml:"additional_background_vm"`
	Background            *backgroundVM      `yaml:"background_vm"`
	Calibration           calibration        `yaml:"calibration"`
}

type fileOwner struct {
	controller.Enrollment `yaml:",inline"`
	SigningPublicKey      string `yaml:"signing_public_key"`
}

type profile struct {
	MemoryMiB    int `yaml:"memory_mib"`
	CPUs         int `yaml:"cpus"`
	OverheadMiB  int `yaml:"overhead_mib"`
	OverheadCPUs int `yaml:"overhead_cpus"`
}

type fileSlot struct {
	Profile  string `yaml:"profile"`
	Unit     string `yaml:"unit"`
	Instance string `yaml:"instance"`
	Control  string `yaml:"control"`
}

type limits struct {
	Elevated float64 `yaml:"elevated"`
	Severe   float64 `yaml:"severe"`
}

// backgroundVM is hostmeter.BackgroundVM as the file spells it.
type backgroundVM struct {
	Name         string `yaml:"name"`
	LimaHome     string `yaml:"lima_home"`
	Autostart    string `yaml:"autostart"`
	NoAutostart  bool   `yaml:"no_autostart"`
	CPUs         int    `yaml:"cpus"`
	MemoryMiB    int    `yaml:"memory_mib"`
	OverheadMiB  int    `yaml:"overhead_mib"`
	OverheadCPUs int    `yaml:"overhead_cpus"`
	Device       uint64 `yaml:"disk_device"`
	Inode        uint64 `yaml:"disk_inode"`
}

// calibration holds what the operator measured on this host.
type calibration struct {
	OSMarginMiB       int           `yaml:"os_margin_mib"`
	ServiceURL        string        `yaml:"service_url"`
	ServiceLimit      time.Duration `yaml:"service_limit"`
	ServiceRecover    time.Duration `yaml:"service_recover"`
	Horizon           time.Duration `yaml:"horizon"`
	DeclaredGrowthMiB int           `yaml:"declared_growth_mib"`
	MemoryStall       limits        `yaml:"memory_stall"`
	IOStall           limits        `yaml:"io_stall"`
	DiskMBps          limits        `yaml:"disk_mbps"`
}

// Config is one host's config file. Load has read nothing it names.
type Config struct {
	path string
	f    file
}

// Load reads the config at path, refuses one that does not opt in and checks the
// state directory. It reads no key or certificate, which the watchdog never
// needs.
func Load(path string) (*Config, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := controller.ReadFile(path, 0o022)
	if err != nil {
		return nil, err
	}
	c := &Config{path: path}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c.f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return nil, fmt.Errorf("%s: only one YAML document is allowed", path)
	}
	if !c.f.Enabled {
		return nil, fmt.Errorf("%s: the host agent is disabled; set enabled: true to opt in", path)
	}
	if err := privateDir(c.f.State, ledgerFile, slotsFile, runnersFile, heartbeatFile); err != nil {
		return nil, fmt.Errorf("%s: state: %w", path, err)
	}
	return c, nil
}

func (c *Config) state(name string) string { return filepath.Join(c.f.State, name) }

// privateDir requires a directory only this user can enter, in which no named
// file leads elsewhere or could be written by another user.
func privateDir(dir string, names ...string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("%q must be a clean absolute path", dir)
	}
	for _, name := range names {
		if err := controller.StatePath(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s must have mode 0700", dir)
	}
	return nil
}

// host is one checked config with its certificates and keys loaded.
type host struct {
	own        tls.Certificate
	controller *x509.Certificate
	supervisor supervisor.Config
	driver     Driver // lacks the state files, meter and command runner
	meter      *hostmeter.Meter
}

// check loads every file the config names and rejects anything incomplete or
// unsafe. It contacts nothing and changes nothing.
func (c *Config) check(p Platform) (*host, error) {
	h := &host{}
	if err := c.load(p, h); err != nil {
		return nil, fmt.Errorf("%s: %w", c.path, err)
	}
	return h, nil
}

func (c *Config) load(p Platform, h *host) error {
	f, cal := c.f, c.f.Calibration
	switch {
	case f.Host != dispatch.Studio && f.Host != dispatch.Casa:
		return fmt.Errorf("host must be %s or %s", dispatch.Studio, dispatch.Casa)
	case len(f.Owners) == 0 || len(f.Owners) > maxOwners:
		return fmt.Errorf("owners must list one to %d owners", maxOwners)
	case len(f.Slots) == 0 || len(f.Slots) > maxSlots:
		return fmt.Errorf("slots must list one to %d slots", maxSlots)
	case f.SharedMiB < 0:
		return errors.New("shared_mib must not be negative")
	case f.Conservative && (f.Host != dispatch.Studio || f.SharedMiB != 0):
		return fmt.Errorf("conservative_accounting is only for %s, without shared_mib", dispatch.Studio)
	case f.Host == dispatch.Casa && len(f.Slots) != 1:
		return fmt.Errorf("%s must list exactly one slot, beside the unmanaged infrastructure slot", dispatch.Casa)
	case f.Host == dispatch.Casa && (f.SharedMiB == 0 || f.SharedMiB > casaShareMiB):
		return fmt.Errorf("%s needs shared_mib between 1 and %d, half the ceiling of its two slots", dispatch.Casa, casaShareMiB)
	case cal.OSMarginMiB <= 0:
		return errors.New("calibration: os_margin_mib is required")
	case cal.ServiceRecover <= 0 || cal.ServiceLimit < cal.ServiceRecover:
		return errors.New("calibration: service_recover and a service_limit no lower than it are required")
	case f.Profile == "":
		return errors.New("profile is required: the one size the shared label's jobs get")
	}
	if err := controller.CheckLabel(f.Label); err != nil {
		return err
	}
	if err := controller.PrivateAddress(f.Controller); err != nil {
		return fmt.Errorf("controller: %w", err)
	}
	if u, err := url.Parse(cal.ServiceURL); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil {
		return errors.New("calibration: service_url must be an http or https URL without credentials")
	} else if err := controller.PrivateAddress(u.Host); err != nil {
		return fmt.Errorf("calibration: service_url: %w", err)
	}

	h.supervisor = supervisor.Config{Host: f.Host, Owners: map[int64]supervisor.Owner{}, Profiles: map[string]supervisor.Profile{},
		Linux: len(f.Slots), SharedMiB: f.SharedMiB, OSMarginMiB: cal.OSMarginMiB,
		ServiceLimit: cal.ServiceLimit, ServiceRecover: cal.ServiceRecover, ConservativeAccounting: f.Conservative}
	for name, pr := range f.Profiles {
		if name == "" || pr.MemoryMiB <= 0 || pr.CPUs <= 0 || pr.OverheadMiB <= 0 || pr.OverheadCPUs < 0 {
			return fmt.Errorf("profile %q needs memory_mib, cpus and a measured overhead_mib", name)
		}
		// Subtracting cannot overflow, as adding two large values would.
		if f.Host == dispatch.Casa && pr.MemoryMiB > f.SharedMiB-pr.OverheadMiB {
			return fmt.Errorf("profile %q with its overhead exceeds shared_mib", name)
		}
		h.supervisor.Profiles[name] = supervisor.Profile{RAMMiB: pr.MemoryMiB, CPUs: pr.CPUs,
			OverheadMiB: pr.OverheadMiB, OverheadCPUs: pr.OverheadCPUs}
	}
	guests := &h.driver.Guests
	// Only Tart rechecks the background VM at handoff.
	*guests = linuxhost.Config{Enabled: f.Background == nil || f.Tart != nil, Host: f.Host, Repos: map[int64][]int64{},
		Systemctl: f.Systemctl, UserUnits: f.UserUnits, Tart: f.Tart, Limactl: f.Limactl, LimaBase: f.LimaBase}
	var credentials []string // the files unit slots take registrations from
	var instances bool
	for _, s := range f.Slots {
		pr, ok := f.Profiles[s.Profile]
		switch {
		case !ok:
			return fmt.Errorf("slot %q names no configured profile", s.Unit+s.Instance)
		case s.Profile != f.Profile:
			// No runner is registered for any other size, so the slot could only
			// boot guests that never listen.
			return fmt.Errorf("slot %q has profile %q, but runners are registered for %q only", s.Unit+s.Instance, s.Profile, f.Profile)
		}
		guests.Slots = append(guests.Slots, linuxhost.Slot{Profile: s.Profile, MemoryMiB: pr.MemoryMiB, CPUs: pr.CPUs,
			Unit: s.Unit, Instance: s.Instance, Control: s.Control})
		if s.Unit != "" {
			credentials = append(credentials, s.Unit+".jit")
		}
		instances = instances || s.Instance != ""
	}
	if len(credentials) > 0 {
		if err := privateDir(f.CredentialDir, credentials...); err != nil {
			return fmt.Errorf("credential_dir: %w", err)
		}
		guests.CredentialDir = f.CredentialDir
	}
	if instances {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		// Where Lima writes its per-user autostart and system daemon entries.
		guests.AutostartDirs = []string{filepath.Join(home, "Library", "LaunchAgents"), "/Library/LaunchDaemons"}
	}

	if err := c.identities(h, time.Now()); err != nil {
		return err
	}

	readers := p.readers()
	readers.Probe = hostmeter.HTTPProbe(cal.ServiceURL)
	var err error
	h.meter, err = hostmeter.New(hostmeter.Config{OS: p.os(), Slots: guests.Slots, Systemctl: f.Systemctl,
		UserUnits: f.UserUnits, Tart: f.Tart, Limactl: f.Limactl, LimaBase: f.LimaBase, Heartbeat: c.state(heartbeatFile),
		Horizon: cal.Horizon, DeclaredGrowthMiB: cal.DeclaredGrowthMiB, MemoryStall: hostmeter.Limits(cal.MemoryStall),
		IOStall: hostmeter.Limits(cal.IOStall), DiskMBps: hostmeter.Limits(cal.DiskMBps),
		ConservativeAccounting: f.Conservative, Background: (*hostmeter.BackgroundVM)(f.Background),
		AdditionalBackground: (*hostmeter.BackgroundVM)(f.AdditionalBackground)}, readers)
	if err != nil {
		return err
	}
	// The rules the driver and the supervisor open with, so that init accepts
	// nothing run would later refuse. OpenGuests turns withdrawal on, which a
	// slot's control needs, so this copy has it too.
	opened := h.driver.Guests
	opened.Withdrawal = true
	if err := opened.Validate(); err != nil {
		return err
	}
	if err := h.supervisor.Validate(); err != nil {
		return err
	}
	// Only the Tart path enforces the tested Softnet isolation.
	if f.StartGuests && f.Host != dispatch.Casa && f.Tart == nil {
		return fmt.Errorf("start_guests is only for %s or Studio with Tart", dispatch.Casa)
	}
	return nil
}

// identities loads this host's TLS identity, the controller's pinned
// certificate, the public keys of everyone who may command the host and each
// owner's GitHub credential.
func (c *Config) identities(h *host, now time.Time) error {
	f := c.f
	certPEM, cert, err := controller.ReadCertificate(f.Certificate, now)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	keyPEM, err := controller.ReadFile(f.Key, 0o077)
	if err != nil {
		return fmt.Errorf("key: %w", err)
	}
	if h.own, err = tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return fmt.Errorf("certificate and key: %w", err)
	}
	if _, h.controller, err = controller.ReadCertificate(f.ControllerCertificate, now); err != nil {
		return fmt.Errorf("controller_certificate: %w", err)
	}
	if bytes.Equal(cert.RawSubjectPublicKeyInfo, h.controller.RawSubjectPublicKeyInfo) {
		return errors.New("controller_certificate: the controller and this host need their own keys")
	}

	var keys []ed25519.PublicKey
	read := func(path string) (ed25519.PublicKey, error) {
		key, err := readPublicKey(path)
		if err == nil && slices.ContainsFunc(keys, func(k ed25519.PublicKey) bool { return k.Equal(key) }) {
			err = errors.New("every owner and the launcher need their own key")
		}
		keys = append(keys, key)
		return key, err
	}
	if f.LauncherPublicKey != "" {
		if h.supervisor.Launcher, err = read(f.LauncherPublicKey); err != nil {
			return fmt.Errorf("launcher_public_key: %w", err)
		}
	}
	// One owner's entry is what the supervisor admits, the adapter serves and the
	// registrar registers and removes, with one token for both.
	registrar := &h.driver.Registration
	*registrar = registration.Config{Host: f.Host, Withdrawal: map[int64]string{}}
	var enrolled controller.Enrollments
	for _, o := range f.Owners {
		token, scope, err := enrolled.Add(f.Label, o.Enrollment)
		if err != nil {
			return err
		}
		key, err := read(o.SigningPublicKey)
		if err != nil {
			return fmt.Errorf("owner %d: signing_public_key: %w", o.ID, err)
		}
		var repos []int64
		for _, r := range scope.Repos {
			repos = append(repos, r.ID)
		}
		h.supervisor.Owners[o.ID] = supervisor.Owner{Key: key, Repos: repos}
		h.driver.Guests.Repos[o.ID] = repos
		registrar.Owners = append(registrar.Owners, demand.Source{Scope: scope, Profile: f.Profile,
			Collector: &collect.Collector{GH: github.New(token), Owner: o.Login}})
		registrar.Withdrawal[o.ID] = token
	}
	return nil
}

func readPublicKey(path string) (ed25519.PublicKey, error) {
	raw, err := controller.ReadFile(path, 0o022)
	if err != nil {
		return nil, err
	}
	block, err := controller.OnePEM(raw, "PUBLIC KEY")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := parsed.(ed25519.PublicKey)
	if err != nil || !ok {
		return nil, fmt.Errorf("%s is not an Ed25519 public key", path)
	}
	return key, nil
}
