// Package hostagent runs one host: it reads the host's config, measures,
// supervises, answers the controller and takes a local launcher's drain. The
// supervisor decides every guest action.
//
// OpenGuests is the guest driver. The opt-in host command uses it only if the
// config also sets start_guests. See docs/host-agent.md.
package hostagent

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/morhaf-ko/zerobill/internal/control"
	"github.com/morhaf-ko/zerobill/internal/hostmeter"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

const (
	every = 5 * time.Second
	// limit bounds one tick, so a hung host or GitHub call cannot end
	// supervision.
	limit = 10 * time.Second
)

// Run collects a measurement and ticks sup every five seconds, and keeps agent
// connected, until ctx ends. Ticks never overlap and never wait for the
// controller. A failed measurement still ticks, which shuts admission.
//
// agent must answer for sup, and sup's host must sample meter. The caller opens
// and closes them, and runs the watchdog in a process of its own.
//
// report gets each tick's result with any measurement or ledger error, on the
// loop, so it must return promptly. lost gets why a controller connection ended,
// on the connection's goroutine.
//
// A tick under way when ctx ends is finished, since cancelling its host calls
// would read as a failing host and withdraw healthy listeners. Guests are left
// as they are.
func Run(ctx context.Context, agent *control.Agent, meter *hostmeter.Meter, sup *supervisor.Supervisor,
	report func(supervisor.Report, error), lost func(error)) error {
	return run(ctx, every, limit, agent, meter, sup, report, lost)
}

func run(ctx context.Context, every, limit time.Duration, agent *control.Agent, meter *hostmeter.Meter,
	sup *supervisor.Supervisor, report func(supervisor.Report, error), lost func(error)) error {
	var connection sync.WaitGroup
	defer connection.Wait()
	connection.Go(func() { _ = agent.Run(ctx, lost) }) // it only returns ctx.Err()

	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		collected := meter.Collect(ctx)
		// A cancelled collection says nothing about the host.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		tick, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
		r, err := sup.Tick(tick, time.Now())
		cancel()
		report(r, errors.Join(collected, err))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
