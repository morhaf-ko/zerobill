# Proposal

## Why

One slot runs one job at a time, so a second queued job waits. Running two at once has no passing live comparison. That open question should not hold back the [one-runner qualification](../archive/2027-01-02-add-resource-aware-runner-routing/proposal.md), so it lives here.

## What Changes

- Starts only after the one-slot change records go at [R8](../archive/2027-01-02-add-resource-aware-runner-routing/tasks.md#r8-one-slot-go-or-no-go).
- R2: accept two slots only with overlapping jobs and a faster pair than one slot.
- R7: test three slots only after two pass.
- Carries over the R2 and R7 criteria, the negative findings and the live records.
- Changes no code, route or credential.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

The [one-slot change](../archive/2027-01-02-add-resource-aware-runner-routing/proposal.md#capabilities) introduced both capabilities. This change only adds requirements to them.

- `runner-admission`: qualifying more than one concurrent guest.
- `compatible-job-routing`: overlap and queueing on one shared label.

## Impact

Host operation and measurement on Studio, after new approvals. Until this change passes, the proven capacity stays at one slot.
