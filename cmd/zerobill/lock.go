package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
)

// lockState makes this process the only applied controller of a state directory.
// The kernel releases the lock when the file closes or the process exits. It
// does not reach a controller with another state directory or on another host.
func lockState(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// atomicfile adds .lock, so this is apply.lock, as earlier releases lock it.
	f, err := atomicfile.Lock(filepath.Join(dir, "apply"))
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("another zerobill run --apply holds %s; run one writer per owner", filepath.Join(dir, "apply.lock"))
	}
	return f, err
}
