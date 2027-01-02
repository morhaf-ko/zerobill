package main

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/localdrain"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// drainHost is a synthetic host under a real supervisor, ledger and drain
// socket, for zerobill drain processes to reach.
type drainHost struct {
	guestHost // Start, Withdraw and Destroy; no test offers a job

	t                   *testing.T
	socket, key, ledger string
	secret              string // the key file's body, which nothing may print
	name                string // the host the supervisor answers to
	sup                 *supervisor.Supervisor
	stop                func()

	mu     sync.Mutex // the fields below
	at     time.Time
	boot   string
	stale  bool
	listed []supervisor.GuestState // in the inventory, so no receipt
}

func (s *drainHost) Observe(context.Context) (supervisor.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := s.at
	if s.stale {
		at = at.Add(-time.Minute)
	}
	return supervisor.Observation{At: at, Watchdog: s.at, Boot: s.boot, AvailableMiB: 1 << 16, CPUs: 16,
		ServiceLatency: time.Millisecond, Complete: true, Guests: s.listed}, nil
}

func (s *drainHost) change(do func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	do()
}

func signingPEM(t *testing.T, seed byte) []byte {
	t.Helper()
	raw := make([]byte, ed25519.SeedSize)
	raw[0] = seed
	der, err := x509.MarshalPKCS8PrivateKey(ed25519.NewKeyFromSeed(raw))
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func writeKey(t *testing.T, content []byte, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "launcher.key")
	if err := os.WriteFile(path, content, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func newDrainHost(t *testing.T, name string) *drainHost {
	t.Helper()
	// Socket paths are limited to about 100 bytes, which t.TempDir can exceed.
	dir, err := os.MkdirTemp("", "zb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	content := signingPEM(t, 9)
	s := &drainHost{t: t, name: name, socket: filepath.Join(dir, "drain.sock"), key: writeKey(t, content, 0o600),
		ledger: filepath.Join(t.TempDir(), "ledger.json"), secret: strings.Split(string(content), "\n")[1], boot: "boot-1"}
	if err := supervisor.Init(s.ledger); err != nil {
		t.Fatal(err)
	}
	s.start()
	t.Cleanup(func() { s.stop() })
	return s
}

// start runs a supervisor on the ledger until stop, as a restart would.
func (s *drainHost) start() {
	s.t.Helper()
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 9
	owner := make([]byte, ed25519.PublicKeySize)
	sup, err := supervisor.Open(supervisor.Config{
		Host: s.name, Launcher: ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey),
		Owners:   map[int64]supervisor.Owner{1: {Key: owner, Repos: []int64{10}}},
		Profiles: map[string]supervisor.Profile{"linux": {RAMMiB: 4096, CPUs: 2, OverheadMiB: 256}},
		Linux:    2, OSMarginMiB: 2048, ServiceLimit: 100 * time.Millisecond, ServiceRecover: 50 * time.Millisecond,
	}, s.ledger, s)
	if err != nil {
		s.t.Fatal(err)
	}
	server, err := localdrain.Listen(s.socket, sup)
	if err != nil {
		s.t.Fatal(err)
	}
	served, quit, done := make(chan error, 1), make(chan struct{}), make(chan struct{})
	go func() { served <- server.Serve() }()
	go func() {
		defer close(done)
		for {
			now := time.Now()
			s.change(func() { s.at = now })
			if _, err := sup.Tick(context.Background(), now); err != nil {
				s.t.Error(err)
				return
			}
			select {
			case <-quit:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	s.sup = sup
	s.stop = sync.OnceFunc(func() {
		close(quit)
		<-done
		server.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			s.t.Error(err)
		}
		sup.Close()
	})
	s.eventually("sampled", func() bool { return s.state("").Boot != "" })
}

func (s *drainHost) eventually(what string, ok func() bool) {
	s.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			s.t.Fatal("never:", what)
		}
	}
}

func (s *drainHost) state(holder string) supervisor.DrainState {
	s.t.Helper()
	st, err := s.sup.DrainState(holder)
	if err != nil {
		s.t.Fatal(err)
	}
	return st
}

func (s *drainHost) closed() string {
	s.t.Helper()
	st, err := s.sup.Status()
	if err != nil {
		s.t.Fatal(err)
	}
	return st.Closed
}

// zerobill runs this test binary as the command, through main.
func zerobill(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "ZEROBILL_TEST_MAIN=1")
	return cmd
}

type finished struct {
	code int
	out  string
}

// launch starts cmd in its own process group and returns how it ends.
func (s *drainHost) launch(cmd *exec.Cmd) <-chan finished {
	s.t.Helper()
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	ended, exited := make(chan finished, 1), make(chan struct{})
	go func() {
		defer close(exited)
		err := cmd.Wait()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			s.t.Error(err)
		}
		if strings.Contains(out.String(), s.secret) {
			s.t.Error("printed the key")
		}
		ended <- finished{cmd.ProcessState.ExitCode(), out.String()}
	}()
	s.t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
	})
	return ended
}

