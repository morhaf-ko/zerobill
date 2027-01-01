package linuxhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Tart names a dedicated local VM home. It must match the service environment.
type Tart struct {
	Path string `yaml:"path"`
	Home string `yaml:"home"`
	Base string `yaml:"base"`
}

// TartCommand uses the same fixed isolation policy in the trial and the driver.
// The command owns the VM. Cancelling a readiness check must never kill it.
func TartCommand(path, name string) *exec.Cmd {
	cmd := exec.Command(path, "run", name, "--no-graphics", "--no-audio", "--no-clipboard", "--net-softnet",
		"--net-softnet-block=@host,@peers,0.0.0.0/8,10.0.0.0/8,100.64.0.0/10,127.0.0.0/8,169.254.0.0/16,172.16.0.0/12,192.168.0.0/16,224.0.0.0/4,240.0.0.0/4,out proto tcp port 53,out proto udp port 53,in 0.0.0.0/0",
		"--net-softnet-allow=out proto tcp 1.1.1.1/32 port 53,out proto udp 1.1.1.1/32 port 53,out proto tcp 9.9.9.9/32 port 53,out proto udp 9.9.9.9/32 port 53")
	cmd.Stderr = os.Stderr
	return cmd
}

// TartRunning rejects suspended guests and incomplete or contradictory output.
func TartRunning(ctx context.Context, run Run, path, name string, cpus, mib int) (bool, error) {
	var info struct {
		OS, State   string
		CPU, Memory int
		Running     *bool
	}
	data, err := run(ctx, nil, path, "get", name, "--format", "json")
	if err != nil {
		return false, err
	}
	if json.Unmarshal(data, &info) != nil || info.OS != "linux" || info.CPU != cpus || info.Memory != mib || info.Running == nil ||
		(info.State != "running" && info.State != "stopped") || *info.Running != (info.State == "running") {
		return false, fmt.Errorf("unexpected Tart configuration or state for %q", name)
	}
	return *info.Running, nil
}

// Inventory checks the base and every clone. Only configured slots may exist.
func (t Tart) Inventory(ctx context.Context, run Run, slots []Slot) (map[string]bool, error) {
	real, err := filepath.EvalSymlinks(t.Home)
	if err != nil || real != t.Home || !filepath.IsAbs(real) || os.Getenv("TART_HOME") != real || !filepath.IsAbs(t.Path) || !instanceName.MatchString(t.Base) || len(slots) == 0 {
		return nil, errors.New("Tart needs a resolved dedicated TART_HOME, executable, base and slots")
	}
	dir := filepath.Join(real, "vms")
	if resolved, err := filepath.EvalSymlinks(dir); err != nil || resolved != dir {
		return nil, errors.New("invalid Tart VM directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	want := map[string]bool{t.Base: true}
	for _, s := range slots {
		if want[s.Instance] || !instanceName.MatchString(s.Instance) || s.CPUs != slots[0].CPUs || s.MemoryMiB != slots[0].MemoryMiB {
			return nil, errors.New("Tart needs distinct fixed-size slots")
		}
		want[s.Instance] = true
	}
	found := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !want[name] || !e.IsDir() {
			return nil, fmt.Errorf("unexpected Tart VM entry %q", name)
		}
		running, err := TartRunning(ctx, run, t.Path, name, slots[0].CPUs, slots[0].MemoryMiB)
		if err != nil {
			return nil, err
		}
		found[name] = running
	}
	if running, ok := found[t.Base]; !ok || running {
		return nil, errors.New("Tart base must be present and stopped")
	}
	delete(found, t.Base)
	return found, nil
}

// ErrTartSampleWarming means the inventory is identifiable, but the latest
// resource sample cannot yet authorize registration handoff.
var ErrTartSampleWarming = errors.New("no fresh background VM sample")

// A cached memory reading predates the clone. Recheck the open disks before
// giving it a registration and before discarding it.
type tartMeter interface {
	Meter
	TartOwners(ctx context.Context, starting bool) (map[string]int, error)
}

type tartBackend struct {
	cfg      Tart
	run      Run
	slots    []Slot
	meter    tartMeter
	children sync.Map // slot name -> *tartChild, only for this process's clones
}
type tartChild struct {
	disk      os.FileInfo
	process   *os.Process
	done      chan struct{}
	pid       int  // Virtualization.framework process holding disk.img
	requested bool // Host serializes stop attempts per slot
}

func (b *tartBackend) inspect(ctx context.Context) (map[string]native, error) {
	inventory, err := b.cfg.Inventory(ctx, b.run, b.slots)
	if err != nil {
		return nil, err
	}
	found := map[string]native{}
	for name, running := range inventory {
		value, owned := b.children.Load(name)
		if owned {
			disk, err := b.disk(name)
			if err != nil || !os.SameFile(disk, value.(*tartChild).disk) {
				return nil, errors.New("Tart clone changed during observation")
			}
		}
		found[name] = native{present: true, running: running, healthy: running && owned}
	}
	return found, nil
}

func (b *tartBackend) disk(name string) (os.FileInfo, error) {
	info, err := os.Lstat(filepath.Join(b.cfg.Home, "vms", name, "disk.img"))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errors.New("invalid Tart disk")
	}
	return info, nil
}

