package policy

import (
	"testing"
	"time"
)

func TestShadowLimit(t *testing.T) {
	now := time.Unix(100, 0)
	base := HostSample{At: now, FreeMiB: 15360, CPUs: 6, ServiceLimit: 100 * time.Millisecond, ServiceLatency: 10 * time.Millisecond}
	for _, tc := range []struct {
		change func(*HostSample)
		want   int
		reason string
	}{
		{func(h *HostSample) {}, 3, "eligible"},
		{func(h *HostSample) { h.CommittedMiB = 8192; h.CommittedCPUs = 4 }, 1, "eligible"},
		{func(h *HostSample) { h.GrowthMiB = 5120 }, 2, "eligible"},
		{func(h *HostSample) { h.GrowthMiB = 12288 }, 0, "memory"},
		{func(h *HostSample) { h.CPUs = 1 }, 0, "cpu"},
		{func(h *HostSample) { h.CommittedMiB = -1 }, 0, "unverified"},
		{func(h *HostSample) { h.At = now.Add(-15 * time.Second) }, 0, "stale"},
		{func(h *HostSample) { h.At = now.Add(time.Second) }, 0, "stale"},
		{func(h *HostSample) { h.Pressure = true }, 0, "pressure"},
		{func(h *HostSample) { h.ServiceLatency = time.Second }, 0, "service"},
		{func(h *HostSample) { h.Exclusive = true; h.At = time.Time{} }, 0, "exclusive"},
	} {
		h := base
		tc.change(&h)
		got, reason := ShadowLimit(now, h, 4096, 2, 3)
		if got != tc.want || reason != tc.reason {
			t.Errorf("%+v => %d %s, want %d %s", h, got, reason, tc.want, tc.reason)
		}
	}
}

func TestShadowStarts(t *testing.T) {
	for _, c := range [][6]int{
		{5, 0, 0, 0, 5, 5}, {5, 2, 1, 1, 5, 1}, {5, 2, 2, 1, 5, 0},
		{5, 2, 0, 0, 0, 0}, {5, 2, 0, 0, 1, 0}, {0, 1, 0, 0, 3, 0}, {2, 0, -1, 0, 3, 0},
	} {
		if got := ShadowStarts(c[0], c[1], c[2], c[3], c[4]); got != c[5] {
			t.Errorf("%v => %d", c, got)
		}
	}
}

func TestProjectBurst(t *testing.T) {
	jobs := []ShadowJob{
		{Owner: "a", Key: "blocked"},
		{Owner: "a", Key: "busy", Studio: true, Casa: true},
		{Owner: "a", Key: "a1", Studio: true, Casa: true},
		{Owner: "a", Key: "a1", Studio: true, Casa: true},
		{Owner: "a", Key: "a2", Studio: true, Casa: true},
		{Owner: "a", Key: "a3", Studio: true, Casa: true},
		{Owner: "b", Key: "b1", Studio: true, Casa: true},
		{Owner: "b", Key: "b2", Studio: true, Casa: true},
		{Owner: "a", Key: "infra", Infrastructure: true, Casa: true},
	}
	claimed := map[string]bool{"busy": true}
	got := ProjectBurst(jobs, claimed, 3, 2, "")
	want := []string{"infra:casa", "a1:studio", "b1:studio", "a2:studio", "b2:casa"}
	if len(got) != len(want) || len(claimed) != 1 {
		t.Fatalf("%+v, claims %v", got, claimed)
	}
	for i, p := range got {
		if p.Job.Key+":"+p.Host != want[i] {
			t.Fatalf("%+v", got)
		}
	}
	if p := ProjectBurst(jobs, claimed, 1, 0, "a"); len(p) != 1 || p[0].Job.Key != "b1" {
		t.Fatal(p)
	}
	if p := ProjectBurst(jobs, claimed, 0, 0, ""); len(p) != 0 {
		t.Fatal(p)
	}
}

func TestScopeReady(t *testing.T) {
	a := ScopeEvidence{"a", "ca", "qa", "sa", "ja", "na", "ba", true}
	b := ScopeEvidence{"b", "cb", "qb", "sb", "jb", "nb", "bb", false}
	if !ScopeReady(a, []ScopeEvidence{a, b}) || ScopeReady(b, []ScopeEvidence{a, b}) {
		t.Fatal("failed owner affected healthy scope")
	}
	for _, change := range []func(*ScopeEvidence){
		func(s *ScopeEvidence) { *s = a },
		func(s *ScopeEvidence) { s.Owner = a.Owner },
		func(s *ScopeEvidence) { s.Credential = a.Credential },
		func(s *ScopeEvidence) { s.APIBudget = a.APIBudget },
		func(s *ScopeEvidence) { s.Journal = a.State },
		func(s *ScopeEvidence) { s.State = a.Journal },
		func(s *ScopeEvidence) { s.Notification = a.Notification },
		func(s *ScopeEvidence) { s.Billing = a.Billing },
	} {
		other := b
		change(&other)
		if ScopeReady(a, []ScopeEvidence{a, other}) {
			t.Fatal("accepted collision")
		}
	}
}

