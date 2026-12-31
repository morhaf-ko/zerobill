package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	dynamic "github.com/morhaf-ko/zerobill/internal/controller"
	"github.com/morhaf-ko/zerobill/internal/dispatch"
	"github.com/morhaf-ko/zerobill/internal/localdrain"
)

const drainUsage = "usage: zerobill drain acquire studio|casa SOCKET KEY HOLDER [TIMEOUT] | zerobill drain resume studio|casa SOCKET KEY HOLDER; see docs/local-drain.md"

// drainCommand is a launcher's or operator's end of the drain socket that
// package localdrain serves; no command serves one. The host is never inferred:
// each request is signed for the one named. Only drain resume gives the host
// back, so a failed, timed-out or interrupted acquire leaves whatever drain the
// host recorded.
func drainCommand(ctx context.Context, args []string, out io.Writer) error {
	acquire := (len(args) == 5 || len(args) == 6) && args[0] == "acquire"
	if !acquire && (len(args) != 5 || args[0] != "resume") {
		return errors.New(drainUsage)
	}
	host, socket, keyFile, holder := args[1], args[2], args[3], args[4]
	if host != dispatch.Studio && host != dispatch.Casa {
		return errors.New(drainUsage)
	}
	// Never echo a KEY that is not a path: someone may have passed the key.
	if !filepath.IsAbs(keyFile) {
		return errors.New("drain: KEY must be the absolute path of the launcher's key file")
	}
	key, err := dynamic.ReadSigningKey(keyFile)
	if err != nil {
		return fmt.Errorf("drain: launcher key: %w", err)
	}
	client := &localdrain.Client{Socket: socket, Host: host, Key: key}
	if !acquire {
		// A supervisor with no sample yet would otherwise be waited on for good.
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := client.Resume(ctx, holder); err != nil {
			// The host may have resumed and only its answer was lost.
			return fmt.Errorf("%w; resume unconfirmed for holder %q, run it again", err, holder)
		}
		_, err = fmt.Fprintf(out, "%s: resumed\n", holder)
		return err
	}
	if len(args) == 6 {
		timeout, err := parseDuration(args[5])
		if err != nil {
			return err
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	if err := client.Drain(ctx, holder); err != nil {
		return fmt.Errorf("%w; no receipt, and holder %q may stay drained until you resume it", err, holder)
	}
	_, err = fmt.Fprintf(out, "%s: released\n", holder)
	return err
}
