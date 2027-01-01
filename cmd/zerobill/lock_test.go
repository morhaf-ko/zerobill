package main

import (
	"strings"
	"testing"

	"github.com/morhaf-ko/zerobill/internal/config"
)

// A second applied controller stops before it reads config or contacts GitHub.
func TestOnlyOneAppliedControllerPerStateDirectory(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir, err := config.StateDir()
	if err != nil {
		t.Fatal(err)
	}
	first, err := lockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--apply"}); err == nil || !strings.Contains(err.Error(), "one writer per owner") {
		t.Fatalf("second writer: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := lockState(dir)
	if err != nil {
		t.Fatalf("after the first stopped: %v", err)
	}
	second.Close()
}