func (s *drainHost) await(ended <-chan finished, code int, text string) {
	s.t.Helper()
	select {
	case got := <-ended:
		if got.code != code || !strings.Contains(got.out, text) {
			s.t.Fatalf("exit %d, want %d with %q:\n%s", got.code, code, text, got.out)
		}
	case <-time.After(30 * time.Second):
		s.t.Fatal("still running, want", text)
	}
}

func (s *drainHost) acquire(holder string, timeout ...string) <-chan finished {
	s.t.Helper()
	return s.launch(zerobill(append([]string{"drain", "acquire", s.name, s.socket, s.key, holder}, timeout...)...))
}

func (s *drainHost) resume(holder string) <-chan finished {
	s.t.Helper()
	return s.launch(zerobill("drain", "resume", s.name, s.socket, s.key, holder))
}

func TestDrainReopensOnlyWhenEveryHolderResumes(t *testing.T) {
	for _, host := range []string{"studio", "casa"} {
		t.Run(host, func(t *testing.T) {
			s := newDrainHost(t, host)
			first, second := s.acquire("ai"), s.acquire("render", "1m")
			s.await(first, 0, "ai: released")
			s.await(second, 0, "render: released")
			s.await(s.resume("ai"), 0, "ai: resumed")
			time.Sleep(50 * time.Millisecond)
			if s.closed() != "exclusive" || s.state("ai").Held || !s.state("render").Held {
				t.Fatal("one resume ended the other drain:", s.closed())
			}
			s.await(s.resume("render"), 0, "render: resumed")
			s.eventually("admission reopened", func() bool { return s.closed() == "" })
		})
	}
}

// A request is signed for the host named on the command line, so it moves
// nothing on the other one.
func TestDrainRefusesTheOtherHost(t *testing.T) {
	for actual, named := range map[string]string{"studio": "casa", "casa": "studio"} {
		t.Run(named+" at "+actual, func(t *testing.T) {
			s := newDrainHost(t, actual)
			for _, verb := range []string{"acquire", "resume"} {
				err := drainCommand(context.Background(), []string{verb, named, s.socket, s.key, "ai"}, io.Discard)
				if err == nil || !strings.Contains(err.Error(), "wrong host") {
					t.Errorf("%s: %v", verb, err)
				}
			}
			if st := s.state("ai"); st.Held || st.Seq != 0 {
				t.Fatalf("the other host's request changed the drain: %+v", st)
			}
		})
	}
}

func TestDrainWithoutReceiptStaysUntilResumed(t *testing.T) {
	for name, block := range map[string]func(*drainHost){
		"stale sample":       func(s *drainHost) { s.stale = true },
		"guest still listed": func(s *drainHost) { s.listed = []supervisor.GuestState{{Name: "other"}} },
	} {
		t.Run(name, func(t *testing.T) {
			s := newDrainHost(t, "studio")
			s.change(func() { block(s) })
			s.await(s.acquire("ai", "1500ms"), 1, `no receipt, and holder "ai" may stay drained`)

			for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
				cmd := zerobill("drain", "acquire", s.name, s.socket, s.key, sig.String())
				ended := s.launch(cmd)
				s.eventually("drain held", func() bool { return s.state(sig.String()).Held })
				if err := cmd.Process.Signal(sig); err != nil {
					t.Fatal(err)
				}
				s.await(ended, 1, "no receipt")
			}
			time.Sleep(50 * time.Millisecond)
			for _, holder := range []string{"ai", "interrupt", "terminated"} {
				if !s.state(holder).Held {
					t.Fatal("resumed by itself:", holder)
				}
			}
		})
	}
}

