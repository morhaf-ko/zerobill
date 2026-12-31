package supervisor

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
)

// contend moves one sample on and lets both owners' leases race, then two Ticks.
// Every lease is in before either Tick, and the second Tick sees no newer sample,
// so the outcome does not depend on scheduling.
func (h *harness) contend() (reasons []string) {
	h.t.Helper()
	h.now = h.now.Add(sampleStep)
	h.host.set(func(f *fakeHost) { f.obs.At, f.obs.Watchdog = h.now, h.now })
	var wg sync.WaitGroup
	for _, owner := range []int64{1, 2} {
		raw, sig, err := SignLease(h.keys[owner], h.lease(owner))
		if err != nil {
			h.t.Fatal(err)
		}
		wg.Go(func() {
			if err := h.s.Accept(h.now, raw, sig); err != nil {
				h.t.Error(err)
			}
		})
	}
	wg.Wait()
	var mu sync.Mutex
	for range 2 {
		wg.Go(func() {
			r, err := h.s.Tick(context.Background(), h.now)
			if err != nil {
				h.t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			reasons = append(reasons, r.Reason)
		})
	}
	wg.Wait()
	return reasons
}

// committed totals what the guests still on the host are charged.
func (h *harness) committed() (ramMiB, cpus int) {
	h.host.mu.Lock()
	defer h.host.mu.Unlock()
	for _, g := range h.host.started {
		if h.host.guests[g.Name] != nil {
			ramMiB, cpus = ramMiB+g.RAMMiB, cpus+g.CPUs
		}
	}
	return ramMiB, cpus
}

func TestAppleAndLinuxContendAcrossOwners(t *testing.T) {
	for _, c := range []struct {
		limit         string // empty when both guests fit
		freeMiB, cpus int
	}{
		{"memory", 15360, 64}, // 12288 MiB of Apple and 4352 of Linux
		{"cpu", 1 << 20, 6},   // 5 CPUs of Apple and 2 of Linux
		{"", 1 << 20, 64},
	} {
		for _, first := range []int64{1, 2} {
			for _, appleFirst := range []bool{true, false} {
				t.Run(fmt.Sprintf("limit=%s/owner=%d/apple=%t", c.limit, first, appleFirst), func(t *testing.T) {
					h := newHarness(t)
					h.host.obs.AvailableMiB, h.host.obs.CPUs = c.freeMiB+h.cfg.OSMarginMiB, c.cpus
					second, repo := 3-first, map[int64]int64{1: 10, 2: 20}
					job := func(owner int64, mac bool, id int64) Job {
						if mac {
							return apple(repo[owner], id)
						}
						return linux(repo[owner], id)
					}
					winner, loser := job(first, appleFirst, 1), job(second, !appleFirst, 2)
					h.demand[first], h.demand[second] = []Job{winner}, []Job{loser}
					h.s.state.LastOwner = second // so the turn is first's

					tick := func() []string {
						t.Helper()
						reasons := h.contend()
						if ram, cpus := h.committed(); ram > c.freeMiB || cpus > c.cpus {
							t.Fatalf("overcommitted: %d MiB, %d CPUs", ram, cpus)
						}
						return reasons
					}
					starts := func(want ...Job) {
						t.Helper()
						var got []Job
						for _, g := range h.host.started {
							got = append(got, g.Want)
						}
						if !slices.Equal(got, want) {
							t.Fatalf("started %+v, want %+v", got, want)
						}
					}

					tick()
					starts(winner)
					reasons := tick()
					if c.limit == "" {
						starts(winner, loser)
						return
					}
					starts(winner)
					if !slices.Contains(reasons, c.limit) {
						t.Fatalf("denied for %v, want %s", reasons, c.limit)
					}

					// The winner keeps the loser out while it runs and until its
					// finished guest has left the inventory.
					h.assign("zb-1", winner)
					tick()
					h.host.lingering = true
					h.finish("zb-1")
					for range 3 {
						tick()
					}
					starts(winner)
					h.host.set(func(f *fakeHost) { f.lingering = false; delete(f.guests, "zb-1") })
					tick()
					starts(winner, loser)

					// Now the other system holds the budget, against the first.
					again := job(first, appleFirst, 3)
					h.demand[first] = []Job{again}
					for range 3 {
						tick()
					}
					starts(winner, loser)
					h.assign("zb-2", loser)
					tick()
					h.finish("zb-2")
					for range 2 {
						tick()
					}
					starts(winner, loser, again)
				})
			}
		}
	}
}
