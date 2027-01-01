package linuxhost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withdrawal(c *Config) { c.Withdrawal = true }

func TestWithdrawalIsOffByDefaultAndExcludesAFence(t *testing.T) {
	if (Config{}).Withdrawal {
		t.Fatal("enabled by default")
	}
	cfg := unitConfig("/srv")
	cfg.Withdrawal = true
	for label, open := range map[string]struct {
		cfg       Config
		authority Authority
		fence     Fence
	}{
		"both proofs":   {cfg, &fakeAuthority{}, &fakeFence{}},
		"cannot remove": {cfg, struct{ Authority }{&fakeAuthority{}}, nil},
		"neither proof": {unitConfig("/srv"), &fakeAuthority{}, nil},
	} {
		if _, err := Open(open.cfg, filepath.Join(t.TempDir(), "slots.json"), open.authority, &fakeMeter{}, open.fence, (&fakeNative{}).run); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Error(label, err)
		}
	}
}

func TestWithdrawalNeedsADrainedHost(t *testing.T) {
	r := newRig(t, unitConfig)
	r.start()
	if raw, err := os.ReadFile(r.path); err != nil || strings.Contains(string(raw), "Listener") {
		t.Fatalf("a fenced host changed its record format: %s, %v", raw, err)
	}
	if err := r.host.Close(); err != nil {
		t.Fatal(err)
	}
	cfg := r.cfg
	cfg.Withdrawal = true
	if _, err := Open(cfg, r.path, r.auth, r.meter, nil, r.native.run); err == nil || !strings.Contains(err.Error(), "drain") {
		t.Fatalf("opened over a fenced guest: %v", err)
	}
}

// A guest that was never given a registration has no listener to withdraw.
func TestGuestWithoutARegistrationStops(t *testing.T) {
	r := newRig(t, limaTestConfig, withdrawal)
	r.native.afterBoot = func() { r.meter.set(func(s *Sample) { s.Watchdog = s.At.Add(-fresh) }) }
	r.start()
	if g := r.only(); !g.Done || len(r.auth.registered) != 0 {
		t.Fatalf("%+v, registered %v", g, r.auth.registered)
	}
	if busy, err := r.host.Withdraw(context.Background(), "zb-1"); err != nil || busy {
		t.Fatalf("withdraw: %v, %v", busy, err)
	}
	r.destroy()
	if r.native.called("--tty=false stop "+lane) != 1 || len(r.auth.withdrawn) != 0 {
		t.Fatal(r.native.calls, r.auth.withdrawn)
	}
}

// Once the guest may hold a registration, only a confirmation allows a stop,
// whether or not its launch finished.
func TestGuestWithARegistrationNeedsAConfirmation(t *testing.T) {
	t.Run("failed launch", func(t *testing.T) {
		r := newRig(t, limaTestConfig, withdrawal)
		r.native.fail["sudo systemctl start"] = errors.New("no answer")
		r.start()
		if busy, err := r.host.Withdraw(context.Background(), "zb-1"); err != nil || busy || len(r.auth.withdrawn) != 1 {
			t.Fatalf("withdraw: %v, %v, %v", busy, err, r.auth.withdrawn)
		}
	})
	t.Run("registration gone", func(t *testing.T) {
		r := newRig(t, unitConfig, withdrawal)
		r.start()
		r.auth.set(func(a *fakeAuthority) { a.runners = map[string]*Runner{} })
		r.restart()
		if busy, err := r.host.Withdraw(context.Background(), "zb-1"); err == nil || busy {
			t.Fatalf("withdraw: %v, %v", busy, err)
		}
		if err := r.destroy(); err == nil || r.native.called(" stop ") != 0 || len(r.auth.removed) != 0 {
			t.Fatal(err, r.native.calls, r.auth.removed)
		}
	})
}

// The mark is on disk before the guest can hold the registration.
func TestRegistrationIsMarkedBeforeTheGuestGetsIt(t *testing.T) {
	r := newRig(t, unitConfig, withdrawal)
	r.native.hold, r.native.release, r.native.held = "start --no-block", make(chan struct{}), make(chan struct{})
	if err := r.host.Start(context.Background(), guest("zb-1")); err != nil {
		t.Fatal(err)
	}
	<-r.native.held
	raw, err := os.ReadFile(r.path)
	close(r.native.release)
	r.host.work.Wait()
	if err != nil || !strings.Contains(string(raw), `"Listener":"configured"`) {
		t.Fatalf("%s, %v", raw, err)
	}
}

func TestStudioDrainDuringRegistration(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, limaTestConfig, withdrawal)
	r.auth.onRegister = func() {
		r.auth.runners["studio-zb-1"].Online = false
		r.auth.runners["studio-zb-1"].Offline = true
		r.host.Withdraw(ctx, "zb-1")
	}
	r.start()
	// Apply the Studio policy to the fake VM after interrupting registration.
	r.host.cfg.Tart = &Tart{}
	if busy, err := r.host.Withdraw(ctx, "zb-1"); busy || err != nil {
		t.Fatalf("unconfigured registration blocked drain: busy=%v err=%v", busy, err)
	}
	if len(r.auth.withdrawn) != 1 || r.auth.withdrawn[0] != "studio-zb-1" || len(r.auth.removed) != 0 {
		t.Fatalf("SDK withdrawals %v, removals %v", r.auth.withdrawn, r.auth.removed)
	}
}
