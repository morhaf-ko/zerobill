package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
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
	if os.Getenv("ZEROBILL_TEST_CONTROL") != "" {
		runControlMain()
	}
	command := os.Getenv("ZEROBILL_TEST_HOST")
	if command == "" {
		return
	}
	// A watchdog that must not read the machine running the test.
	if os.Getenv("ZEROBILL_TEST_HOST_FAKE_BOOT") != "" {
		hostPlatform = hostagent.Platform{OS: "linux", Interval: 10 * time.Millisecond,
			ReadFile: func(string) ([]byte, error) { return []byte("boot-1\n"), nil },
			Run: func(context.Context, []byte, string, ...string) ([]byte, error) {
				return nil, errors.New("no systemd in this test")
			}}
	}
	os.Args = []string{"zerobill", "host", command, os.Getenv("ZEROBILL_TEST_HOST_CONFIG")}
	main()
	os.Exit(0)
}

// runControlMain runs the command line as given over a fake systemd, which
// reports what it is asked to change. LISTEN_PID=self stands for what only the
// parent that starts a process, like systemd, can name in advance.
func runControlMain() {
	hostPlatform = hostagent.Platform{
		ReadFile: func(string) ([]byte, error) { return []byte("boot-1\n"), nil },
		Run: func(_ context.Context, _ []byte, path string, args ...string) ([]byte, error) {
			if args[0] != "show" {
				fmt.Println("ran", path, strings.Join(args, " "))
				return nil, nil
			}
			return []byte("Id=zerobill-slot1.service\nLoadState=loaded\nActiveState=inactive\nUnitFileState=static\n" +
				"Restart=no\nNeedDaemonReload=no\nSendSIGKILL=no\n"), nil
		}}
	if os.Getenv("LISTEN_PID") == "self" {
		os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	}
	main()
	os.Exit(0)
}

// slotControl runs zerobill host control with request on a connection at file
// descriptor 3, as an Accept=yes socket passes it. It returns the reply, the
// process output and its exit error.
func slotControl(t *testing.T, listen []string, request string, args ...string) (reply, output string, err error) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	client, server := os.NewFile(uintptr(fds[0]), "client"), os.NewFile(uintptr(fds[1]), "server")
	defer client.Close()
	defer server.Close()
	if _, err := client.WriteString(request); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Shutdown(fds[0], syscall.SHUT_WR); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], append([]string{"host", "control"}, args...)...)
	cmd.Env = append(append(os.Environ(), "ZEROBILL_TEST_CONTROL=1"), listen...)
	cmd.ExtraFiles = []*os.File{server}
	out, err := cmd.CombinedOutput()
	server.Close()
	raw, readErr := io.ReadAll(client)
	// Closing on an unread request can reset the connection.
	if readErr != nil && !errors.Is(readErr, syscall.ECONNRESET) {
		t.Fatal(readErr)
	}
	return string(raw), string(out), err
}

// The privileged end of a slot: state is written once, and one connection from
// systemd gets one answer about the one unit the service names.
func TestHostControlCommand(t *testing.T) {
	const unit = "zerobill-slot1.service"
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	private, open := filepath.Join(dir, "private"), filepath.Join(dir, "open")
	for path, mode := range map[string]os.FileMode{private: 0o700, open: 0o755} {
		if err := errors.Join(os.Mkdir(path, mode), os.Chmod(path, mode)); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(private, "slot1.json")
	systemd := []string{"LISTEN_PID=self", "LISTEN_FDS=1"}

	if _, out, err := slotControl(t, nil, "", "init", unit, state); err != nil {
		t.Fatalf("init: %v: %s", err, out)
	}
	first, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}

	for name, tt := range map[string]struct {
		listen      []string
		args        []string
		reply, want string
	}{
		"init again":            {nil, []string{"init", unit, state}, "", "file exists"},
		"state others can read": {nil, []string{"init", unit, filepath.Join(open, "slot1.json")}, "", "mode 0700"},
		"not from systemd":      {nil, []string{"serve", unit, state}, "", "passed by systemd"},
		"another process's":     {[]string{"LISTEN_PID=1", "LISTEN_FDS=1"}, []string{"serve", unit, state}, "", "passed by systemd"},
		"two descriptors":       {[]string{"LISTEN_PID=self", "LISTEN_FDS=2"}, []string{"serve", unit, state}, "", "passed by systemd"},
		"another unit":          {systemd, []string{"serve", "other.service", state}, "refused\n", "of other.service"},
		"no state":              {systemd, []string{"serve", unit, filepath.Join(private, "none.json")}, "refused\n", "no such file"},
	} {
		reply, out, err := slotControl(t, tt.listen, "start zb-1\n", tt.args...)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || reply != tt.reply || !strings.Contains(out, tt.want) ||
			strings.Contains(out, "ran ") {
			t.Errorf("%s: reply %q, %v: %s", name, reply, err, out)
		}
	}
	if got, err := os.ReadFile(state); err != nil || string(got) != string(first) {
		t.Fatalf("a refusal changed the state: %s, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(private, "none.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("serve made a state: %v", err)
	}

	reply, out, err := slotControl(t, systemd, "start zb-1\n", "serve", unit, state)
	if want := "ran /usr/bin/systemctl start --no-block --job-mode=fail " + unit + "\n"; err != nil ||
		reply != "started\n" || out != want {
		t.Fatalf("start: reply %q, %v: %q", reply, err, out)
	}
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

// Without start_guests, init prepares state and run refuses.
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

// With start_guests, run opens the shipped driver and its three records. This
// machine cannot be measured, so it starts nothing and reaches no GitHub.
func TestHostCommandRunOpensTheGuestDriver(t *testing.T) {
	config, state := hostConfig(t)
	config["host"], config["start_guests"], config["shared_mib"] = "casa", true, 2560
	config["profiles"] = map[string]any{"standard": map[string]any{"memory_mib": 2304, "cpus": 2, "overhead_mib": 256}}
	config["slots"] = []map[string]any{{"unit": "zerobill-slot1.service", "profile": "standard"}}
	config["systemctl"], config["credential_dir"] = "/usr/bin/systemctl", state
	calibration := config["calibration"].(map[string]any)
	calibration["memory_stall"] = map[string]any{"elevated": 5, "severe": 20}
	calibration["io_stall"] = map[string]any{"elevated": 10, "severe": 40}
	path := writeHostConfig(t, state, config)
	if out, err := hostProcess("init", path, "ZEROBILL_TEST_HOST_FAKE_BOOT=1").CombinedOutput(); err != nil {
		t.Fatalf("init: %v: %s", err, out)
	}
	cmd := hostProcess("run", path, "ZEROBILL_TEST_HOST_FAKE_BOOT=1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	lines := bufio.NewScanner(stdout)
	if !lines.Scan() || lines.Text() != `{"event":"running","held":0}` {
		_ = cmd.Wait()
		t.Fatalf("run: %q: %s", lines.Text(), stderr.String())
	}
	// Only the shipped driver's registrar locks this record.
	if _, err := os.Stat(filepath.Join(state, "runners.json.lock")); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	for lines.Scan() {
		if strings.Contains(lines.Text(), "started") {
			t.Error(lines.Text())
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("unclean exit: %v: %s", err, stderr.String())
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
