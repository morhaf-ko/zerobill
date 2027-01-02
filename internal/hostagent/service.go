package hostagent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/control"
	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/localdrain"
	"github.com/morhaf-ko/zerobill/internal/registration"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// ErrUnavailable is Serve's answer to a config without start_guests.
var ErrUnavailable = errors.New("host: the guest lifecycle is unavailable: the config does not set start_guests, " +
	"so this host takes no lease and starts no guest; see docs/host-agent.md")

// Guests drives this host's guests and holds its records until Close.
type Guests interface {
	supervisor.Host
	io.Closer
}

// Platform is what a host command reaches the machine through. The zero value
// reads the real host and drives its guests with OpenGuests. Only tests set it;
// no flag, file or environment does.
type Platform struct {
	OS       string // runtime.GOOS if empty
	Run      linuxhost.Run
	ReadFile func(path string) ([]byte, error)
	Now      func() time.Time
	// Guests opens the only part of a host that can register a runner or start
	// a guest. Nil is OpenGuests. Serve calls it only if the config sets
	// start_guests.
	Guests func(Driver) (Guests, error)
	// Interval replaces the five seconds between ticks and heartbeats.
	Interval time.Duration
}

func (p Platform) os() string { return cmp.Or(p.OS, runtime.GOOS) }

func (p Platform) readers() hostmeter.Readers {
	r := hostmeter.Readers{Run: p.Run, ReadFile: p.ReadFile, Now: p.Now}
	if r.Run == nil {
		r.Run = linuxhost.Exec
	}
	if r.ReadFile == nil {
		r.ReadFile = hostmeter.ReadFile
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	return r
}

// Init writes the empty ledger, slot record and registrar record that Serve and
// its driver require, and refuses to replace any. Use it only with every slot
// empty.
func (c *Config) Init(p Platform) error {
	if _, err := c.check(p); err != nil {
		return err
	}
	// All are checked before any is written: a new, empty slot record beside
	// an old ledger would show committed guests as gone.
	for _, name := range []string{runnersFile, slotsFile, ledgerFile} {
		switch _, err := os.Lstat(c.state(name)); {
		case err == nil:
			return fmt.Errorf("host: %s already exists", c.state(name))
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
	// The ledger comes last: without it a half-initialized host does not run.
	if err := registration.Init(c.state(runnersFile)); err != nil {
		return err
	}
	if err := linuxhost.Init(c.state(slotsFile)); err != nil {
		return err
	}
	return supervisor.Init(c.state(ledgerFile))
}

// Watchdog beats until ctx ends, then returns nil. Run it in a process of its
// own. It returns the first failed beat, after which the host admits nothing.
func (c *Config) Watchdog(ctx context.Context, p Platform) (err error) {
	w, err := hostmeter.OpenWatchdog(c.state(heartbeatFile), p.os(), p.readers())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, w.Close()) }()
	ticker := time.NewTicker(cmp.Or(p.Interval, every))
	defer ticker.Stop()
	for {
		beating, done := context.WithTimeout(ctx, limit)
		err := w.Beat(beating)
		done()
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// event is one line of output.
type event struct {
	Event   string   `json:"event"` // running, tick, controller_lost or stopped
	Reason  string   `json:"reason,omitempty"`
	Started string   `json:"started,omitempty"`
	Alerts  []string `json:"alerts,omitempty"`
	// Memory is what a "memory" tick compared.
	Memory *supervisor.MemoryBudget `json:"memory,omitempty"`
	// Gaps says why the meter could not prove a slot or the watchdog.
	Gaps  map[string]string `json:"gaps,omitempty"`
	Held  int               `json:"held"` // guests still charged
	Error string            `json:"error,omitempty"`
}

// output writes events. A tick that repeats the last one is left out. Memory
// figures move with every sample, so only their presence counts. A lost
// controller is never left out, since it may have connected again in between. A failed write does not end supervision.
type output struct {
	mu   sync.Mutex
	w    io.Writer
	tick []byte
}

func (o *output) write(e event) {
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if e.Event == "tick" {
		if e.Memory != nil {
			e.Memory = &supervisor.MemoryBudget{}
		}
		same, err := json.Marshal(e)
		if err != nil || bytes.Equal(same, o.tick) {
			return
		}
		o.tick = same
	}
	_, _ = o.w.Write(append(raw, '\n'))
}

// Serve supervises the host, answers the controller and, with a launcher key,
// the local drain socket, until ctx ends. It then returns nil and leaves every
// guest as it is. Without start_guests it checks the config and returns
// ErrUnavailable before it opens state, a socket or a connection.
func (c *Config) Serve(ctx context.Context, out io.Writer, p Platform) (err error) {
	h, err := c.check(p)
	if err != nil {
		return err
	}
	if !c.f.StartGuests {
		return ErrUnavailable
	}
	open := p.Guests
	if open == nil {
		open = OpenGuests
	}
	// The record and ledger locks come first: a second process must reach
	// nothing.
	d := h.driver
	d.Slots, d.Runners, d.Meter, d.Run = c.state(slotsFile), c.state(runnersFile), h.meter, p.readers().Run
	guests, err := open(d)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guests.Close()) }()
	sup, err := supervisor.Open(h.supervisor, c.state(ledgerFile), guests)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, sup.Close()) }()
	agent, err := control.NewAgent(c.f.Controller, h.own, h.controller, sup)
	if err != nil {
		return err
	}

	parent := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if h.supervisor.Launcher != nil {
		drain, err := localdrain.Listen(c.state(drainFile), sup)
		if err != nil {
			return err
		}
		served := make(chan struct{})
		go func() {
			defer close(served)
			if err := drain.Serve(); !errors.Is(err, http.ErrServerClosed) {
				cancel(fmt.Errorf("host: serving the drain socket: %w", err))
			}
		}()
		defer func() {
			err = errors.Join(err, drain.Close())
			<-served
		}()
	}

	events := &output{w: out}
	held := func() int {
		st, _ := sup.Status() // fails only once closed
		return len(st.Guests)
	}
	events.write(event{Event: "running", Held: held()})
	_ = run(ctx, cmp.Or(p.Interval, every), limit, agent, h.meter, sup, func(r supervisor.Report, err error) {
		e := event{Event: "tick", Reason: r.Reason, Started: r.Started, Alerts: r.Alerts, Memory: r.Memory, Gaps: h.meter.Gaps(), Held: held()}
		if err != nil {
			e.Error = err.Error()
		}
		events.write(e)
	}, func(err error) {
		events.write(event{Event: "controller_lost", Held: held(), Error: err.Error()})
	}) // it only returns ctx.Err()
	events.write(event{Event: "stopped", Held: held()})
	// A signal gives the context its own cause, so ask who ended it.
	if parent.Err() != nil {
		return nil
	}
	return context.Cause(ctx)
}
