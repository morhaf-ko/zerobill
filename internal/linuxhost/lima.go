package linuxhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Each job gets a clone of a stopped base instance and the clone is deleted
// afterwards. The base image must carry zerobill-runner.service, which reads
// /run/zerobill/jitconfig and runs that one registration.
type lima struct {
	run        Run
	path, base string
	instances  []string
	autostart  []string // directories of launchd entries
}

const (
	guestDir     = "/run/zerobill"
	guestService = "zerobill-runner.service"
)

// instance is the part of `limactl list --format=json` this adapter relies on.
type instance struct {
	Name                  string      `json:"name"`
	Status                string      `json:"status"`
	CPUs                  int         `json:"cpus"`
	Memory                int64       `json:"memory"`
	HostAgentPID          int         `json:"hostAgentPID"`
	DriverPID             int         `json:"driverPID"`
	AutoStartedIdentifier string      `json:"autoStartedIdentifier"`
	Config                *limaConfig `json:"config"`
}

// limaConfig holds the listed settings that decide isolation. Lima omits an
// empty list, and an unset setting may be absent or filled with an unsafe value.
type limaConfig struct {
	Plain           *bool             `json:"plain"`
	Mounts          []json.RawMessage `json:"mounts"`
	Networks        []json.RawMessage `json:"networks"`
	AdditionalDisks []json.RawMessage `json:"additionalDisks"`
	BlockDevices    []json.RawMessage `json:"blockDevices"`
	PortForwards    []json.RawMessage `json:"portForwards"`
	CopyToHost      []json.RawMessage `json:"copyToHost"`
	NetworkOpts     struct {
		HostLoopback *bool `json:"hostLoopback"`
	} `json:"networkOpts"`
	HostResolver struct {
		Enabled *bool `json:"enabled"`
	} `json:"hostResolver"`
	SSH struct {
		ForwardAgent      *bool `json:"forwardAgent"`
		ForwardX11        *bool `json:"forwardX11"`
		LoadDotSSHPubKeys *bool `json:"loadDotSSHPubKeys"`
	} `json:"ssh"`
	PropagateProxyEnv *bool `json:"propagateProxyEnv"`
}

// isolated refuses a guest whose configuration shares host files, devices, keys
// or ports. It does not show that the guest's network is filtered.
func (i instance) isolated() error {
	c := i.Config
	switch {
	case c == nil:
		return fmt.Errorf("instance %s: configuration is not listed", i.Name)
	case len(c.Mounts)+len(c.Networks)+len(c.AdditionalDisks)+len(c.BlockDevices) > 0:
		return fmt.Errorf("instance %s has mounts, extra networks, shared disks or block devices", i.Name)
	case len(c.PortForwards)+len(c.CopyToHost) > 0:
		// Plain mode drops dynamic forwards, not static ones.
		return fmt.Errorf("instance %s forwards ports or copies files to the host", i.Name)
	case c.Plain == nil || !*c.Plain:
		return fmt.Errorf("instance %s needs plain: true", i.Name)
	}
	for _, s := range []struct {
		name  string
		value *bool
	}{
		{"networkOpts.hostLoopback", c.NetworkOpts.HostLoopback},
		{"hostResolver.enabled", c.HostResolver.Enabled},
		{"ssh.forwardAgent", c.SSH.ForwardAgent},
		{"ssh.forwardX11", c.SSH.ForwardX11},
		{"ssh.loadDotSSHPubKeys", c.SSH.LoadDotSSHPubKeys},
		{"propagateProxyEnv", c.PropagateProxyEnv},
	} {
		if s.value == nil || *s.value {
			return fmt.Errorf("instance %s needs %s: false", i.Name, s.name)
		}
	}
	return nil
}

// fits refuses a clone that is not exactly its slot's size, or shares anything.
func (i instance) fits(slot Slot) error {
	if i.CPUs != slot.CPUs || i.Memory != int64(slot.MemoryMiB)<<20 {
		return fmt.Errorf("instance %s does not match its slot", slot.Instance)
	}
	return i.isolated()
}

func (i instance) running() bool {
	return i.Status != "Stopped" || i.HostAgentPID != 0 || i.DriverPID != 0
}

func (l *lima) limactl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return l.run(ctx, stdin, l.path, append([]string{"--tty=false"}, args...)...)
}

func (l *lima) list(ctx context.Context) (map[string]instance, error) {
	out, err := l.limactl(ctx, nil, "list", "--format=json")
	if err != nil {
		return nil, err
	}
	all := map[string]instance{}
	for d := json.NewDecoder(bytes.NewReader(out)); ; {
		var i instance
		if err := d.Decode(&i); errors.Is(err, io.EOF) {
			return all, nil
		} else if err != nil {
			return nil, fmt.Errorf("limactl list: %w", err)
		}
		if _, twice := all[i.Name]; twice || i.Name == "" || i.Status == "" {
			return nil, errors.New("limactl list: instances need one name and a status each")
		}
		all[i.Name] = i
	}
}

