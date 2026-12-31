package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"strconv"

	"github.com/morhaf-ko/zerobill/internal/hostagent"
)

// The zero value reads this host and uses the shipped guest driver. Tests point it at
// synthetic fixtures; no flag, file or environment sets it.
var hostPlatform hostagent.Platform

const hostUsage = "usage: zerobill host init|run|watchdog CONFIG, or zerobill host control init|serve UNIT STATE; see docs/host-agent.md"

// hostCommand is the host's end of the controller command. It reads only its own
// config. watchdog is its own process, so that it outlives a hung run.
func hostCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 4 && args[0] == "control" {
		return controlCommand(ctx, args[1], args[2], args[3])
	}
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

// controlCommand is the privileged end of one unit slot. It reads no config: the
// service that runs it names the unit and its state.
func controlCommand(ctx context.Context, verb, unit, state string) error {
	switch verb {
	case "init":
		return hostagent.InitControl(unit, state)
	case "serve":
		conn, err := passedConn()
		if err != nil {
			return err
		}
		return hostagent.ServeControl(ctx, hostPlatform, conn, unit, state)
	}
	return errors.New(hostUsage)
}

// passedConn is the one connection systemd passed this process as file
// descriptor 3, as an Accept=yes socket does. Nothing here listens.
func passedConn() (net.Conn, error) {
	refused := errors.New("host: control serve takes exactly one Unix stream connection passed by systemd")
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return nil, refused
	}
	f := os.NewFile(3, "control connection")
	// Closing the original keeps it out of systemctl; conn holds its own.
	defer f.Close()
	conn, err := net.FileConn(f)
	if err != nil {
		return nil, errors.Join(refused, err)
	}
	if conn.LocalAddr().Network() != "unix" {
		conn.Close()
		return nil, refused
	}
	return conn, nil
}
