// Package controller runs the dynamic-capacity controller: it polls each owner's
// verified queue and offers it to the Studio and Casa supervisors over mutual
// TLS. It only reads GitHub and shares no state with periodic routing, which
// reads this config's enrollment for hosted-first repositories.
package controller

import (
	"bytes"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/dispatch"
	"gopkg.in/yaml.v3"
)

const (
	defaultPoll = 10 * time.Second
	minPoll     = 5 * time.Second
	maxPoll     = 30 * time.Second
	maxFile     = 64 << 10
	maxOwners   = 2
	// listenIPEnv is read only when the config sets listen_ip_from_env.
	listenIPEnv = "ZEROBILL_CONTROLLER_LISTEN_IP"
)

type file struct {
	Enabled         bool              `yaml:"enabled"`
	Writer          string            `yaml:"writer"`
	Listen          string            `yaml:"listen"`
	ListenIPFromEnv bool              `yaml:"listen_ip_from_env"`
	ListenPort      *uint16           `yaml:"listen_port"`
	State           string            `yaml:"state"`
	Certificate     string            `yaml:"certificate"`
	Key             string            `yaml:"key"`
	CasaOnly        bool              `yaml:"casa_only"`
	StudioOnly      bool              `yaml:"studio_only"`
	Hosts           map[string]string `yaml:"hosts"`
	Label           string            `yaml:"label"`
	Profile         string            `yaml:"profile"`
	JobMemoryMiB    int               `yaml:"job_memory_mib"`
	PollInterval    *time.Duration    `yaml:"poll_interval"`
	Freeze          bool              `yaml:"freeze"`
	Owners          []fileOwner       `yaml:"owners"`
	// BillingAccounts maps a hosted provider to the billing accounts the
	// operator confirmed, each to the one owner that may spend it on enrolled
	// routes. Only periodic routing reads it.
	BillingAccounts map[string]map[string]string `yaml:"billing_accounts"`
}

type fileOwner struct {
	Enrollment   `yaml:",inline"`
	Organization bool   `yaml:"organization"`
	SigningKey   string `yaml:"signing_key"`
}

// Controller is one checked config with its certificates, keys and credentials
// loaded.
type Controller struct {
	listen  string
	state   string
	profile string
	freeze  bool
	poll    time.Duration
	own     tls.Certificate
	hosts   map[string]*x509.Certificate
	cfg     dispatch.Config
	owners  []owner
}

type owner struct {
	id           int64
	login, token string
	org          bool
	scope        collect.QueueScope
}

var (
	loginName    = regexp.MustCompile(`^[A-Za-z0-9-]{1,39}$`)
	repoName     = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	workflowPath = regexp.MustCompile(`^\.github/workflows/[^/]+\.ya?ml$`)
	blobSHA      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	labelName    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	// Tailscale and carrier-grade NAT use this range, which is not routed publicly.
	sharedSpace = netip.MustParsePrefix("100.64.0.0/10")
)