func (b *tartBackend) check(ctx context.Context, name string, starting bool) (*tartChild, error) {
	value, ok := b.children.Load(name)
	if !ok {
		return nil, errors.New("unowned Tart clone requires inspection")
	}
	c := value.(*tartChild)
	disk, err := b.disk(name)
	if err != nil || !os.SameFile(disk, c.disk) {
		return nil, errors.New("Tart disk changed")
	}
	owners, err := b.meter.TartOwners(ctx, starting)
	if err != nil {
		return nil, err
	}
	if c.pid <= 0 || owners[name] != c.pid {
		return nil, errors.New("Tart VM identity changed")
	}
	select {
	case <-c.done:
		return nil, errors.New("Tart exited")
	default:
		return c, nil
	}
}

func (b *tartBackend) prepare(ctx context.Context, s Slot) error {
	name := s.Instance
	if _, exists := b.children.Load(name); exists {
		return errors.New("previous Tart clone not released")
	}
	if _, err := b.meter.TartOwners(ctx, true); err != nil {
		return err
	}
	if _, err := b.run(ctx, nil, b.cfg.Path, "clone", b.cfg.Base, name); err != nil {
		return err
	}
	disk, err := b.disk(name)
	if err != nil {
		return err
	}
	inventory, err := b.cfg.Inventory(ctx, b.run, b.slots)
	if running, ok := inventory[name]; err != nil || !ok || running {
		return errors.Join(errors.New("need stopped Tart clone"), err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := TartCommand(b.cfg.Path, name)
	if err := cmd.Start(); err != nil {
		return err
	}
	c := &tartChild{disk: disk, process: cmd.Process, done: make(chan struct{})}
	b.children.Store(name, c)
	go func() { _ = cmd.Wait(); close(c.done) }()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			return errors.New("Tart exited before handoff")
		case <-ticker.C:
			probe, cancel := context.WithTimeout(ctx, 2*time.Second)
			_, readyErr := b.run(probe, nil, b.cfg.Path, "exec", name, "systemctl", "is-active", "--quiet", "zerobill-runner.path")
			cancel()
			if readyErr != nil {
				continue
			}
			if c.pid == 0 {
				owners, err := b.meter.TartOwners(ctx, false)
				if err != nil {
					return err
				}
				c.pid = owners[name]
			}
			if _, err := b.check(ctx, name, true); err != nil {
				if errors.Is(err, ErrTartSampleWarming) {
					continue
				}
				return err
			}
			_, err = b.run(ctx, nil, b.cfg.Path, "exec", name, "/bin/sh", "-ec", `! command -v sudo && test "$(id -nG)" = admin && test ! -e /tmp/handoff-passed && test ! -L /tmp/handoff-passed && test ! -e /run/zerobill/jitconfig && test ! -e /run/zerobill/.staging`)
			return err
		}
	}
}

func (b *tartBackend) launch(ctx context.Context, s Slot, _ string, jit []byte) error {
	if _, err := b.check(ctx, s.Instance, true); err != nil {
		return err
	}
	_, err := b.run(ctx, jit, b.cfg.Path, "exec", "-i", s.Instance, "/usr/local/libexec/zerobill-handoff")
	return err
}

func (b *tartBackend) stop(ctx context.Context, s Slot) error {
	c, err := b.check(ctx, s.Instance, false)
	if err != nil {
		return err
	}
	// tart stop escalates to SIGKILL. Request ACPI shutdown on our child only.
	if c.requested {
		return nil
	}
	if err := c.process.Signal(os.Interrupt); err != nil {
		return err
	}
	c.requested = true
	return nil
}

func (b *tartBackend) discard(ctx context.Context, s Slot) error {
	name := s.Instance
	value, ok := b.children.Load(name)
	if !ok {
		// After a restart the operator may already have removed the clone.
		// Never delete a VM this process did not create.
		found, err := b.inspect(ctx)
		if err != nil {
			return err
		}
		if found[name].present {
			return errors.New("cannot discard an unowned Tart clone")
		}
		owners, err := b.meter.TartOwners(ctx, false)
		if err != nil {
			return err
		}
		if owners[name] != 0 {
			return errors.New("Tart disk still open")
		}
		return nil
	}
	c := value.(*tartChild)
	select {
	case <-c.done:
	default:
		return errors.New("Tart has not exited")
	}
	if c.pid <= 0 || !errors.Is(syscall.Kill(c.pid, 0), syscall.ESRCH) {
		return errors.New("Tart VM exit not proven")
	}
	owners, err := b.meter.TartOwners(ctx, false)
	if err != nil {
		return err
	}
	disk, err := b.disk(name)
	if owners[name] != 0 || err != nil || !os.SameFile(c.disk, disk) {
		return errors.New("cannot verify stopped Tart disk")
	}
	if _, err = b.run(ctx, nil, b.cfg.Path, "delete", name); err != nil {
		return err
	}
	if _, err = os.Lstat(filepath.Join(b.cfg.Home, "vms", name)); !os.IsNotExist(err) {
		return errors.New("Tart clone deletion unconfirmed")
	}
	b.children.Delete(name)
	return nil
}
