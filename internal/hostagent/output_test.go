package hostagent

import (
	"bytes"
	"testing"

	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// The figures of a held refusal move with every sample, which must not turn the
// change-only output into a periodic log. Gaining or losing them is a change.
func TestAHeldMemoryRefusalIsWrittenOnlyWhenItGainsOrLosesFigures(t *testing.T) {
	var out bytes.Buffer
	o := &output{w: &out}
	figures := func(available int) *supervisor.MemoryBudget {
		return &supervisor.MemoryBudget{AvailableMiB: available, OSMarginMiB: 2048, GrowthMiB: 512, CommittedMiB: 4352, RequestMiB: 4352}
	}
	for _, memory := range []*supervisor.MemoryBudget{nil, figures(9000), figures(9001), nil} {
		o.write(event{Event: "tick", Reason: "memory", Held: 1, Memory: memory})
	}
	bare := `{"event":"tick","reason":"memory","held":1}` + "\n"
	want := bare + `{"event":"tick","reason":"memory","memory":{"available_mib":9000,"resident_mib":0,"os_margin_mib":2048,"growth_mib":512,"committed_mib":4352,"request_mib":4352},"held":1}` + "\n" + bare
	if out.String() != want {
		t.Fatalf("wrote %q, want %q", out.String(), want)
	}
}
