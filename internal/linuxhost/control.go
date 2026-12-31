package linuxhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
)

// A control is the privileged end of one systemd slot: a system unit and a state
// file that only trusted service wiring names. It is written for a root socket
// with Accept=yes, where each instance serves one connection with one request,
// ended by a half-close:
//
//	start zb-N     queue a start for generation N
//	release zb-N   refuse later starts up to N, and stop the unit if it runs N
//
// Each is one line. So is the reply: started, closed, stopping, unknown or
// refused. Only closed frees the slot. A client sends no unit, path or
// registration. zerobill host control serves it.
//
// systemd cannot stop one generation of a unit. A refused start can still
// arrive again, so the client must release even a refused generation and
// wait for closed before reusing the slot. An unanswered systemctl request
// blocks reuse until a reboot clears the job queue and the unit is idle.
type control struct {
	systemd *systemd
	unit    string
	path    string // the state file, on storage that survives a reboot
	bootID  string // a file such as /proc/sys/kernel/random/boot_id
	// read reads bootID. Nil is os.ReadFile.
	read func(string) ([]byte, error)
}

const (
	controlVersion = 1
	// maxRequest is the length of "release zb-18446744073709551615\n".
	maxRequest = 32
	// controlIO bounds reading a request and writing its reply.
	controlIO = 5 * time.Second
	controlOp = 30 * time.Second

	replyStarted  = "started"
	replyClosed   = "closed"
	replyStopping = "stopping"
	replyUnknown  = "unknown"
	replyRefused  = "refused"
)

var controlRequest = regexp.MustCompile(`^(start|release) zb-([1-9][0-9]*)\n$`)

type controlState struct {
	Version int
	Unit    string
	// Floor is the highest generation started or released.
	Floor uint64
	Run   controlRun
}

// controlRun is the last start asked for, kept until the unit is found idle. The
// zero value means none. No field is left out when empty, so that a lost one
// cannot pass for empty.
type controlRun struct {
	Generation uint64
	Boot       string
	// Unanswered is the start or stop that systemctl has not confirmed.
	Unanswered string
}

// InitControl writes the first state of a slot and refuses to replace one. Use it
// only while the unit is idle: it forgets every generation seen.
func InitControl(path, unit string) error {
	if !unitName.MatchString(unit) {
		return fmt.Errorf("linuxhost: unit name %q is invalid", unit)
	}
	raw, err := json.Marshal(controlState{Version: controlVersion, Unit: unit})
	if err != nil {
		return err
	}
	return atomicfile.Create(path, raw)
}

// ServeControl answers the one request of conn as the control of the system unit
// whose state InitControl wrote at path, and closes conn. It takes the boot ID
// from readFile and runs /usr/bin/systemctl through run.
func ServeControl(ctx context.Context, conn net.Conn, path, unit string, run Run, readFile func(string) ([]byte, error)) error {
	c := &control{unit: unit, path: path, bootID: "/proc/sys/kernel/random/boot_id", read: readFile,
		systemd: &systemd{run: run, path: "/usr/bin/systemctl"}}
	return c.serve(ctx, conn)
}

// serve answers the one request of a connection and closes it. The error is for
// the service's log; the client gets only the reply.
func (c *control) serve(ctx context.Context, conn net.Conn) error {
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(controlIO)); err != nil {
		return err
	}
	reply := replyRefused
	raw, err := io.ReadAll(io.LimitReader(conn, maxRequest+1))
	if err == nil {
		err = errors.New("linuxhost: malformed request")
		if m := controlRequest.FindSubmatch(raw); m != nil {
			var generation uint64
			if generation, err = strconv.ParseUint(string(m[2]), 10, 64); err == nil {
				ctx, cancel := context.WithTimeout(ctx, controlOp)
				defer cancel()
				reply, err = c.handle(ctx, string(m[1]), generation)
			}
		}
	}
	// systemctl may have outlasted the first deadline.
	deadline := conn.SetDeadline(time.Now().Add(controlIO))
	_, write := io.WriteString(conn, reply+"\n")
	return errors.Join(err, deadline, write)
}