func TestCutoverAndRollback(t *testing.T) {
	for mask := 0; mask < 64; mask++ {
		got := CanSwitchPool(mask&1 != 0, mask&2 != 0, mask&4 != 0, mask&8 != 0, mask&16, mask&32)
		if got != (mask == 15) {
			t.Fatalf("unsafe transition at %d", mask)
		}
	}
}

func TestNativeBurstReconcilesAcrossHosts(t *testing.T) {
	// Five assignments include two running jobs. One guest is starting and
	// one is idle. Both hosts have room but only one more start is needed.
	count := ShadowStarts(5, 2, 1, 1, 5)
	if count != 1 {
		t.Fatal(count)
	}
	pending := []ShadowJob{{Owner: "org", Key: "pool/1", Studio: true, Casa: true}}
	got := ProjectBurst(pending[:count], nil, 1, 1, "")
	if len(got) != 1 {
		t.Fatal(got)
	}
	if n := ShadowStarts(5, 2, 2, 1, 5); n != 0 {
		t.Fatalf("replayed demand: %d", n)
	}
	if n := ShadowStarts(5, 2, 2, 1, 0); n != 0 {
		t.Fatalf("pressure: %d", n)
	}
}

func TestShadowPressureReplay(t *testing.T) {
	// OS-available memory already excludes the resident fraction. Reconstruct
	// the host envelope with verified residency, then charge the entire guest.
	at := time.Unix(100, 0)
	for _, step := range []struct {
		available, resident, swapBefore, swapNow int
		expected                                 int
	}{
		{5120, 5120, 0, 0, 0}, // 10 GiB envelope, 8 committed, no new 4 GiB guest
		{8192, 5120, 0, 0, 1},
		{8192, 5120, 0, 128, 0},
		{8192, 5120, 128, 64, 1},
	} {
		sample := HostSample{At: at, FreeMiB: step.available + step.resident, CommittedMiB: 8192, CPUs: 6, CommittedCPUs: 4, Pressure: step.swapNow > step.swapBefore, ServiceLatency: 3 * time.Millisecond, ServiceLimit: 10 * time.Millisecond}
		if n, reason := ShadowLimit(at, sample, 4096, 2, 1); n != step.expected {
			t.Fatalf("%+v => %d (%s)", step, n, reason)
		}
		at = at.Add(5 * time.Second)
	}
}

func TestPollingClaimsAfterReassignment(t *testing.T) {
	queued := []string{"a", "b", "c", "d", "e"}
	var jobs []ShadowJob
	for _, k := range queued {
		jobs = append(jobs, ShadowJob{Owner: "org", Key: k, Studio: true, Casa: true})
	}
	claims := PollingClaims(queued, []PollingListener{
		{Requested: "b", Actual: "c"}, {Requested: "d"}, {},
	})
	got := ProjectBurst(jobs, claims, 1, 1, "")
	if len(got) != 2 || got[0].Job.Key != "b" || got[1].Job.Key != "e" {
		t.Fatal(got)
	}
}

func TestPollingClaimsSwappedRequest(t *testing.T) {
	// The guest started for "b" took "c". The guest started for "c" now
	// stands idle and covers "b", so neither job needs another start.
	for _, listeners := range [][]PollingListener{
		{{Requested: "b", Actual: "c"}, {Requested: "c"}},
		{{Requested: "c"}, {Requested: "b", Actual: "c"}},
	} {
		if got := PollingClaims([]string{"b", "c"}, listeners); !got["b"] || !got["c"] {
			t.Errorf("%v => %v", listeners, got)
		}
	}
}

func TestCutoverAndRollbackWithPendingWork(t *testing.T) {
	// A pending assignment survives a lost connection. No replacement
	// scheduler can start until both the assignment and writer are cleared.
	for _, from := range []string{"native", "polling"} {
		active := from
		for _, s := range []struct {
			fenced           bool
			pending, unknown int
		}{
			{false, 1, 0}, {false, 0, 1}, {true, 0, 1}, {true, 1, 0}, {false, 0, 0}, {true, 0, 0},
		} {
			if CanSwitchPool(true, true, s.fenced, true, s.pending, s.unknown) {
				if active != from || !s.fenced || s.pending+s.unknown != 0 {
					t.Fatal("overlapping schedulers")
				}
				active = map[string]string{"native": "polling", "polling": "native"}[from]
			}
		}
		if active == from {
			t.Fatal("no handoff after verified drain")
		}
	}
}