// Load reads the config at path and every file it names, and rejects anything
// that could widen access. It contacts nothing.
func Load(path string) (*Controller, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	f, err := read(path)
	if err != nil {
		return nil, err
	}
	c, err := f.load(time.Now())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func read(path string) (file, error) {
	var f file
	raw, err := ReadFile(path, 0o022)
	if err != nil {
		return f, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return f, fmt.Errorf("%s: only one YAML document is allowed", path)
	}
	return f, nil
}

// EnrolledScope returns what the config at path enrolls for one owner, so
// periodic routing sends only those repositories to the shared label. It opens no
// key, certificate or credential and contacts nothing. Registering runners takes
// Enrollments.Add, which also reads the owner's credential.
func EnrolledScope(path, login string) (collect.QueueScope, error) {
	none := collect.QueueScope{}
	path, err := filepath.Abs(path)
	if err != nil {
		return none, err
	}
	f, err := read(path)
	if err != nil {
		return none, err
	}
	scopes, err := f.scopes()
	if err != nil {
		return none, fmt.Errorf("%s: %w", path, err)
	}
	hasInfra := slices.ContainsFunc(f.Owners, func(o fileOwner) bool { return o.InfrastructureLabel != "" })
	switch {
	case f.CasaOnly:
		return none, fmt.Errorf("%s: casa_only is a dedicated trial pool", path)
	case f.JobMemoryMiB <= 0 || !f.StudioOnly && f.JobMemoryMiB > dispatch.MaxSharedMiB:
		return none, fmt.Errorf("%s: job_memory_mib must be positive and at most %d when sharing with Casa", path, dispatch.MaxSharedMiB)
	case f.StudioOnly && (hasInfra || len(f.Hosts) != 1 || f.Hosts[dispatch.Studio] == ""):
		return none, fmt.Errorf("%s: studio_only needs only the Studio certificate and no infrastructure_label", path)
	case !f.StudioOnly && !hasInfra:
		return none, fmt.Errorf("%s: one owner must set infrastructure_label", path)
	}
	for i, o := range f.Owners {
		if strings.EqualFold(o.Login, login) {
			return scopes[i], nil
		}
	}
	return none, fmt.Errorf("%s does not enroll owner %s", path, login)
}

// hostedProviders are the providers billing_accounts can name.
var hostedProviders = []string{"github", "blacksmith"}

// Unbilled returns why owner login must not spend each hosted provider on
// enrolled routes, going by the config at path. A provider it may spend has no
// entry. Missing or contradictory evidence never leaves a provider spendable.
func Unbilled(path, login string) map[string]string {
	var f file
	path, err := filepath.Abs(path)
	if err == nil {
		f, err = read(path)
	}
	if err == nil {
		_, err = f.scopes()
	}
	why := map[string]string{}
	for _, provider := range hostedProviders {
		if err != nil {
			why[provider] = "billing accounts not read: " + err.Error()
		} else if reason := f.unbilled(provider, login); reason != "" {
			why[provider] = reason
		}
	}
	return why
}

func (f file) unbilled(provider, login string) string {
	designated := map[string][]string{} // account to owner logins
	var mine []string
	for name, owner := range f.BillingAccounts[provider] {
		account := strings.ToLower(strings.TrimSpace(name))
		designated[account] = append(designated[account], owner)
		if strings.EqualFold(owner, login) {
			mine = append(mine, account)
		}
	}
	// Map order must not change the reason from one check to the next.
	slices.Sort(mine)
	switch {
	case len(mine) == 0:
		return "billing_accounts designates no " + provider + " billing account to this owner"
	case slices.ContainsFunc(mine, func(account string) bool { return len(designated[account]) > 1 }):
		return "billing_accounts lists this owner's " + provider + " billing account twice"
	case len(mine) > 1:
		return "billing_accounts designates this owner for more than one " + provider + " billing account"
	case mine[0] == "":
		return "billing_accounts has a blank " + provider + " billing account"
	}
	return ""
}

// scopes checks the settings that name no file, and returns each owner's
// enrollment in config order.
func (f file) scopes() ([]collect.QueueScope, error) {
	switch {
	case !f.Enabled:
		return nil, errors.New("the controller is disabled; set enabled: true to opt in")
	case CheckLabel(f.Label) != nil:
		return nil, CheckLabel(f.Label)
	case len(f.Owners) == 0 || len(f.Owners) > maxOwners:
		return nil, fmt.Errorf("owners must list one to %d owners", maxOwners)
	}
	for provider := range f.BillingAccounts {
		if !slices.Contains(hostedProviders, provider) {
			return nil, fmt.Errorf("billing_accounts accepts github and blacksmith, not %q", provider)
		}
	}
	var scopes []collect.QueueScope
	var enrolled Enrollments
	for _, o := range f.Owners {
		scope, err := enrolled.Scope(f.Label, o.Enrollment)
		if err != nil {
			return nil, err
		}
		scopes = append(scopes, scope)
	}
	return scopes, nil
}

func (f file) load(now time.Time) (*Controller, error) {
	scopes, err := f.scopes()
	if err != nil {
		return nil, err
	}
	c := &Controller{state: f.State, profile: f.Profile, freeze: f.Freeze, poll: defaultPoll, hosts: map[string]*x509.Certificate{},
		cfg: dispatch.Config{Writer: f.Writer, Owners: map[int64]dispatch.Owner{}, Needs: map[string]int{f.Profile: f.JobMemoryMiB}, CasaOnly: f.CasaOnly, StudioOnly: f.StudioOnly}}
	if f.PollInterval != nil {
		c.poll = *f.PollInterval
	}
	switch {
	case c.poll < minPoll || c.poll > maxPoll:
		return nil, fmt.Errorf("poll_interval must be between %s and %s", minPoll, maxPoll)
	case f.Writer == "" || f.Profile == "":
		return nil, errors.New("writer and profile are required")
	case f.CasaOnly && f.StudioOnly:
		return nil, errors.New("studio_only and casa_only conflict")
	case f.StudioOnly && (len(f.Hosts) != 1 || f.Hosts[dispatch.Studio] == ""):
		return nil, fmt.Errorf("studio_only needs hosts to pin exactly one certificate, for %s", dispatch.Studio)
	case f.CasaOnly && (len(f.Hosts) != 1 || f.Hosts[dispatch.Casa] == ""):
		return nil, fmt.Errorf("casa_only needs hosts to pin exactly one certificate, for %s", dispatch.Casa)
	case !f.CasaOnly && !f.StudioOnly && (len(f.Hosts) != 2 || f.Hosts[dispatch.Studio] == "" || f.Hosts[dispatch.Casa] == ""):
		return nil, fmt.Errorf("hosts must pin exactly one certificate each for %s and %s", dispatch.Studio, dispatch.Casa)
	}
	if err := StatePath(f.State); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	if c.listen, err = f.listenAddress(); err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	if err := c.identities(f, now); err != nil {
		return nil, err
	}
	var credentials Enrollments
	for i, o := range f.Owners {
		token, err := credentials.Token(o.Enrollment)
		if err != nil {
			return nil, err
		}
		key, err := ReadSigningKey(o.SigningKey)
		if err != nil {
			return nil, fmt.Errorf("owner %s: signing_key: %w", o.Login, err)
		}
		d := dispatch.Owner{Key: key, Infrastructure: o.InfrastructureLabel != ""}
		for _, r := range scopes[i].Repos {
			d.Repos = append(d.Repos, r.ID)
		}
		c.cfg.Owners[o.ID] = d
		c.owners = append(c.owners, owner{id: o.ID, login: o.Login, token: token, org: o.Organization, scope: scopes[i]})
	}
	return c, nil
}

// identities loads the controller's TLS identity and each host's pinned
// certificate.
func (c *Controller) identities(f file, now time.Time) error {
	certPEM, cert, err := ReadCertificate(f.Certificate, now)
	if err != nil {
		return fmt.Errorf("certificate: %w", err)
	}
	keyPEM, err := ReadFile(f.Key, 0o077)
	if err != nil {
		return fmt.Errorf("key: %w", err)
	}
	if c.own, err = tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return fmt.Errorf("certificate and key: %w", err)
	}
	seen := [][]byte{cert.RawSubjectPublicKeyInfo}
	for name, path := range f.Hosts {
		_, pin, err := ReadCertificate(path, now)
		if err != nil {
			return fmt.Errorf("host %s: %w", name, err)
		}
		if slices.ContainsFunc(seen, func(k []byte) bool { return bytes.Equal(k, pin.RawSubjectPublicKeyInfo) }) {
			return fmt.Errorf("host %s: the controller and each host need their own key", name)
		}
		seen = append(seen, pin.RawSubjectPublicKeyInfo)
		c.hosts[name] = pin
	}
	return nil
}