// handle runs one request under the state's lock.
func (c *control) handle(ctx context.Context, verb string, generation uint64) (string, error) {
	// The lock fails at once: a second connection is refused, not queued.
	lock, err := atomicfile.Lock(c.path)
	if err != nil {
		return replyRefused, err
	}
	defer lock.Close()
	st, err := c.load()
	if err != nil {
		return replyRefused, err
	}
	read := c.read
	if read == nil {
		read = os.ReadFile
	}
	raw, err := read(c.bootID)
	boot := strings.TrimSpace(string(raw))
	if err != nil || boot == "" {
		return replyRefused, errors.Join(errors.New("linuxhost: no boot ID"), err)
	}
	units, err := c.systemd.show(ctx, c.unit)
	if err != nil {
		return replyRefused, err
	}
	p := units[c.unit]
	n := unitNative(p)
	helpers, err := c.systemd.helpersHold(ctx, p)
	if err != nil {
		return replyRefused, err
	}
	// A unit systemd does not know as loaded proves nothing.
	idle := p["LoadState"] == "loaded" && !n.running && !helpers
	// Jobs do not survive a reboot, so only one settles an unanswered command.
	if idle && (st.Run.Unanswered == "" || st.Run.Boot != boot) {
		st.Run = controlRun{}
	}
	var blocked error
	if r := st.Run; r.Unanswered != "" {
		blocked = fmt.Errorf("linuxhost: the %s of zb-%d was never answered; reboot, then leave %s idle", r.Unanswered, r.Generation, c.unit)
	}

	if verb == "start" {
		switch {
		case blocked != nil:
			return replyRefused, blocked
		case generation <= st.Floor:
			return replyRefused, fmt.Errorf("linuxhost: zb-%d is not newer than zb-%d", generation, st.Floor)
		case !idle:
			return replyRefused, fmt.Errorf("linuxhost: %s is not loaded and idle with its helpers settled", c.unit)
		case n.autostart || p["NeedDaemonReload"] != "no" || p["SendSIGKILL"] != "no":
			return replyRefused, fmt.Errorf("linuxhost: %s can start on its own, needs a daemon reload or lacks SendSIGKILL=no", c.unit)
		}
		st.Floor, st.Run = generation, controlRun{Generation: generation, Boot: boot}
		switch sent, err := c.ask(ctx, st, "start"); {
		case !sent:
			return replyRefused, err
		case err != nil:
			return replyUnknown, err
		}
		return replyStarted, nil
	}

	st.Floor = max(st.Floor, generation)
	// Only this boot's own start of this generation is stopped. While its job is
	// still queued a stop would conflict with it.
	queued := p["Job"] != "" && p["Job"] != "0"
	if r := st.Run; blocked == nil && r.Generation == generation && r.Boot == boot && n.running && !queued {
		sent, err := c.ask(ctx, st, "stop")
		if !sent {
			return replyRefused, err
		}
		return replyStopping, err
	}
	// The floor is durable before any answer that relies on it.
	if err := c.save(st); err != nil {
		return replyRefused, err
	}
	if !idle || blocked != nil {
		return replyStopping, blocked
	}
	return replyClosed, nil
}

// ask sends one command for st.Run, recorded as unanswered until systemctl has
// accepted it. A true sent means delivery was possible, even on cancellation.
func (c *control) ask(ctx context.Context, st controlState, verb string) (sent bool, err error) {
	st.Run.Unanswered = verb
	if err := c.save(st); err != nil {
		return false, err
	}
	if _, err := c.systemd.systemctl(ctx, verb, "--no-block", "--job-mode=fail", c.unit); err != nil {
		return true, err
	}
	st.Run.Unanswered = ""
	return true, c.save(st)
}

func (c *control) load() (controlState, error) {
	var st controlState
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("linuxhost: control state %s: %w", c.path, err)
	}
	// Only save writes this file. Anything but its exact bytes has lost, repeated
	// or added something that decoding alone would read past.
	written, err := json.Marshal(st)
	if err != nil {
		return st, err
	}
	r := st.Run
	if !bytes.Equal(raw, written) || st.Version != controlVersion || st.Unit != c.unit ||
		r != (controlRun{}) && (r.Generation == 0 || r.Generation > st.Floor || r.Boot == "" ||
			r.Unanswered != "" && r.Unanswered != "start" && r.Unanswered != "stop") {
		return st, fmt.Errorf("linuxhost: control state %s is not a version %d state of %s", c.path, controlVersion, c.unit)
	}
	return st, nil
}

func (c *control) save(st controlState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return atomicfile.Write(c.path, raw)
}
