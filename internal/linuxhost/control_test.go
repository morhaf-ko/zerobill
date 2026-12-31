package linuxhost

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
)

// controlRig is a control over fakeNative. Nothing is executed and every
// request crosses a real socket pair.
type controlRig struct {
	t      *testing.T
	c      *control
	native *fakeNative
	// after runs once a start or stop took effect. An error loses its answer.
	after func() error
}

func newControlRig(t *testing.T) *controlRig {
	t.Helper()
	dir := t.TempDir()
	r := &controlRig{t: t, native: &fakeNative{units: map[string]map[string]string{unit: idleUnit()},
		stdin: map[string]string{}, fail: map[string]error{}}}
	r.c = &control{unit: unit, path: filepath.Join(dir, "state", "slot1.json"), bootID: filepath.Join(dir, "boot_id")}
	r.c.systemd = &systemd{path: systemct, run: func(ctx context.Context, stdin []byte, path string, args ...string) ([]byte, error) {
		changes := args[0] == "start" || args[0] == "stop"
		if changes {
			if want := []string{args[0], "--no-block", "--job-mode=fail", unit}; !slices.Equal(args, want) {
				t.Errorf("command %q, want %q", args, want)
			}
			if st := r.state(); st.Run.Unanswered != args[0] || st.Run.Generation > st.Floor {
				t.Errorf("%s was sent before it was recorded: %+v", args[0], st)
			}
		}
		out, err := r.native.run(ctx, stdin, path, args...)
		if err == nil && changes && r.after != nil {
			if err := r.after(); err != nil {
				return nil, err
			}
		}
		return out, err
	}}
	r.reboot("boot-1")
	if err := InitControl(r.c.path, unit); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, call := range r.native.calls {
			if verb := strings.Fields(call)[1]; verb != "show" && verb != "start" && verb != "stop" {
				t.Errorf("the control ran %q", call)
			}
		}
		if len(r.native.stdin) != 0 {
			t.Error("the control passed input to a command")
		}
		// It holds no registration or other file.
		files, _ := os.ReadDir(filepath.Dir(r.c.path))
		for _, f := range files {
			if f.Name() != "slot1.json" && f.Name() != "slot1.json.lock" {
				t.Errorf("unexpected file %s", f.Name())
			}
		}
	})
	return r
}

func (r *controlRig) state() controlState {
	r.t.Helper()
	st, err := r.c.load()
	if err != nil {
		r.t.Fatal(err)
	}
	return st
}

func (r *controlRig) reboot(id string) {
	r.t.Helper()
	if err := os.WriteFile(r.c.bootID, []byte(id+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// set changes properties of the slot's unit.
func (r *controlRig) set(properties ...string) {
	r.native.set(func(f *fakeNative) {
		for _, p := range properties {
			key, value, _ := strings.Cut(p, "=")
			f.units[unit][key] = value
		}
	})
}

// exit is the unit ending by itself.
func (r *controlRig) exit() { r.set("ActiveState=inactive", "ControlGroup=", "Job=") }

func socketPair(t *testing.T) (client *net.UnixConn, server net.Conn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ends [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "control")
		ends[i], err = net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ends[i].Close() })
	}
	return ends[0].(*net.UnixConn), ends[1]
}

// send serves one connection carrying frame and returns the reply without its
// newline.
func (r *controlRig) send(frame string, wrap ...func(net.Conn) net.Conn) string {
	r.t.Helper()
	client, server := socketPair(r.t)
	for _, w := range wrap {
		server = w(server)
	}
	if _, err := io.WriteString(client, frame); err != nil {
		r.t.Fatal(err)
	}
	if err := client.CloseWrite(); err != nil {
		r.t.Fatal(err)
	}
	if err := r.c.serve(context.Background(), server); err != nil {
		r.t.Log(err)
	}
	reply, err := io.ReadAll(client)
	// An oversized frame leaves bytes unread, which can reset the connection.
	if err != nil && len(frame) <= maxRequest {
		r.t.Fatal(err)
	}
	return strings.TrimSuffix(string(reply), "\n")
}

// expect sends "start N" or "release N" for guest zb-N.
func (r *controlRig) expect(request, want string) {
	r.t.Helper()
	verb, n, _ := strings.Cut(request, " ")
	if got := r.send(verb + " zb-" + n + "\n"); got != want {
		r.t.Fatalf("%s: %q, want %q", request, got, want)
	}
}

func (r *controlRig) commands(starts, stops int) {
	r.t.Helper()
	if got, stopped := r.native.called(" start "), r.native.called(" stop "); got != starts || stopped != stops {
		r.t.Fatalf("%d starts and %d stops, want %d and %d: %v", got, stopped, starts, stops, r.native.calls)
	}
}