// listenAddress takes the address from the config, or, only if the config says
// so, its IP from the environment, for a pod that learns it at startup.
func (f file) listenAddress() (string, error) {
	if !f.ListenIPFromEnv {
		if f.ListenPort != nil {
			return "", errors.New("listen_port goes with listen_ip_from_env: true")
		}
		return f.Listen, PrivateAddress(f.Listen)
	}
	if f.Listen != "" || f.ListenPort == nil {
		return "", errors.New("with listen_ip_from_env, give listen_port and no listen")
	}
	ip := os.Getenv(listenIPEnv)
	if _, err := netip.ParseAddr(ip); err != nil {
		return "", fmt.Errorf("%s must hold one private IP address", listenIPEnv)
	}
	listen := net.JoinHostPort(ip, strconv.Itoa(int(*f.ListenPort)))
	return listen, PrivateAddress(listen)
}

// PrivateAddress accepts only a literal address that is not reachable from the
// internet by itself. A name could resolve elsewhere later.
func PrivateAddress(listen string) error {
	ap, err := netip.ParseAddrPort(listen)
	if err != nil {
		return errors.New("give a private IP address and port, such as 10.0.0.2:7443")
	}
	a := ap.Addr().Unmap()
	if a.Zone() != "" || !a.IsLoopback() && !a.IsPrivate() && !sharedSpace.Contains(a) {
		return fmt.Errorf("%s is not a loopback or private address", a)
	}
	return nil
}

