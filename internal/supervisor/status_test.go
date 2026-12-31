package supervisor

import (
	"context"
	"maps"
	"slices"
	"testing"
)

func casaConfig(c *Config) {
	c.Profiles = map[string]Profile{"linux": {RAMMiB: 2304, CPUs: 1, OverheadMiB: 256}}
	c.Linux, c.MacOS, c.SharedMiB = 2, 0, 5120
}

func TestSharedCeilingMustHoldWithEverySlotFull(t *testing.T) {
	h := newHarness(t, casaConfig)
	h.demand[1] = []Job{linux(10, 1), linux(10, 2), linux(10, 3)}
	h.ticks(5)
	h.want("zb-1", "zb-2")
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Config){
		"a profile one MiB too large": func(c *Config) { c.Profiles["linux"] = Profile{RAMMiB: 2305, CPUs: 1, OverheadMiB: 256} },
		"a third slot":                func(c *Config) { c.Linux = 3 },
		"macOS under the ceiling":     func(c *Config) { c.MacOS = 1 },
	} {
		cfg := testConfig()
		casaConfig(&cfg)
		change(&cfg)
		if _, err := Open(cfg, h.path, h.host); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestSharedCeilingCountsGuestsChargedEarlier(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		casaConfig(c)
		c.Linux = 1
		c.Profiles["linux"] = Profile{RAMMiB: 4096, CPUs: 1, OverheadMiB: 256}
	})
	h.demand[1] = []Job{linux(10, 1)}
	h.ticks(2)
	h.assign("zb-1", h.demand[1][0])
	h.tick()
	// The smaller profile fits twice, but not beside the running 4352 MiB guest.
	casaConfig(&h.cfg)
	h.restart()
	h.demand[1] = append(h.demand[1], linux(10, 2))
	if r := h.ticks(3); r.Reason != "memory" {
		t.Fatalf("%+v", r)
	}
	h.want("zb-1")
}

func TestStatusReportsWhoHoldsEachAttempt(t *testing.T) {
	h := newHarness(t)
	h.host.neverReady = true
	first, second := linux(10, 1), linux(10, 2)
	h.demand[1] = []Job{first, second}
	h.ticks(2)
	h.assign("zb-1", first)
	h.tick()
	st, err := h.s.Status()
	running := Commitment{Owner: 1, Live: true, Running: first.Key(1)}
	want := []Commitment{running, {Owner: 1, Live: true, Listening: second.Key(1)}}
	if err != nil || !maps.EqualFunc(st.Repos, map[int64][]int64{1: {10, 11}, 2: {20}}, slices.Equal) || !slices.Equal(st.Guests, want) || !slices.Equal(st.Served, []string{first.Key(1)}) || st.Seq[1] != h.seq ||
		st.Boot != "boot-1" || st.Closed != "" || st.Slots != 3 || st.ConfiguredSlots != 3 || !maps.Equal(st.Guaranteed, map[string]int{"linux": 4096}) {
		t.Fatalf("%+v %v", st, err)
	}

	// A drain shows at once; a listener still being withdrawn still holds its
	// attempt, and one already removed does not.
	if err := h.drain("ai", false); err != nil {
		t.Fatal(err)
	}
	if st, _ = h.s.Status(); st.Closed != "exclusive" {
		t.Fatalf("%+v", st)
	}
	h.host.withdrawErr = errFake
	h.tick()
	stuck := []Commitment{running, {Owner: 1, Listening: second.Key(1)}}
	if st, _ = h.s.Status(); !slices.Equal(st.Guests, stuck) {
		t.Fatalf("%+v", st.Guests)
	}
	h.host.withdrawErr, h.host.destroyErr = nil, errFake
	h.tick()
	if st, _ = h.s.Status(); !slices.Equal(st.Guests, []Commitment{running, {Owner: 1}}) {
		t.Fatalf("%+v", st.Guests)
	}

	old := h.s
	h.restart()
	if _, err := old.Status(); err == nil {
		t.Fatal("a closed supervisor still reports")
	}
	if st, _ = h.s.Status(); st.Boot != "" {
		t.Fatalf("reported a boot before any sample: %+v", st)
	}
	if _, err := h.s.Tick(context.Background(), h.now); err != nil {
		t.Fatal(err)
	}
}
