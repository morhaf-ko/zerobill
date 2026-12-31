package policy

import (
	"testing"
	"time"
)

// Synthetic Studio trial sizes from the runner-admission design. Apple shapes
// include 2 GiB and one CPU of VM overhead. The profile stays disabled: these
// tests exercise shadow arithmetic, which grants no lease.
func TestShadowAppleBudget(t *testing.T) {
	type guest struct{ ramMiB, cpus, slots int }
	var (
		apple8   = guest{(8 + 2) * 1024, 4 + 1, 1}
		apple10  = guest{(10 + 2) * 1024, 4 + 1, 1}
		baseline = guest{(12 + 2) * 1024, 4 + 1, 1}
		linux    = guest{4 * 1024, 2, 3}
	)
	const budget = 15 * 1024
	now := time.Unix(100, 0)
	for _, tc := range []struct {
		name                        string
		free, growth, cpus          int
		committedMiB, committedCPUs int
		start                       guest
		want                        int
		reason                      string
	}{
		{"10 GiB plus overhead", apple10.ramMiB, 0, 5, 0, 0, apple10, 1, "eligible"},
		{"10 GiB short of overhead", apple10.ramMiB - 1, 0, 5, 0, 0, apple10, 0, "memory"},
		{"8 GiB plus overhead", apple8.ramMiB, 0, 5, 0, 0, apple8, 1, "eligible"},
		{"8 GiB short of overhead", apple8.ramMiB - 1, 0, 5, 0, 0, apple8, 0, "memory"},
		{"12 GiB baseline alone", budget, 0, 6, 0, 0, baseline, 1, "eligible"},
		{"no CPU left for overhead", budget, 0, 4, 0, 0, apple8, 0, "cpu"},
		{"local growth denies 10 GiB", budget, 3*1024 + 1, 6, 0, 0, apple10, 0, "memory"},
		{"same growth admits 8 GiB", budget, 3*1024 + 1, 6, 0, 0, apple8, 1, "eligible"},

		{"one Linux guest denies 10 GiB", budget, 0, 8, linux.ramMiB, 2, apple10, 0, "memory"},
		{"one Linux guest leaves memory for 8 GiB", budget, 0, 8, linux.ramMiB, 2, apple8, 1, "eligible"},
		{"one Linux guest leaves too few of six CPUs", budget, 0, 6, linux.ramMiB, 2, apple8, 0, "cpu"},
		{"two Linux guests deny 8 GiB", budget, 0, 10, 2 * linux.ramMiB, 4, apple8, 0, "memory"},

		{"10 GiB guest denies Linux", budget, 0, 8, apple10.ramMiB, 5, linux, 0, "memory"},
		{"10 GiB guest denies a second Apple guest", budget, 0, 10, apple10.ramMiB, 5, apple10, 0, "memory"},
		{"8 GiB guest leaves one Linux guest", budget, 0, 8, apple8.ramMiB, 5, linux, 1, "eligible"},
		{"8 GiB guest leaves too few of six CPUs", budget, 0, 6, apple8.ramMiB, 5, linux, 0, "cpu"},
		{"12 GiB baseline denies Linux", budget, 0, 8, baseline.ramMiB, 5, linux, 0, "memory"},
	} {
		sample := HostSample{At: now, FreeMiB: tc.free, GrowthMiB: tc.growth, CPUs: tc.cpus,
			CommittedMiB: tc.committedMiB, CommittedCPUs: tc.committedCPUs,
			ServiceLatency: time.Millisecond, ServiceLimit: time.Second}
		got, reason := ShadowLimit(now, sample, tc.start.ramMiB, tc.start.cpus, tc.start.slots)
		if got != tc.want || reason != tc.reason {
			t.Errorf("%s: got %d %s, want %d %s", tc.name, got, reason, tc.want, tc.reason)
		}
	}
}

func TestShadowAppleDenialAdmitsNothing(t *testing.T) {
	// ShadowLimit's slots argument caps new starts only. A running, starting
	// or idle guest fills the single macOS slot through ShadowStarts.
	if n := ShadowStarts(2, 0, 0, 0, 1); n != 1 {
		t.Fatalf("empty pool: %d", n)
	}
	for _, guest := range [][3]int{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}} {
		if n := ShadowStarts(2, guest[0], guest[1], guest[2], 1); n != 0 {
			t.Errorf("running, starting, idle %v allowed %d more", guest, n)
		}
	}

	jobs := []ShadowJob{
		{Owner: "a", Key: "apple", Studio: true},
		{Owner: "a", Key: "linux", Studio: true, Casa: true},
	}
	claimed := map[string]bool{}
	if got := ProjectBurst(jobs, claimed, 1, 0, ""); len(got) != 1 || got[0].Job.Key != "apple" {
		t.Fatalf("admitted: %+v", got)
	}
	// With no Studio slot the Apple job waits. It takes no Casa slot and does
	// not block the Linux job behind it.
	got := ProjectBurst(jobs, claimed, 0, 2, "")
	if len(got) != 1 || got[0].Job.Key != "linux" || got[0].Host != "casa" || len(claimed) != 0 {
		t.Fatalf("denied: %+v, claims %v", got, claimed)
	}
}
