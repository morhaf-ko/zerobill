package main

import (
	"context"
	"errors"
	"io"
	"slices"

	"github.com/morhaf-ko/zerobill/internal/hostagent"
)

// The zero value reads this host and has no guest driver. Tests point it at
// synthetic fixtures; no flag, file or environment sets it.
var hostPlatform hostagent.Platform

const hostUsage = "usage: zerobill host init|run|watchdog CONFIG; see docs/host-agent.md"

// hostCommand is the host's end of the controller command. It reads only its own
// config. watchdog is its own process, so that it outlives a hung run.
func hostCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 2 || !slices.Contains([]string{"init", "run", "watchdog"}, args[0]) {
		return errors.New(hostUsage)
	}
	c, err := hostagent.Load(args[1])
	if err != nil {
		return err
	}
	switch args[0] {
	case "init":
		return c.Init(hostPlatform)
	case "watchdog":
		return c.Watchdog(ctx, hostPlatform)
	}
	return c.Serve(ctx, out, hostPlatform)
}