func TestDrainAcrossSupervisorRestartAndReboot(t *testing.T) {
	s := newDrainHost(t, "studio")
	s.change(func() { s.listed = []supervisor.GuestState{{Name: "other"}} })
	waiting := s.acquire("ai")
	s.eventually("drain held", func() bool { return s.state("ai").Held })
	s.stop()
	s.await(waiting, 1, "no receipt")
	s.await(s.acquire("ai"), 1, "no receipt")
	s.await(s.resume("ai"), 1, `resume unconfirmed for holder "ai"`)

	s.change(func() { s.listed = nil })
	s.start()
	if !s.state("ai").Held {
		t.Fatal("the restart lost the drain")
	}
	s.await(s.acquire("ai", "1m"), 0, "ai: released")

	s.change(func() { s.listed = []supervisor.GuestState{{Name: "other"}} })
	waiting = s.acquire("render")
	s.eventually("drain held", func() bool { return s.state("render").Held })
	s.change(func() { s.boot = "boot-2" })
	s.await(waiting, 1, "rebooted")
}

func TestDrainFailsClosed(t *testing.T) {
	s := newDrainHost(t, "studio")
	public := writeKey(t, []byte("-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n"), 0o600)
	content := signingPEM(t, 9)
	absent := filepath.Join(filepath.Dir(s.socket), "absent.sock")
	for name, c := range map[string]struct {
		socket, key, holder, want string
	}{
		"no socket":       {absent, s.key, "ai", "no such file"},
		"wrong key":       {s.socket, writeKey(t, signingPEM(t, 1), 0o600), "ai", "not authenticated"},
		"shared key file": {s.socket, writeKey(t, content, 0o644), "ai", "chmod 600"},
		"public key":      {s.socket, public, "ai", "PRIVATE KEY"},
		"relative key":    {s.socket, "launcher.key", "ai", "absolute path"},
		"key as argument": {s.socket, string(content), "ai", "absolute path"},
		"empty holder":    {s.socket, s.key, "", "malformed"},
		"long holder":     {s.socket, s.key, strings.Repeat("a", 65), "malformed"},
	} {
		for _, verb := range []string{"acquire", "resume"} {
			err := drainCommand(context.Background(), []string{verb, "studio", c.socket, c.key, c.holder}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), s.secret) {
				t.Errorf("%s %s: %v", verb, name, err)
			}
		}
	}
	for _, args := range [][]string{nil, {"acquire"}, {"acquire", "studio", s.socket, s.key},
		{"resume", "studio", s.socket, s.key, "ai", "1m"}, {"release", "studio", s.socket, s.key, "ai"},
		{"acquire", "studio", s.socket, s.key, "ai", "1m", "--", "true"},
		{"acquire", s.socket, s.key, "ai"}, {"acquire", s.socket, s.key, "ai", "1m"}, {"resume", s.socket, s.key, "ai"},
		{"acquire", "", s.socket, s.key, "ai"}, {"acquire", "Studio", s.socket, s.key, "ai"},
		{"resume", "mac", s.socket, s.key, "ai"}} {
		if err := drainCommand(context.Background(), args, io.Discard); err == nil || err.Error() != drainUsage {
			t.Errorf("%q: %v", args, err)
		}
	}
	for _, timeout := range []string{"soon", "0s", "-1m"} {
		if err := drainCommand(context.Background(), []string{"acquire", "studio", s.socket, s.key, "ai", timeout}, io.Discard); err == nil {
			t.Error("accepted", timeout)
		}
	}
	if err := os.Chmod(filepath.Dir(s.socket), 0o750); err != nil {
		t.Fatal(err)
	}
	s.await(s.acquire("ai"), 1, "0700")
	if st := s.state("ai"); st.Held || st.Seq != 0 {
		t.Fatalf("a refused command changed the drain: %+v", st)
	}
}

// launcher returns the script in docs/local-drain.md, so the documented signal
// handling is what runs, with zerobill on its PATH.
func (s *drainHost) launcher(workload ...string) *exec.Cmd {
	s.t.Helper()
	doc, err := os.ReadFile("../../docs/local-drain.md")
	if err != nil {
		s.t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?s)```bash\n(#!/bin/bash\n.*?)```").FindAllSubmatch(doc, -1)
	if len(blocks) != 1 {
		s.t.Fatal("want one launcher script in docs/local-drain.md, got", len(blocks))
	}
	bin := s.t.TempDir()
	self, err := os.Executable()
	if err != nil {
		s.t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "zerobill")); err != nil {
		s.t.Fatal(err)
	}
	script := filepath.Join(bin, "with-studio")
	if err := os.WriteFile(script, blocks[0][1], 0o700); err != nil {
		s.t.Fatal(err)
	}
	// Linux has no lockf; flock takes the same lock on the same descriptor.
	if _, err := exec.LookPath("lockf"); err != nil {
		shim := []byte("#!/bin/sh\nexec flock -w \"$3\" \"$4\"\n")
		if err := os.WriteFile(filepath.Join(bin, "lockf"), shim, 0o700); err != nil {
			s.t.Fatal(err)
		}
	}
	cmd := exec.Command(script, workload...)
	// HOME holds the lock: the same for one host's jobs, never the developer's.
	cmd.Env = append(os.Environ(), "ZEROBILL_TEST_MAIN=1", "PATH="+bin+":"+os.Getenv("PATH"),
		"HOME="+filepath.Dir(s.ledger), "DRAIN_SOCKET="+s.socket, "DRAIN_KEY="+s.key, "WITH_STUDIO_HOLDER=")
	return cmd
}

