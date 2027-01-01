package registration

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// oneUnit is one systemd slot with a probe and a fence that always have proof.
type oneUnit struct {
	mu          sync.Mutex
	active      bool
	stops, held int // stop requests, and MiB the slot still holds
}

func (u *oneUnit) run(_ context.Context, _ []byte, _ string, args ...string) ([]byte, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch args[0] {
	case "start", "stop":
		if args[0] == "stop" {
			u.stops++
		}
		u.active = args[0] == "start"
		return nil, nil
	}
	state := "inactive"
	if u.active {
		state = "active"
	}
	return []byte("Id=zb.service\nLoadState=loaded\nActiveState=" + state +
		"\nUnitFileState=static\nRestart=no\nNeedDaemonReload=no\nSendSIGKILL=no\nSlice=-.slice\nMemoryHigh=infinity\nMemoryMax=4294967296\nCPUQuotaPerSecUSec=2s\n"), nil
}

func (u *oneUnit) Sample(context.Context) (linuxhost.Sample, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := time.Now()
	return linuxhost.Sample{At: now, Watchdog: now, Boot: "boot", ServiceLatency: time.Millisecond, AvailableMiB: 8192, CPUs: 4, ResidentMiB: map[string]int{"zb.service": u.held}}, nil
}

func (u *oneUnit) Exclude(_ context.Context, slot, runner string) (linuxhost.Exclusion, error) {
	return linuxhost.Exclusion{Slot: slot, Runner: runner, CheckedAt: time.Now(), ListenerExcluded: true, NoWorker: true}, nil
}

func (u *oneUnit) Restore(context.Context, string, string) error { return nil }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
	}
}

// One queued job goes through the real Linux host with this package as its
// Authority: register, listen, take the job, finish, and free the slot.
func TestOneJobThroughTheLinuxHost(t *testing.T) {
	f, r, _ := setup(t)
	dir, unit := t.TempDir(), &oneUnit{}
	record := filepath.Join(dir, "slots.json")
	if err := linuxhost.Init(record); err != nil {
		t.Fatal(err)
	}
	h, err := linuxhost.Open(linuxhost.Config{Enabled: true, Host: "studio", Repos: map[int64][]int64{1: {10}},
		Slots:     []linuxhost.Slot{{Profile: "standard", MemoryMiB: 4096, CPUs: 2, Unit: "zb.service"}},
		Systemctl: "/usr/bin/systemctl", CredentialDir: filepath.Join(dir, "jit")}, record, r, unit, unit, unit.run)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	guest := supervisor.Guest{Name: "zb-1", Owner: 1, Profile: "standard", RAMMiB: 4608, CPUs: 2, Want: supervisor.Job{Repo: 10}}
	if err := h.Start(t.Context(), guest); err != nil {
		t.Fatal(err)
	}
	observe := func() supervisor.GuestState {
		o, err := h.Observe(t.Context())
		if err != nil || len(o.Guests) != 1 {
			t.Fatalf("observe %+v, %v", o.Guests, err)
		}
		return o.Guests[0]
	}
	eventually(t, "a listener", func() bool { return observe().Ready })
	credential := filepath.Join(dir, "jit", "zb.service.jit")
	if raw, err := os.ReadFile(credential); err != nil || string(raw) != secret {
		t.Fatalf("credential: %v", err)
	}
	if raw, err := os.ReadFile(record); err != nil || strings.Contains(string(raw), secret) {
		t.Fatalf("slot record: %s, %v", raw, err)
	}

	f.set(func(f *fake) { f.assign(101, name) })
	if g := observe(); g.Done || g.Job == nil || g.Job.ID != 8 {
		t.Fatalf("running: %+v", g)
	}
	if busy, err := h.Withdraw(t.Context(), "zb-1"); err != nil || !busy {
		t.Fatalf("withdraw while running: %v, %v", busy, err)
	}

	f.set((*fake).finish)
	unit.mu.Lock()
	unit.active = false
	unit.mu.Unlock()
	if g := observe(); !g.Done || g.Job == nil || g.Job.ID != 8 {
		t.Fatalf("finished: %+v", g)
	}
	if busy, err := h.Withdraw(t.Context(), "zb-1"); err != nil || busy {
		t.Fatalf("withdraw: %v, %v", busy, err)
	}
	eventually(t, "an empty slot", func() bool { return h.Destroy(t.Context(), "zb-1") == nil })
	if _, err := os.Stat(credential); !os.IsNotExist(err) {
		t.Fatalf("credential left behind: %v", err)
	}
	if !slices.Equal(f.deleted, nil) {
		t.Fatalf("deleted %v", f.deleted)
	}
}