// startsAlone looks for a launchd entry that `limactl autostart enable` writes,
// which names its instance just before the extension.
func (l *lima) startsAlone(name string) (bool, error) {
	for _, dir := range l.autostart {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.HasSuffix(e.Name(), "."+name+".plist") }) {
			return true, nil
		}
	}
	return false, nil
}

// inspect counts a slot's instance in any state, and the base only if it runs.
func (l *lima) inspect(ctx context.Context) (map[string]native, error) {
	all, err := l.list(ctx)
	if err != nil {
		return nil, err
	}
	found := map[string]native{}
	for _, name := range append([]string{l.base}, l.instances...) {
		i, ok := all[name]
		alone, err := l.startsAlone(name)
		if err != nil {
			return nil, err
		}
		running := ok && i.running()
		found[name] = native{present: running || ok && name != l.base, running: running,
			healthy:   i.Status == "Running" && i.HostAgentPID > 0 && i.DriverPID > 0,
			autostart: alone || i.AutoStartedIdentifier != ""}
	}
	return found, nil
}

func (l *lima) prepare(ctx context.Context, slot Slot) error {
	all, err := l.list(ctx)
	if err != nil {
		return err
	}
	base, ok := all[l.base]
	if !ok || base.running() {
		return fmt.Errorf("base instance %s must exist and be stopped", l.base)
	}
	if err := base.isolated(); err != nil {
		return err
	}
	if _, taken := all[slot.Instance]; taken {
		return fmt.Errorf("instance %s already exists", slot.Instance)
	}
	if _, err := l.limactl(ctx, nil, "clone", "--start=false", "--mount-none",
		"--cpus="+strconv.Itoa(slot.CPUs), "--memory="+strconv.FormatFloat(float64(slot.MemoryMiB)/1024, 'f', -1, 64),
		l.base, slot.Instance); err != nil {
		return err
	}
	if all, err = l.list(ctx); err != nil {
		return err
	}
	clone := all[slot.Instance]
	if clone.Status != "Stopped" {
		return fmt.Errorf("instance %s is not a stopped clone", slot.Instance)
	}
	if err := clone.fits(slot); err != nil {
		return err
	}
	if _, err := l.limactl(ctx, nil, "start", slot.Instance); err != nil {
		return err
	}
	// Its configuration could have changed before the start.
	return l.verify(ctx, slot)
}

func (l *lima) verify(ctx context.Context, slot Slot) error {
	all, err := l.list(ctx)
	if err != nil {
		return err
	}
	return all[slot.Instance].fits(slot)
}

// launch passes the registration on standard input, so it appears in no
// argument list.
func (l *lima) launch(ctx context.Context, slot Slot, _ string, jit []byte) error {
	// GitHub was asked since prepare.
	if err := l.verify(ctx, slot); err != nil {
		return err
	}
	shell := func(stdin []byte, command ...string) error {
		_, err := l.limactl(ctx, stdin, append([]string{"shell", "--start=false", "--workdir=/", slot.Instance}, command...)...)
		return err
	}
	if err := shell(nil, "sudo", "install", "-d", "-m", "0700", guestDir); err != nil {
		return err
	}
	if err := shell(jit, "sudo", "dd", "of="+guestDir+"/jitconfig", "status=none"); err != nil {
		return err
	}
	return shell(nil, "sudo", "systemctl", "start", "--no-block", guestService)
}

func (l *lima) stop(ctx context.Context, slot Slot) error {
	all, err := l.list(ctx)
	if err != nil {
		return err
	}
	if status := all[slot.Instance].Status; status != "Running" {
		return fmt.Errorf("instance %s is %q and cannot be stopped gracefully; the operator must inspect it", slot.Instance, status)
	}
	_, err = l.limactl(ctx, nil, "stop", slot.Instance)
	return err
}

func (l *lima) discard(ctx context.Context, slot Slot) error {
	all, err := l.list(ctx)
	if err != nil {
		return err
	}
	i, ok := all[slot.Instance]
	if !ok {
		return nil
	}
	if i.running() {
		return fmt.Errorf("instance %s still runs", slot.Instance)
	}
	if _, err := l.limactl(ctx, nil, "delete", slot.Instance); err != nil {
		return err
	}
	if all, err = l.list(ctx); err != nil {
		return err
	}
	if _, ok := all[slot.Instance]; ok {
		return fmt.Errorf("instance %s is still listed after deletion", slot.Instance)
	}
	return nil
}
