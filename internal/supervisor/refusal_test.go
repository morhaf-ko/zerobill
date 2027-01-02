package supervisor

import "testing"

// A refusal for memory reports the numbers it compared, so that one shortfall
// can be told from another. One guest runs in each case.
func TestAMemoryRefusalReportsWhatItCompared(t *testing.T) {
	// The guest's memory is unread, as on Studio: nothing is added back.
	studio := func(available, growth int) (*harness, func()) {
		h := newStudio(t, 3*charge)
		return h, func() {
			h.studio(3 * charge)
			h.host.set(func(f *fakeHost) { f.obs.AvailableMiB, f.obs.GrowthMiB = available, growth })
		}
	}
	// A guest whose memory reads back is added to what is available.
	readable := func() (*harness, func()) {
		h := newHarness(t)
		return h, func() {
			h.host.set(func(f *fakeHost) {
				f.guests["zb-1"].ResidentMiB, f.obs.AvailableMiB = 1000, charge+2048
			})
		}
	}
	for name, c := range map[string]struct {
		host func() (*harness, func())
		want MemoryBudget
	}{
		"too little available": {
			func() (*harness, func()) { return studio(2*charge+1947, 100) },
			MemoryBudget{AvailableMiB: 2*charge + 1947, OSMarginMiB: 2048, GrowthMiB: 100, CommittedMiB: charge, RequestMiB: charge},
		},
		"projected growth": {
			func() (*harness, func()) { return studio(3*charge+2048, charge+1) },
			MemoryBudget{AvailableMiB: 3*charge + 2048, OSMarginMiB: 2048, GrowthMiB: charge + 1, CommittedMiB: charge, RequestMiB: charge},
		},
		"resident memory added back": {
			readable,
			MemoryBudget{AvailableMiB: charge + 2048, ResidentMiB: 1000, OSMarginMiB: 2048, CommittedMiB: charge, RequestMiB: charge},
		},
	} {
		h, change := c.host()
		h.demand[1] = queued(1)
		h.tick()
		h.assign("zb-1", h.demand[1][0])
		h.demand[1] = queued(2)
		change()
		r := h.ticks(3)
		if r.Reason != "memory" || r.Memory == nil || *r.Memory != c.want {
			t.Errorf("%s: %s %+v, want %+v", name, r.Reason, r.Memory, c.want)
		}
	}
}
