package linuxhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

// controlWait covers a control reading the request, running it and writing the
// reply.
const controlWait = 2*controlIO + controlOp

// controllable reports whether a control accepts guest as a generation.
func controllable(guest string) bool {
	_, err := strconv.ParseUint(strings.TrimPrefix(guest, "zb-"), 10, 64)
	return err == nil && controlRequest.MatchString("release "+guest+"\n")
}

// request sends one line to a slot's control and returns all it answered. The
// control may still act on a request whose answer never arrives, so no error
// says that nothing happened.
func request(ctx context.Context, socket, verb, guest string) (reply string, err error) {
	ctx, cancel := context.WithTimeout(ctx, controlWait)
	defer cancel()
	conn, err := new(net.Dialer).DialContext(ctx, "unix", socket)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	// The context only bounds the dial. Closing ends a blocked write or read.
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	_, err = io.WriteString(conn, verb+" "+guest+"\n")
	if err == nil {
		err = conn.(*net.UnixConn).CloseWrite()
	}
	var raw []byte
	if err == nil {
		raw, err = io.ReadAll(io.LimitReader(conn, maxRequest))
	}
	if err != nil {
		return "", errors.Join(err, ctx.Err())
	}
	return string(raw), nil
}

// startUnit asks the control to start guest's generation. Only "started" is
// success. After anything else the start may still happen, until release says
// closed.
func startUnit(ctx context.Context, socket, guest string) error {
	reply, err := request(ctx, socket, "start", guest)
	if err == nil && reply != replyStarted+"\n" {
		err = fmt.Errorf("answered %q", reply)
	}
	if err != nil {
		return fmt.Errorf("linuxhost: control start of %s: %w", guest, err)
	}
	return nil
}

// release asks the control to seal guest's generation and stop it. closed is
// true only for a whole "closed" line.
func release(ctx context.Context, socket, guest string) (closed bool, err error) {
	reply, err := request(ctx, socket, "release", guest)
	switch {
	case err != nil:
	case reply == replyClosed+"\n":
		return true, nil
	case reply == replyStopping+"\n":
		return false, nil
	default:
		err = fmt.Errorf("answered %q", reply)
	}
	return false, fmt.Errorf("linuxhost: control release of %s: %w", guest, err)
}
