package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/hostagent"
	"gopkg.in/yaml.v3"
)

// runHostMain turns the test binary into zerobill host, so these tests go through
// main, its arguments and its signal handling. It returns in a normal test run.
func runHostMain() {
	command := os.Getenv("ZEROBILL_TEST_HOST")
	if command == "" {
		return
	}
	// A watchdog that must not read the machine running the test.
	if os.Getenv("ZEROBILL_TEST_HOST_FAKE_BOOT") != "" {
		hostPlatform = hostagent.Platform{OS: "linux", Interval: 10 * time.Millisecond,
			ReadFile: func(string) ([]byte, error) { return []byte("boot-1\n"), nil }}
	}
	os.Args = []string{"zerobill", "host", command, os.Getenv("ZEROBILL_TEST_HOST_CONFIG")}
	main()
	os.Exit(0)
}

func hostProcess(command, config string, env ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(append(os.Environ(), "ZEROBILL_TEST_HOST="+command, "ZEROBILL_TEST_HOST_CONFIG="+config), env...)
	return cmd
}

// hostConfig is a complete config for the OS the test runs on. It returns the
// config and its state directory.
func hostConfig(t *testing.T) (config map[string]any, state string) {
	t.Helper()
	f := newControllerFixture(t)
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	state = f.path("state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	config = map[string]any{
		"enabled": true, "host": "studio", "controller": "127.0.0.1:9", "state": state,
		"controller_certificate": f.path("controller.crt"),
		"certificate":            f.path("studio.crt"),
		"key":                    f.write("studio.key", f.studio.keyPEM, 0o600),
		"label":                  "zerobill-linux", "profile": "standard",
		"owners": []map[string]any{{"id": 1, "login": "acme", "token_file": f.write("host.token", []byte("synthetic-token"), 0o600),
			"repositories": []map[string]any{{"id": 10, "name": "acme/app",
				"workflows": map[string][]string{".github/workflows/ci.yml": {reviewedSHA}}}},
			"signing_public_key": f.write("owner.pub", pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644)}},
		"profiles": map[string]any{"standard": map[string]any{"memory_mib": 4096, "cpus": 2, "overhead_mib": 256}},
	}
	calibration := map[string]any{"os_margin_mib": 2048, "service_url": "http://127.0.0.1:9/", "service_limit": "1s",
		"service_recover": "500ms", "horizon": "2m"}
	if runtime.GOOS == "darwin" {
		config["slots"] = []map[string]any{{"instance": "ci-1", "profile": "standard"}}
		config["limactl"], config["lima_base"] = "/usr/local/bin/limactl", "ci-base"
		calibration["disk_mbps"] = map[string]any{"elevated": 100, "severe": 500}
	} else {
		config["slots"] = []map[string]any{{"unit": "zerobill-slot1.service", "profile": "standard"}}
		config["systemctl"] = "/usr/bin/systemctl"
		config["credential_dir"] = f.path("jit")
		if err := os.Mkdir(f.path("jit"), 0o700); err != nil {
			t.Fatal(err)
		}
		calibration["memory_stall"] = map[string]any{"elevated": 5, "severe": 20}
		calibration["io_stall"] = map[string]any{"elevated": 10, "severe": 40}
	}
	config["calibration"] = calibration
	return config, state
}

func writeHostConfig(t *testing.T, state string, config map[string]any) string {
	t.Helper()
	raw, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(state), "host.yaml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHostCommandIsDisabledByDefault(t *testing.T) {
	config, state := hostConfig(t)
	delete(config, "enabled")
	path := writeHostConfig(t, state, config)
	for _, command := range []string{"init", "run", "watchdog"} {
		if err := hostCommand(context.Background(), []string{command, path}, io.Discard); err == nil || !strings.Contains(err.Error(), "disabled") {
			t.Errorf("%s: %v", command, err)
		}
	}
	if left, err := os.ReadDir(state); err != nil || len(left) != 0 {
		t.Fatalf("a disabled host wrote %v: %v", left, err)
	}
	for _, args := range [][]string{nil, {"run"}, {"start", path}, {"run", path, "--force"}} {
		if err := hostCommand(context.Background(), args, io.Discard); err == nil || err.Error() != hostUsage {
			t.Errorf("%q: %v", args, err)
		}
	}
}

// The command sets no guest driver: init prepares state, run refuses.
func TestHostCommandRunIsUnavailable(t *testing.T) {
	config, state := hostConfig(t)
	path := writeHostConfig(t, state, config)
	if out, err := hostProcess("init", path).CombinedOutput(); err != nil {
		t.Fatalf("init: %v: %s", err, out)
	}
	out, err := hostProcess("run", path).CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "guest lifecycle is unavailable") {
		t.Fatalf("run: %v: %s", err, out)
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"ledger.json", "runners.json", "slots.json"}; !slices.Equal(names, want) {
		t.Fatalf("state %v, want %v", names, want)
	}
}

func TestHostCommandWatchdogStopsOnSignal(t *testing.T) {
	config, state := hostConfig(t)
	config["slots"] = []map[string]any{{"unit": "zerobill-slot1.service", "profile": "standard"}}
	cmd := hostProcess("watchdog", writeHostConfig(t, state, config), "ZEROBILL_TEST_HOST_FAKE_BOOT=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	beat := filepath.Join(state, "heartbeat")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(beat); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) || time.Now().After(deadline) {
			t.Fatal("no heartbeat:", err)
		}
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal("unclean exit:", err)
	}
}