func TestControlOneGeneration(t *testing.T) {
	r := newControlRig(t)
	r.expect("start 1", "started")
	r.commands(1, 0)
	r.expect("release 1", "stopping")
	r.expect("release 1", "closed")
	// A lost reply is asked for again and changes nothing.
	r.expect("release 1", "closed")
	r.commands(1, 1)
	if st := r.state(); st.Floor != 1 || st.Run != (controlRun{}) {
		t.Fatalf("state %+v", st)
	}
}

func TestControlStaleAndDuplicate(t *testing.T) {
	r := newControlRig(t)
	r.expect("start 5", "started")
	r.expect("start 5", "refused")
	r.expect("start 4", "refused")
	// Newer, but the unit is not idle.
	r.expect("start 6", "refused")
	// Neither an older nor a newer release stops the running generation.
	r.expect("release 4", "stopping")
	r.expect("release 9", "stopping")
	r.commands(1, 0)
	r.expect("release 5", "stopping")
	r.expect("release 5", "closed")
	r.commands(1, 1)
	// The release of 9 sealed it and all below.
	r.expect("start 9", "refused")
	r.expect("start 10", "started")
	r.expect("release 5", "stopping")
	r.commands(2, 1)
}

func TestControlReleaseBeforeStart(t *testing.T) {
	r := newControlRig(t)
	r.expect("release 3", "closed")
	r.expect("start 3", "refused")
	r.expect("start 2", "refused")
	r.commands(0, 0)
	r.expect("start 4", "started")
}

// A generation that ended by itself is never stopped again, whatever runs later.
func TestControlExit(t *testing.T) {
	r := newControlRig(t)
	r.expect("start 1", "started")
	r.exit()
	r.expect("release 1", "closed")
	r.set("ActiveState=active", "ControlGroup=/system.slice/"+unit)
	r.expect("release 1", "stopping")
	r.commands(1, 0)
	r.exit()
	r.expect("start 2", "started")
}

func TestControlFailedUnit(t *testing.T) {
	r := newControlRig(t)
	r.expect("start 1", "started")
	// SendSIGKILL=no can leave processes behind a failed unit.
	r.native.set(func(f *fakeNative) { f.stuck = true })
	r.expect("release 1", "stopping")
	r.expect("release 1", "stopping")
	r.expect("start 2", "refused")
	r.set("ControlGroup=")
	r.expect("release 1", "closed")
	r.expect("start 2", "started")
}

// systemd stops the unit's StopWhenUnneeded= helpers only after the unit has gone.
// A start sent before that conflicts with their stop, and its refusal would hold
// the slot until a reboot.
func TestControlWaitsForHelpers(t *testing.T) {
	const net, netns = "zerobill-net.service", "zerobill-netns.service"
	r := newControlRig(t)
	r.set("BindsTo=" + net)
	helper := func(name, state, group, bindsTo string) {
		r.native.set(func(f *fakeNative) {
			f.units[name] = map[string]string{"LoadState": "loaded", "ActiveState": state, "ControlGroup": group,
				"StopWhenUnneeded": "yes", "BindsTo": bindsTo}
		})
	}
	helper(net, "inactive", "", netns)
	helper(netns, "inactive", "", "")
	r.expect("start 1", "started")
	r.exit()
	waits := func() {
		t.Helper()
		r.expect("release 1", "stopping")
		r.expect("start 2", "refused")
		r.commands(1, 0)
	}
	helper(net, "deactivating", "/ci.slice/"+net, netns)
	helper(netns, "active", "", "")
	waits()
	// The helper exited and its own dependency is still there.
	helper(net, "inactive", "", netns)
	waits()
	// SendSIGKILL=no can leave a process behind a failed helper.
	helper(net, "failed", "/ci.slice/"+net, netns)
	helper(netns, "inactive", "", "")
	waits()
	helper(net, "failed", "", netns)
	r.expect("release 1", "closed")
	r.expect("start 2", "started")
}

// A helper the unit only wants, such as its credential socket, holds the slot
// while systemd still has to stop it: a start sent meanwhile would run without
// it. Left active with nothing queued, as after a start that another unit
// refused, it harms no later start.
func TestControlWaitsForAWantedHelpersStop(t *testing.T) {
	const socket = "zerobill-jit.socket"
	r := newControlRig(t)
	r.set("Wants=-.mount " + socket)
	helper := func(state, job string) {
		r.native.set(func(f *fakeNative) {
			f.units[socket] = map[string]string{"LoadState": "loaded", "ActiveState": state, "Job": job, "StopWhenUnneeded": "yes"}
		})
	}
	helper("inactive", "")
	r.expect("start 1", "started")
	r.exit()
	for _, stopping := range [][2]string{{"active", "7"}, {"deactivating", ""}} {
		helper(stopping[0], stopping[1])
		r.expect("release 1", "stopping")
		r.expect("start 2", "refused")
		r.commands(1, 0)
	}
	helper("active", "")
	r.expect("release 1", "closed")
	r.expect("start 2", "started")
}

