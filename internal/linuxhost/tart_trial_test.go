//go:build darwin && arm64 && tarttrial

package linuxhost_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
)

// vmCensus ties every VM process on this Mac to a named Lima guest or to one of
// more, and fails otherwise.
type vmCensus func(ctx context.Context, more ...hostmeter.VZGuest) (map[string]int, error)

// This operator-only test has no registration authority. The guest has a fake
// run.sh that records success before poweroff. See docs/testing.md.
func TestTartHandoff(t *testing.T) {
	home := os.Getenv("TART_HOME")
	// The identity check refuses links, so refuse them before any guest starts.
	if real, err := filepath.EvalSymlinks(home); err != nil || real != home || !filepath.IsAbs(home) || os.Getenv("ZEROBILL_TART_TRIAL") != "dummy" {
		t.Fatal("set a dedicated TART_HOME, resolved and without links, and ZEROBILL_TART_TRIAL=dummy")
	}
	t.Setenv("TART_NO_AUTO_PRUNE", "1")
	path, err := exec.LookPath("tart")
	if err != nil {
		t.Fatal(err)
	}
	user, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// The operator names every Lima guest that runs. The trial only reads them.
	limaHome := filepath.Join(user, ".lima")
	var lima []hostmeter.VZGuest
	for _, name := range strings.Fields(os.Getenv("ZEROBILL_TART_TRIAL_LIMA")) {
		lima = append(lima, hostmeter.VZGuest{Instance: name, Dir: filepath.Join(limaHome, name), VMType: "vz"})
	}
	census := func(ctx context.Context, more ...hostmeter.VZGuest) (map[string]int, error) {
		return hostmeter.IdentifyVZGuests(ctx, hostmeter.Readers{Run: linuxhost.Exec, Now: time.Now}, os.Lstat,
			limaHome, home, append(slices.Clip(lima), more...))
	}
	baseline, err := census(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		runTartTrial(t, path, fmt.Sprintf("zb-trial-%d-%d", os.Getpid(), i), census, baseline)
	}
}

func runTartTrial(t *testing.T, path, name string, census vmCensus, baseline map[string]int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	run := func(args ...string) string {
		data, err := linuxhost.Exec(ctx, nil, path, args...)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	check := func(vm string, running bool) {
		var info struct {
			OS, State   string
			CPU, Memory int
			Running     bool
		}
		state := "stopped"
		if running {
			state = "running"
		}
		if err := json.Unmarshal([]byte(run("get", vm, "--format", "json")), &info); err != nil || info.OS != "linux" || info.State != state || info.Running != running || info.CPU != 2 || info.Memory != 4096 {
			t.Fatalf("unexpected VM state for %s: %+v", vm, info)
		}
	}
	var owner int // the clone's VM process, once identified
	// same requires the baseline processes, and no VM beyond them and more.
	same := func(more ...hostmeter.VZGuest) error {
		found, err := census(ctx, more...)
		if err != nil {
			return err
		}
		for _, g := range more {
			owner = found[g.Instance]
			delete(found, g.Instance)
		}
		if !maps.Equal(found, baseline) {
			return fmt.Errorf("baseline VM processes changed from %v to %v", baseline, found)
		}
		return nil
	}
	check("proof", false)
	if err := same(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	run("clone", "proof", name)
	t.Logf("trial clone %s; inspect on failure", name)
	check(name, false)
	disk := filepath.Join(os.Getenv("TART_HOME"), "vms", name, "disk.img")
	var cloned os.FileInfo
	// original requires the disk to be the regular file, with one link, that
	// was there when the clone was made.
	original := func() {
		t.Helper()
		info, err := os.Lstat(disk)
		if err != nil {
			t.Fatal(err)
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || !info.Mode().IsRegular() || stat.Nlink != 1 ||
			cloned != nil && !os.SameFile(cloned, info) {
			t.Fatalf("%s is not the clone's own disk", disk)
		}
		cloned = info
	}
	original()
	// tart run owns the VM for its lifetime. Never let a readiness timeout
	// force-kill it or silently retry without the host-side filter.
	cmd := exec.Command(path, "run", name, "--no-graphics", "--no-audio", "--no-clipboard", "--net-softnet",
		"--net-softnet-block=@host,@peers,0.0.0.0/8,10.0.0.0/8,100.64.0.0/10,127.0.0.0/8,169.254.0.0/16,172.16.0.0/12,192.168.0.0/16,224.0.0.0/4,240.0.0.0/4,out proto tcp port 53,out proto udp port 53,in 0.0.0.0/0",
		"--net-softnet-allow=out proto tcp 1.1.1.1/32 port 53,out proto udp 1.1.1.1/32 port 53,out proto tcp 9.9.9.9/32 port 53,out proto udp 9.9.9.9/32 port 53")
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		probe, stop := context.WithTimeout(ctx, 2*time.Second)
		_, err := linuxhost.Exec(probe, nil, path, "exec", name, "systemctl", "is-active", "--quiet", "zerobill-runner.path")
		stop()
		if err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("guest exited before readiness: %v", err)
		case <-ctx.Done():
			t.Fatal("guest readiness timed out")
		case <-time.After(500 * time.Millisecond):
		}
	}
	check(name, true)
	if err := same(hostmeter.VZGuest{Instance: name, Tart: true}); err != nil {
		t.Fatal(err)
	}
	original()
	run("exec", name, "/bin/sh", "-ec", "! command -v sudo && test \"$(id -nG)\" = admin && test ! -e /tmp/handoff-passed && test ! -L /tmp/handoff-passed && test ! -e /run/zerobill/jitconfig && test ! -e /run/zerobill/.staging")
	t.Logf("ready after %s", time.Since(start).Round(time.Millisecond))
	if _, err := linuxhost.Exec(ctx, []byte("dummy"), path, "exec", "-i", name, "/usr/local/libexec/zerobill-handoff"); err != nil {
		t.Fatal(err)
	}
	for {
		probe, stop := context.WithTimeout(ctx, 2*time.Second)
		data, err := linuxhost.Exec(probe, nil, path, "exec", name, "/bin/sh", "-ec", "test -f /tmp/handoff-passed && test ! -L /tmp/handoff-passed && test \"$(stat -c %U:%a /tmp/handoff-passed)\" = runner:644 && cat /tmp/handoff-passed")
		stop()
		if err == nil && string(data) == "passed\n" {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("guest exited without evidence: %v", err)
		case <-ctx.Done():
			t.Fatal("no job result")
		case <-time.After(250 * time.Millisecond):
		}
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("guest did not power off")
	}
	check(name, false)
	// The kernel must know no process of the identified PID, which a filtered
	// process list cannot show. Any other answer keeps the clone.
	gone := func() error {
		if err := syscall.Kill(owner, 0); !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("the clone's VM process %d is not proven gone: %v", owner, err)
		}
		return same()
	}
	// Its VM process may outlive tart run for a moment.
	for err := gone(); err != nil; err = gone() {
		select {
		case <-ctx.Done():
			t.Fatalf("VM processes did not return to the baseline: %v", err)
		case <-time.After(500 * time.Millisecond):
		}
	}
	original()
	run("delete", name)
	if _, err := os.Lstat(filepath.Join(os.Getenv("TART_HOME"), "vms", name)); !os.IsNotExist(err) {
		t.Fatalf("cannot verify deletion of %s: %v", name, err)
	}
	t.Logf("dummy succeeded, stopped and deleted after %s", time.Since(start).Round(time.Millisecond))
}
