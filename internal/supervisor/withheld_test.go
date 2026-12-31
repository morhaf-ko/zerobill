package supervisor

import "testing"

func TestAWithheldRepositoryLosesItsUnusedListenersAtOnce(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1), linux(10, 2), linux(11, 3)}
	h.ticks(3)
	h.assign("zb-1", h.demand[1][0])
	h.tick()
	h.want("zb-1", "zb-2", "zb-3")

	// The lease is otherwise valid and still names the job. The running guest and
	// the other repository's listener stay, and nothing replaces the withdrawn one.
	h.withheld[1] = []int64{10}
	h.tick()
	h.want("zb-1", "zb-3")
	h.ticks(3)
	h.want("zb-1", "zb-3")

	h.withheld[1] = nil
	h.tick()
	h.want("zb-1", "zb-3", "zb-4")
	// A listener that was listening does not spend one of the job's starts.
	for range maxTries + 1 {
		h.tick()
		h.withheld[1] = []int64{10}
		h.tick()
		h.withheld[1] = nil
		h.tick()
	}
	if got := len(h.names()); got != 3 {
		t.Fatal(h.names())
	}
}
