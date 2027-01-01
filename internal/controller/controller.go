package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/control"
	"github.com/morhaf-ko/zerobill/internal/demand"
	"github.com/morhaf-ko/zerobill/internal/dispatch"
	"github.com/morhaf-ko/zerobill/internal/github"
)

const (
	// renew is how often leases are sent again, a third of their lifetime.
	renew = 10 * time.Second
	// readTimeout bounds one owner's poll, and fresh bounds how long after a
	// poll began its answer may still ask for guests.
	readTimeout = 30 * time.Second
	fresh       = time.Minute
)

// Options replaces what only a test may change. The config cannot set it.
type Options struct {
	API      string        // GitHub API base URL
	Interval time.Duration // replaces both the poll and renewal intervals
}

// Init writes the empty dispatch state that Run requires, and refuses to replace
// one. Use it only while no host holds a lease or guest from an earlier state.
func (c *Controller) Init() error {
	if err := c.cfg.Validate(); err != nil {
		return err
	}
	if c.cfg.StudioOnly {
		return dispatch.InitStudioOnly(c.state)
	}
	if c.cfg.CasaOnly {
		return dispatch.InitCasaOnly(c.state)
	}
	return dispatch.Init(c.state)
}

// view is one owner's last successful poll.
type view struct {
	demand dispatch.Demand
	began  time.Time
}

// current returns the demand of owners whose evidence is still usable.
func current(views map[int64]view, now time.Time) map[int64]dispatch.Demand {
	out := map[int64]dispatch.Demand{}
	for id, v := range views {
		if now.Sub(v.began) < fresh {
			out[id] = v.demand
		}
	}
	return out
}

// ownerNote is why an owner asks for less than it has queued.
type ownerNote struct {
	Error    string           `json:"error,omitempty"`
	Withheld map[int64]string `json:"withheld,omitempty"`
	Alerts   []string         `json:"alerts,omitempty"`
}

// event is one line of output.
type event struct {
	Event string `json:"event"`
	Time  string `json:"time,omitempty"`
	// Attempt to host, then the offers and guests still held and the hosts that
	// could not be read. A rollback waits until the last two are zero.
	Offers     map[string]string    `json:"offers,omitempty"`
	Held       int                  `json:"held"`
	Unreadable int                  `json:"unreadable_hosts"`
	Frozen     bool                 `json:"frozen,omitempty"`
	Owners     map[string]ownerNote `json:"owners,omitempty"`
	Alerts     []string             `json:"alerts,omitempty"`
	Error      string               `json:"error,omitempty"`
}

// Run serves the hosts and renews their leases until ctx ends, then returns nil
// once every goroutine is done and the state is released. It writes a JSON line
// whenever what it reports changes. Outstanding leases expire on their own.
func (c *Controller) Run(ctx context.Context, out io.Writer, opts Options) (err error) {
	poll, every := c.poll, renew
	if opts.Interval > 0 {
		poll, every = opts.Interval, opts.Interval
	}
	server, err := control.NewServer(c.own, c.hosts)
	if err != nil {
		return err
	}
	defer server.Close()
	// The lock comes first: a second controller must not reach the network.
	d, err := dispatch.Open(c.cfg, c.state, server)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	if err := d.Freeze(c.freeze); err != nil {
		return err
	}
	l, err := net.Listen("tcp", c.listen)
	if err != nil {
		return err
	}
	defer l.Close()

	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	served := make(chan error, 1)
	go func() { served <- server.Serve(l) }()
	serving := true
	defer func() {
		cancel()
		wg.Wait()
		server.Close()
		if serving {
			<-served
		}
	}()

	var mu sync.Mutex // guards views and notes
	views, notes := map[int64]view{}, map[string]ownerNote{}
	for _, o := range c.owners {
		gh := github.New(o.token)
		if opts.API != "" {
			gh.BaseURL = opts.API
		}
		gh.EnableBackoff()
		gh.EnableConditionalReads()
		source := demand.Source{Collector: &collect.Collector{GH: gh, Owner: o.login, Org: o.org},
			Scope: o.scope, Profile: c.profile}
		wg.Go(func() {
			for {
				began := time.Now()
				reading, done := context.WithTimeout(ctx, readTimeout)
				asked, queue, err := source.Read(reading)
				done()
				if ctx.Err() != nil {
					return
				}
				mu.Lock()
				if err != nil {
					// An unreadable queue is unknown, so the last answer goes too.
					delete(views, o.id)
					notes[o.login] = ownerNote{Error: "queue unknown: " + err.Error()}
				} else {
					views[o.id] = view{asked, began}
					notes[o.login] = ownerNote{Withheld: queue.Withheld, Alerts: queue.Alerts}
				}
				mu.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-time.After(poll):
				}
			}
		})
	}

	enc := json.NewEncoder(out)
	if err := enc.Encode(map[string]string{"event": "listening", "address": l.Addr().String()}); err != nil {
		return err
	}
	var last []byte
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-served:
			serving = false
			return fmt.Errorf("serving hosts: %w", err)
		case <-tick.C:
		}
		now := time.Now()
		mu.Lock()
		asked, seen := current(views, now), maps.Clone(notes)
		mu.Unlock()
		report, err := d.Tick(ctx, now, asked)
		if ctx.Err() != nil {
			return nil
		}
		line := event{Event: "leases", Offers: report.Offers, Alerts: report.Alerts, Frozen: c.freeze, Owners: map[string]ownerNote{}}
		line.Held, line.Unreadable = d.Outstanding()
		for login, note := range seen {
			if note.Error != "" || len(note.Withheld) > 0 || len(note.Alerts) > 0 {
				line.Owners[login] = note
			}
		}
		if err != nil {
			line.Error = err.Error()
		}
		raw, err := json.Marshal(line)
		if err != nil {
			return err
		}
		if bytes.Equal(raw, last) {
			continue
		}
		last = raw
		line.Time = now.UTC().Format(time.RFC3339)
		if err := enc.Encode(line); err != nil {
			return err
		}
	}
}