// holders counts the drains the launcher's own holder names would show: the
// ledger is the only list of them.
func (s *drainHost) holders() []string {
	s.t.Helper()
	raw, err := os.ReadFile(s.ledger)
	if err != nil {
		s.t.Fatal(err)
	}
	return regexp.MustCompile(`local-\d+-\d+`).FindAllString(string(raw), -1)
}

// job is a workload that runs until the file finish exists.
func job(t *testing.T) (workload []string, started, finish string) {
	dir := t.TempDir()
	started, finish = filepath.Join(dir, "started"), filepath.Join(dir, "finish")
	return []string{"/bin/sh", "-c", `: >"$0"; while [ ! -e "$1" ]; do sleep 0.02; done; exit 3`, started, finish}, started, finish
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestDocumentedLauncherResumesOnlyAfterItsWorkloadExits(t *testing.T) {
	for name, c := range map[string]struct {
		signal syscall.Signal
		code   int
	}{"no signal": {0, 3}, "terminated": {syscall.SIGTERM, 143}, "hung up": {syscall.SIGHUP, 129}} {
		t.Run(name, func(t *testing.T) {
			s := newDrainHost(t, "studio")
			workload, started, finish := job(t)
			cmd := s.launcher(workload...)
			ended := s.launch(cmd)
			s.eventually("workload started", func() bool { return exists(started) })
			if c.signal != 0 {
				// The shell alone, as a kill of the launcher's PID would.
				if err := cmd.Process.Signal(c.signal); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case got := <-ended:
				t.Fatalf("launcher left its workload running: %+v", got)
			case <-time.After(200 * time.Millisecond):
			}
			if len(s.holders()) != 1 || s.closed() != "exclusive" {
				t.Fatal("resumed under a running workload:", s.holders(), s.closed())
			}
			if err := os.WriteFile(finish, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			s.await(ended, c.code, ": resumed")
			if left := s.holders(); len(left) != 0 {
				t.Fatal("left drained:", left)
			}
		})
	}
}

func TestDocumentedLauncherRunsOneJobAtATime(t *testing.T) {
	s := newDrainHost(t, "studio")
	workload, started, finish := job(t)
	// The running job calls with-studio itself, which must not wait for its own lock.
	inner := s.launcher("true").Path
	first := s.launcher(append([]string{"/bin/sh", "-c", `"$0" true && exec "$@"`, inner}, workload...)...)
	firstEnded := s.launch(first)
	s.eventually("first job started", func() bool { return exists(started) })

	next, nextStarted, nextFinish := job(t)
	secondEnded := s.launch(s.launcher(next...))
	time.Sleep(500 * time.Millisecond)
	if exists(nextStarted) || len(s.holders()) != 1 {
		t.Fatal("the second job ran or drained beside the first:", s.holders())
	}
	// The lock outlives a killed launcher for as long as its job runs.
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if exists(nextStarted) {
		t.Fatal("the second job ran beside the orphaned first")
	}
	if err := os.WriteFile(finish, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.eventually("second job started", func() bool { return exists(nextStarted) })
	if err := os.WriteFile(nextFinish, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.await(firstEnded, -1, "")
	s.await(secondEnded, 3, "waiting for running job local-")
}

func TestDocumentedLauncherInterruptedBeforeItsReceiptRunsNothing(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			s := newDrainHost(t, "studio")
			s.change(func() { s.stale = true })
			workload, started, _ := job(t)
			cmd := s.launcher(workload...)
			ended := s.launch(cmd)
			s.eventually("drain held", func() bool { return len(s.holders()) == 1 })
			// The whole group, as a terminal or a service manager signals it.
			if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
				t.Fatal(err)
			}
			s.await(ended, 128+int(sig), ": resumed")
			if left := s.holders(); len(left) != 0 || exists(started) {
				t.Fatal("left drained or ran without a receipt:", left)
			}
		})
	}
}