// StatePath rejects a path that could be spelled a second way, or that another
// user could swap. Two writers would then lock different files and both write.
func StatePath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("%q must be a clean absolute path", path)
	}
	dir := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if resolved != dir {
		return fmt.Errorf("%s goes through a symlink; use %s", dir, resolved)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !trustedOwner(info) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s must belong to this user or root and not be writable by others", dir)
	}
	for _, p := range []string{path, path + ".lock"} {
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || !ok || stat.Nlink != 1 || !trustedOwner(info) || info.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s must be a regular file with no other name, owned by this user or root and not writable by others", p)
		}
	}
	return nil
}

func trustedOwner(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && (stat.Uid == 0 || int(stat.Uid) == os.Geteuid())
}

// The host agent reads its own config files with ReadFile, OnePEM,
// ReadCertificate, StatePath and PrivateAddress, and its owners with
// Enrollments, under the same rules. The drain command reads the launcher's key
// with ReadSigningKey.

// ReadFile reads a small regular file that belongs to this user or root and has
// none of the forbidden permission bits. It follows symlinks, as mounted secrets
// use them, and checks the file it opened.
func ReadFile(path string, forbidden os.FileMode) ([]byte, error) {
	if !filepath.IsAbs(path) {
		// Never echo it: someone may have pasted a token as token_file.
		return nil, errors.New("give an absolute file path")
	}
	// Non-blocking, so a named pipe is rejected below instead of hanging here.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	switch {
	case !info.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file", path)
	case !trustedOwner(info):
		return nil, fmt.Errorf("%s must belong to this user or root", path)
	case info.Mode().Perm()&forbidden != 0:
		return nil, fmt.Errorf("%s has mode %04o; run chmod %s on it", path, info.Mode().Perm(),
			map[os.FileMode]string{0o077: "600", 0o022: "go-w"}[forbidden])
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(raw) > maxFile {
		err = fmt.Errorf("%s exceeds %d bytes", path, maxFile)
	}
	return raw, err
}

func readToken(path string) (string, error) {
	raw, err := ReadFile(path, 0o077)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", fmt.Errorf("%s must hold exactly one token", path)
	}
	return token, nil
}

// OnePEM returns the single block of the wanted type that raw consists of.
func OnePEM(raw []byte, kind string) (*pem.Block, error) {
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != kind || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("want exactly one PEM %s block", kind)
	}
	return block, nil
}

func ReadCertificate(path string, now time.Time) ([]byte, *x509.Certificate, error) {
	raw, err := ReadFile(path, 0o022)
	if err != nil {
		return nil, nil, err
	}
	block, err := OnePEM(raw, "CERTIFICATE")
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
		return nil, nil, fmt.Errorf("%s is not valid now", path)
	}
	return raw, cert, nil
}

// ReadSigningKey reads an Ed25519 private key that only its owner can read.
func ReadSigningKey(path string) (ed25519.PrivateKey, error) {
	raw, err := ReadFile(path, 0o077)
	if err != nil {
		return nil, err
	}
	block, err := OnePEM(raw, "PRIVATE KEY")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, fmt.Errorf("%s is not a PKCS#8 Ed25519 key", path)
	}
	return key, nil
}
