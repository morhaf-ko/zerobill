package linuxhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Run executes one program with an argument list and optional standard input,
// without a shell, and returns its standard output.
type Run func(ctx context.Context, stdin []byte, path string, args ...string) ([]byte, error)

// Exec is the Run used on a real host. The input may hold a registration and a
// program may echo it, so errors carry a bounded part of standard error only for
// calls without input.
func Exec(ctx context.Context, stdin []byte, path string, args ...string) ([]byte, error) {
	var out, fail bytes.Buffer
	cmd := exec.CommandContext(ctx, path, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin) // nil Stderr is discarded
	} else {
		cmd.Stderr = &fail
	}
	cmd.Stdout, cmd.WaitDelay = &out, 10*time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = errors.Join(err, ctx.Err())
		}
		msg := strings.TrimSpace(fail.String())
		return nil, fmt.Errorf("%s %s: %w: %s", path, strings.Join(args, " "), err, msg[max(0, len(msg)-512):])
	}
	return out.Bytes(), nil
}