func TestControlQueuedJob(t *testing.T) {
	r := newControlRig(t)
	r.expect("start 1", "started")
	// The start has not run yet.
	r.set("ActiveState=inactive", "ControlGroup=", "Job=12")
	r.expect("release 1", "stopping")
	r.expect("start 2", "refused")
	r.commands(1, 0)
	r.set("ActiveState=active", "ControlGroup=/system.slice/"+unit, "Job=")
	r.expect("release 1", "stopping")
	r.expect("release 1", "closed")
	r.commands(1, 1)
}

// A start or stop whose answer is lost holds the slot until a reboot, however
// idle the unit looks: its job may still arrive.
func TestControlUnanswered(t *testing.T) {
	lost := errors.New("connection to systemd lost")
	for name, lose := range map[string]func(*controlRig){
		"start that took effect": func(r *controlRig) {
			r.after = func() error { return lost }
			r.expect("start 1", "unknown")
		},
		"start that never arrived": func(r *controlRig) {
			r.native.set(func(f *fakeNative) { f.fail[" start "] = lost })
			r.expect("start 1", "unknown")
		},
		"stop that took effect": func(r *controlRig) {
			r.expect("start 1", "started")
			r.after = func() error { return lost }
			r.expect("release 1", "stopping")
		},
		"stop that never arrived": func(r *controlRig) {
			r.expect("start 1", "started")
			r.native.set(func(f *fakeNative) { f.fail[" stop "] = lost })
			r.expect("release 1", "stopping")
		},
		// The process dies inside systemctl.
		"crash": func(r *controlRig) {
			r.after = func() error { panic("killed") }
			func() {
				defer func() { recover() }()
				r.send("start zb-1\n")
				r.t.Fatal("no crash")
			}()
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newControlRig(t)
			lose(r)
			r.after = nil
			r.native.set(func(f *fakeNative) { clear(f.fail) })
			starts, stops := r.native.called(" start "), r.native.called(" stop ")
			idle := func() {
				r.exit()
				r.expect("release 1", "stopping")
				r.expect("start 2", "refused")
				r.commands(starts, stops)
			}
			idle()
			r.set("ActiveState=active", "ControlGroup=/system.slice/"+unit)
			r.expect("release 1", "stopping")
			// A later release seals its generation and settles nothing.
			r.expect("release 2", "stopping")
			// A reboot with the unit active settles nothing either.
			r.reboot("boot-2")
			r.expect("release 1", "stopping")
			r.expect("start 3", "refused")
			r.commands(starts, stops)
			if st := r.state(); st.Run.Unanswered == "" {
				t.Fatalf("state %+v", st)
			}
			r.exit()
			r.expect("release 1", "closed")
			r.expect("start 3", "started")
		})
	}
}

// After a reboot the unit runs nothing this control started.
func TestControlReboot(t *testing.T) {
	r := newControlRig(t)
	r.expect("start 1", "started")
	r.reboot("boot-2")
	r.expect("release 1", "stopping")
	r.commands(1, 0)
	r.exit()
	r.expect("start 1", "refused")
	r.expect("release 1", "closed")
}

