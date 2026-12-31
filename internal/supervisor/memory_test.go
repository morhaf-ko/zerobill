package supervisor

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
)

// signedMemory signs a valid lease for the queued demand after replacing its
// memory requirement. An empty value leaves the field out, as a controller from
// before the field does.
func (h *harness) signedMemory(value string) (raw, sig []byte) {
	h.t.Helper()
	encoded, err := json.Marshal(h.lease(1))
	if err != nil {
		h.t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		h.t.Fatal(err)
	}
	delete(fields, "job_memory_mib")
	if value != "" {
		fields["job_memory_mib"] = json.RawMessage(value)
	}
	if raw, err = json.Marshal(fields); err != nil {
		h.t.Fatal(err)
	}
	return raw, ed25519.Sign(h.keys[1], append([]byte(leaseContext), raw...))
}

func (h *harness) sampleOnly() Report {
	h.t.Helper()
	demand := h.demand
	h.demand = nil
	defer func() { h.demand = demand }()
	return h.tick()
}

func TestALeaseWithoutAUsableMemoryRequirementStartsNothing(t *testing.T) {
	for name, c := range map[string]struct{ value, want string }{
		"missing, as before the field": {"", "malformed"},
		"null":                         {"null", "malformed"},
		"zero":                         {"0", "malformed"},
		"negative":                     {"-1", "malformed"},
		"text":                         {`"2048"`, "cannot unmarshal"},
		"fraction":                     {"2048.5", "cannot unmarshal"},
		"overflow":                     {"99999999999999999999", "cannot unmarshal"},
		"more than the profile":        {"4097", "guarantees less than 4097 MiB"},
	} {
		h := newHarness(t)
		h.demand[1] = []Job{linux(10, 1)}
		raw, sig := h.signedMemory(c.value)
		if err := h.s.Accept(h.now, raw, sig); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if r := h.sampleOnly(); r.Started != "" {
			t.Errorf("%s: started %s", name, r.Started)
		}
		h.want()
		if st, _ := h.s.Status(); st.Seq[1] != 0 {
			t.Errorf("%s: recorded a refused lease", name)
		}
	}
}

func TestTheMemoryRequirementIsSigned(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	raw, sig := h.signedMemory("4097")
	lowered := []byte(strings.Replace(string(raw), "4097", "4096", 1))
	if err := h.s.Accept(h.now, lowered, sig); err == nil || !strings.Contains(err.Error(), "not authenticated") {
		t.Fatal("accepted a lowered requirement:", err)
	}
	// A profile that guarantees exactly the requirement is enough.
	raw, sig = h.signedMemory("4096")
	if err := h.s.Accept(h.now, raw, sig); err != nil {
		t.Fatal(err)
	}
	if r := h.sampleOnly(); r.Started != "zb-1" {
		t.Fatalf("%+v", r)
	}
}

func TestEveryJobInALeaseMustMeetTheRequirement(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Profiles["lint"] = Profile{RAMMiB: 1024, CPUs: 1, OverheadMiB: 256} })
	h.demand[1] = []Job{linux(10, 1), {Repo: 10, Run: 100, ID: 2, Attempt: 1, Profile: "lint"}}
	if err := h.accept(h.lease(1)); err == nil || !strings.Contains(err.Error(), "profile lint") {
		t.Fatal(err)
	}
	h.sampleOnly()
	h.want()
}

func TestARefusedLeaseLeavesGuestsAndDrainsAlone(t *testing.T) {
	h := newHarness(t)
	h.running(2)
	for _, value := range []string{"", "8192"} {
		raw, sig := h.signedMemory(value)
		if err := h.s.Accept(h.now, raw, sig); err == nil {
			t.Fatal("accepted", value)
		}
	}
	h.sampleOnly()
	h.want("zb-1", "zb-2")

	if err := h.drain("render", false); err != nil {
		t.Fatal(err)
	}
	raw, sig := h.signedMemory("")
	if err := h.s.Accept(h.now, raw, sig); err == nil {
		t.Fatal("accepted a lease without a requirement")
	}
	r := h.sampleOnly()
	h.want("zb-1")
	if r.Reason != "exclusive" || len(h.host.destroyed) != 1 {
		t.Fatalf("%+v %v", r, h.host.destroyed)
	}
}

func TestARaisedRequirementWithdrawsUnusedListenersAndKeepsRunningWork(t *testing.T) {
	h := newHarness(t)
	h.running(2)
	h.demand = nil
	l := h.lease(1) // no jobs, as a controller that found the host too small sends
	l.JobMemoryMiB = 8192
	if err := h.accept(l); err != nil {
		t.Fatal(err)
	}
	h.tick()
	h.want("zb-1")
}

// Accept has already checked the profile. admit and shed check again where the
// guest is started or kept, so the two cannot drift apart.
func TestAGuaranteeIsRecheckedBeforeStartingOrKeeping(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	h.tick()
	h.want("zb-1")
	h.demand[1] = []Job{linux(10, 1), linux(10, 2)}
	if err := h.accept(h.lease(1)); err != nil {
		t.Fatal(err)
	}
	h.s.cfg.Profiles["linux"] = Profile{RAMMiB: 1024, CPUs: 2, OverheadMiB: 256}
	r := h.sampleOnly()
	if r.Started != "" || r.Reason != "memory" {
		t.Fatalf("%+v", r)
	}
	h.want()
}

// A lease lives in memory. The ledger keeps only its writer and sequence, so a
// restarted agent starts nothing until a lease states the requirement again.
func TestARestartNeedsTheRequirementAgain(t *testing.T) {
	h := newHarness(t)
	h.demand[1] = []Job{linux(10, 1)}
	before := h.lease(1)
	if err := h.accept(before); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if r, err := h.s.Tick(context.Background(), h.now); err != nil || r.Started != "" {
		t.Fatal(r, err)
	}
	if err := h.accept(before); err == nil || !strings.Contains(err.Error(), "replayed") {
		t.Fatal(err)
	}
	raw, sig := h.signedMemory("")
	if err := h.s.Accept(h.now, raw, sig); err == nil {
		t.Fatal("accepted a lease without a requirement")
	}
	if r := h.sampleOnly(); r.Started != "" {
		t.Fatalf("%+v", r)
	}
	h.want()
	if r := h.tick(); r.Started != "zb-1" {
		t.Fatalf("%+v", r)
	}
}
