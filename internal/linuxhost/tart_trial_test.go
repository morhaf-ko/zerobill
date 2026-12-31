//go:build darwin && arm64 && tarttrial

package linuxhost

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// This operator-only test has no registration authority. The guest has a fake
// run.sh that records success before poweroff. See docs/testing.md.
func TestTartHandoff(t *testing.T) {
	home := os.Getenv("TART_HOME")
	if !filepath.IsAbs(home) || os.Getenv("ZEROBILL_TART_TRIAL") != "dummy" {
		t.Fatal("set a dedicated TART_HOME and ZEROBILL_TART_TRIAL=dummy")
	}
	t.Setenv("TART_NO_AUTO_PRUNE", "1")
	path, err := exec.LookPath("tart")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		runTartTrial(t, path, fmt.Sprintf("zb-trial-%d-%d", os.Getpid(), i))
	}
}

func runTartTrial(t *testing.T, path, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	run := func(args ...string) string {
		data, err := Exec(ctx, nil, path, args...)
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
	check("proof", false)
	start := time.Now()
	run("clone", "proof", name)
	t.Logf("trial clone %s; inspect on failure", name)
	check(name, false)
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
		_, err := Exec(probe, nil, path, "exec", name, "systemctl", "is-active", "--quiet", "zerobill-runner.path")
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
	run("exec", name, "/bin/sh", "-ec", "! command -v sudo && test \"$(id -nG)\" = admin && test ! -e /tmp/handoff-passed && test ! -L /tmp/handoff-passed && test ! -e /run/zerobill/jitconfig && test ! -e /run/zerobill/.staging")
	t.Logf("ready after %s", time.Since(start).Round(time.Millisecond))
	if _, err := Exec(ctx, []byte("dummy"), path, "exec", "-i", name, "/usr/local/libexec/zerobill-handoff"); err != nil {
		t.Fatal(err)
	}
	for {
		probe, stop := context.WithTimeout(ctx, 2*time.Second)
		data, err := Exec(probe, nil, path, "exec", name, "/bin/sh", "-ec", "test -f /tmp/handoff-passed && test ! -L /tmp/handoff-passed && test \"$(stat -c %U:%a /tmp/handoff-passed)\" = runner:644 && cat /tmp/handoff-passed")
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
	run("delete", name)
	if _, err := os.Lstat(filepath.Join(os.Getenv("TART_HOME"), "vms", name)); !os.IsNotExist(err) {
		t.Fatalf("cannot verify deletion of %s: %v", name, err)
	}
	t.Logf("dummy succeeded, stopped and deleted after %s", time.Since(start).Round(time.Millisecond))
}