func TestControlState(t *testing.T) {
	const none = `{"Generation":0,"Boot":"","Unanswered":""}`
	good := `{"Version":1,"Unit":"` + unit + `","Floor":2,"Run":` + none + `}`
	with := func(old, new string) string { return strings.Replace(good, old, new, 1) }
	run := func(generation, boot, unanswered string) string {
		return with(none, `{"Generation":`+generation+`,"Boot":"`+boot+`","Unanswered":"`+unanswered+`"}`)
	}
	// The cases below differ from a state that is accepted.
	r := newControlRig(t)
	if err := os.WriteFile(r.c.path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	r.expect("start 3", "started")
	for name, raw := range map[string]string{
		"missing": "", "empty": " ", "torn": good[:len(good)-4], "null": "null", "trailing": good + "{}",
		"unknown field": with(`"Floor"`, `"Extra":1,"Floor"`), "version": with(`"Version":1`, `"Version":2`),
		"other unit": with(unit, "other.service"), "run above floor": run("3", "b", ""),
		"run of nothing": run("0", "b", ""), "run without boot": run("1", "", ""),
		"unknown command": run("1", "b", "kill"),
	} {
		t.Run(name, func(t *testing.T) {
			r := newControlRig(t)
			err := os.WriteFile(r.c.path, []byte(raw), 0o600)
			if name == "missing" {
				err = os.Remove(r.c.path)
			}
			if err != nil {
				t.Fatal(err)
			}
			r.expect("start 9", "refused")
			r.expect("release 9", "refused")
			r.commands(0, 0)
			if got, _ := os.ReadFile(r.c.path); string(got) != raw {
				t.Fatalf("state was rewritten as %s", got)
			}
		})
	}
}

// Only save writes the state, so anything it would not have written is refused:
// a lost, null or repeated member must not read as its zero value.
func TestControlDamagedState(t *testing.T) {
	saved := map[string]func(*controlRig){
		"sealed": func(r *controlRig) { r.expect("release 2", "closed") },
		"running": func(r *controlRig) {
			r.expect("start 2", "started")
		},
		"unanswered": func(r *controlRig) {
			r.after = func() error { return errors.New("lost") }
			r.expect("start 2", "unknown")
			r.after = nil
			r.exit()
		},
	}
	member := regexp.MustCompile(`"(Version|Unit|Floor|Generation|Boot|Unanswered)":("[^"]*"|\d+)|"(Run)":\{[^}]*\}`)
	for state, save := range saved {
		written := newControlRig(t)
		save(written)
		raw, err := os.ReadFile(written.c.path)
		if err != nil {
			t.Fatal(err)
		}
		good := string(raw)
		damaged := map[string]string{"space": good + "\n"}
		// Run is matched whole; its members are found inside it.
		found := member.FindAllString(good, -1)
		if i := strings.Index(good, `"Run":{`); i >= 0 {
			found = append(found, member.FindAllString(good[i+len(`"Run":{`):], -1)...)
		}
		for _, m := range found {
			key, _, _ := strings.Cut(m, ":")
			replace := func(with string) string { return strings.Replace(good, m, with, 1) }
			dropped := strings.NewReplacer(",}", "}", "{,", "{", ",,", ",").Replace(replace(""))
			damaged["without "+key] = dropped
			damaged["null "+key] = replace(key + ":null")
			damaged["repeated "+key] = replace(m + "," + m)
			damaged["other case of "+key] = replace(strings.ToLower(key) + m[len(key):])
		}
		for name, bad := range damaged {
			t.Run(state+" "+name, func(t *testing.T) {
				r := newControlRig(t)
				if err := os.WriteFile(r.c.path, []byte(bad), 0o600); err != nil {
					t.Fatal(err)
				}
				r.expect("start 1", "refused")
				r.expect("release 2", "refused")
				r.commands(0, 0)
				if got, _ := os.ReadFile(r.c.path); string(got) != bad {
					t.Fatalf("%s was rewritten as %s", bad, got)
				}
			})
		}
	}
}

func TestControlInit(t *testing.T) {
	r := newControlRig(t)
	r.expect("release 7", "closed")
	if err := InitControl(r.c.path, unit); err == nil {
		t.Fatal("init replaced a state")
	}
	if st := r.state(); st.Floor != 7 {
		t.Fatalf("state %+v", st)
	}
	if err := InitControl(filepath.Join(t.TempDir(), "s.json"), "--all.service"); err == nil {
		t.Fatal("init took an option for a unit")
	}
}

// Each of these lets systemd start the unit by itself, kill it on stop or run
// something other than what is installed.
func TestControlUnfitUnit(t *testing.T) {
	for _, property := range []string{"SendSIGKILL=yes", "NeedDaemonReload=yes", "Restart=always",
		"UnitFileState=enabled", "TriggeredBy=slot.path"} {
		t.Run(property, func(t *testing.T) {
			r := newControlRig(t)
			r.set(property)
			r.expect("start 1", "refused")
			r.commands(0, 0)
		})
	}
}

func TestControlMissingEvidence(t *testing.T) {
	for name, break_ := range map[string]func(*controlRig){
		"unit not loaded": func(r *controlRig) { r.set("LoadState=not-found") },
		"show fails":      func(r *controlRig) { r.native.fail[" show "] = errors.New("no bus") },
		"no boot ID":      func(r *controlRig) { r.reboot("") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newControlRig(t)
			break_(r)
			r.expect("start 1", "refused")
			if got := r.send("release zb-1\n"); got == "closed" {
				t.Fatal("closed without proof")
			}
			r.commands(0, 0)
		})
	}
}

