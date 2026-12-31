package linuxhost

import (
	"errors"
	"testing"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// attest makes the meter vouch for the running slot without reading it, which
// no shipped meter can.
func attest(s *Sample) {
	s.ResidentMiB = map[string]int{unit: 0}
	s.VMsAccounted, s.Unmeasured = true, map[string]bool{lane: true}
}

func TestOnlyAHealthyRunningVMIsUnmeasured(t *testing.T) {
	healthy := func(t *testing.T) *rig {
		t.Helper()
		r := newRig(t, limaTestConfig)
		r.meter.set(attest)
		r.start()
		return r
	}
	r := healthy(t)
	if o := r.observe(); !o.VMsAccounted || !o.Guests[0].Unmeasured || o.Guests[0].ResidentMiB != -1 {
		t.Fatalf("%+v", o)
	}
	r.assign(supervisor.Job{Repo: 10, Run: 100, ID: 1, Attempt: 1})
	if g := r.only(); !g.Unmeasured {
		t.Fatalf("a busy guest: %+v", g)
	}

	runner := func(change func(*Runner)) func(*rig) {
		return func(r *rig) { r.auth.set(func(a *fakeAuthority) { change(a.runners["studio-zb-1"]) }) }
	}
	vm := func(change func(*instance)) func(*rig) {
		return func(r *rig) { r.native.set(func(f *fakeNative) { change(f.instances[lane]) }) }
	}
	meter := func(change func(*Sample)) func(*rig) {
		return func(r *rig) { r.meter.set(func(s *Sample) { attest(s); change(s) }) }
	}
	slot := func(change func(*record)) func(*rig) {
		return func(r *rig) { change(r.host.state.Slots[lane]) }
	}
	for name, spoil := range map[string]func(*rig){
		"the meter cannot account for the VMs": meter(func(s *Sample) { s.VMsAccounted = false }),
		"the meter does not name the slot":     meter(func(s *Sample) { s.Unmeasured = nil }),
		"a negative reading":                   meter(func(s *Sample) { s.ResidentMiB[lane] = -1 }),
		"a reading":                            meter(func(s *Sample) { s.ResidentMiB[lane] = 1 << 20 }),
		"an offline runner":                    runner(func(r *Runner) { r.Online = false }),
		"no registration":                      runner(func(r *Runner) { r.Registered = false }),
		"GitHub unreadable":                    func(r *rig) { r.auth.set(func(a *fakeAuthority) { a.readErr = errors.New("unreachable") }) },
		"a stale GitHub answer":                func(r *rig) { r.auth.set(func(a *fakeAuthority) { a.age = fresh }) },
		"a broken VM":                          vm(func(i *instance) { i.Status = "Broken" }),
		"no host agent":                        vm(func(i *instance) { i.HostAgentPID = 0 }),
		"no driver":                            vm(func(i *instance) { i.DriverPID = 0 }),
		"a stopped VM":                         func(r *rig) { r.exit() },
		"an unfinished launch":                 slot(func(rec *record) { rec.Launched = false }),
		"a stop under way":                     slot(func(rec *record) { rec.Stopping = true }),
		"a withdrawn listener":                 slot(func(rec *record) { rec.Removed = true }),
	} {
		t.Run(name, func(t *testing.T) {
			r := healthy(t)
			spoil(r)
			if g := r.only(); g.Unmeasured {
				t.Fatalf("%+v", g)
			}
		})
	}
}

func TestAVMTheSampleDoesNotNameIsUnaccounted(t *testing.T) {
	r := newRig(t, limaTestConfig)
	// Taken before the VM ran: no VM to account for.
	r.meter.set(func(s *Sample) { s.VMsAccounted = true })
	if !r.observe().VMsAccounted {
		t.Fatal("an empty Mac is unaccounted")
	}
	r.start()
	if o := r.observe(); o.VMsAccounted || o.Guests[0].Unmeasured {
		t.Fatalf("%+v", o)
	}
}

func TestAnInstanceListedTwiceIsAnError(t *testing.T) {
	r := newRig(t, limaTestConfig)
	r.start()
	r.native.set(func(f *fakeNative) { f.instances["again"] = &instance{Name: lane, Status: "Stopped"} })
	if o, err := r.host.Observe(t.Context()); err == nil {
		t.Fatalf("%+v", o)
	}
}