// A stop for a unit systemd no longer knows would fail and hold the slot until a
// reboot.
func TestControlUnloadedUnit(t *testing.T) {
	r := newControlRig(t)
	r.expect("start 1", "started")
	r.exit()
	r.set("LoadState=not-found")
	r.expect("release 1", "stopping")
	r.commands(1, 0)
	r.set("LoadState=loaded")
	r.expect("release 1", "closed")
}

// Nothing is sent to systemd, and nothing closes, unless the state can be
// written.
func TestControlUnwritableState(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	r := newControlRig(t)
	r.expect("release 1", "closed") // creates the lock file
	dir := filepath.Dir(r.c.path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	r.expect("start 2", "refused")
	r.expect("release 2", "refused")
	r.commands(0, 0)
}

// An accepted command whose record cannot be cleared stays unanswered.
func TestControlUnclearedMark(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only directory")
	}
	r := newControlRig(t)
	dir := filepath.Dir(r.c.path)
	r.after = func() error { return os.Chmod(dir, 0o500) }
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	r.expect("start 1", "unknown")
	r.after = nil
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	r.exit()
	r.expect("release 1", "stopping")
	r.expect("start 2", "refused")
}

// A second connection is refused while the first is inside systemctl.
func TestControlConcurrent(t *testing.T) {
	r := newControlRig(t)
	r.native.hold, r.native.held, r.native.release = " start ", make(chan struct{}), make(chan struct{})
	first := make(chan string)
	go func() { first <- r.send("start zb-1\n") }()
	<-r.native.held
	r.expect("release 1", "refused")
	r.expect("start 2", "refused")
	close(r.native.release)
	if got := <-first; got != "started" {
		t.Fatal(got)
	}
	lock, err := atomicfile.Lock(r.c.path)
	if err != nil {
		t.Fatal("the lock was kept:", err)
	}
	lock.Close()
}

func TestControlFrames(t *testing.T) {
	r := newControlRig(t)
	for _, frame := range []string{"", "\n", "start zb-1", "start zb-0\n", "start zb-01\n", "start zb--1\n", "start zb-+1\n",
		"start 1\n", "start zb-\n", "stop zb-1\n", "START zb-1\n", "start  zb-1\n", " start zb-1\n", "start zb-1 \n",
		"start zb-1\r\n", "start zb-1\n\n", "start zb-1\nrelease zb-1\n", "start zb-1\x00\n", "start zb-1 " + unit + "\n",
		"start zb-1 /etc/passwd\n", "start zb-18446744073709551616\n", "release zb-118446744073709551615\n",
		"start zb-1\n" + strings.Repeat("x", 4096)} {
		if got := r.send(frame); got != "refused" && len(frame) <= maxRequest {
			t.Errorf("%q: %q", frame, got)
		}
	}
	if len(r.native.calls) != 0 || r.state().Floor != 0 {
		t.Fatalf("a bad frame acted: %v, %+v", r.native.calls, r.state())
	}
	const longest = "release zb-18446744073709551615\n"
	if len(longest) != maxRequest {
		t.Fatal(len(longest))
	}
	if got := r.send(longest); got != "closed" {
		t.Fatal(got)
	}
}

// trickle reads and, with a short deadline, stands in for a slow connection.
type trickle struct {
	net.Conn
	wait time.Duration
}

func (c trickle) Read(p []byte) (int, error) { return c.Conn.Read(p[:min(1, len(p))]) }

func (c trickle) SetDeadline(t time.Time) error {
	if c.wait != 0 {
		t = time.Now().Add(c.wait)
	}
	return c.Conn.SetDeadline(t)
}

func TestControlPartialIO(t *testing.T) {
	r := newControlRig(t)
	if got := r.send("start zb-1\n", func(c net.Conn) net.Conn { return trickle{Conn: c} }); got != "started" {
		t.Fatal(got)
	}

	// A client that never half-closes is timed out, whatever it sent.
	client, server := socketPair(t)
	if _, err := io.WriteString(client, "release zb-1\n"); err != nil {
		t.Fatal(err)
	}
	if err := r.c.serve(context.Background(), trickle{server, 50 * time.Millisecond}); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
	r.commands(1, 0)

	// A client gone before its reply learns the outcome by asking again.
	client, server = socketPair(t)
	if _, err := io.WriteString(client, "release zb-1\n"); err != nil {
		t.Fatal(err)
	}
	client.Close()
	if err := r.c.serve(context.Background(), server); err == nil {
		t.Fatal("the reply had nowhere to go")
	}
	r.expect("release 1", "closed")
	r.commands(1, 1)
}
