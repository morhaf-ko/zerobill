## Purpose

Let hosts lend idle resources to CI and reclaim them without interrupting jobs.

## ADDED Requirements

### Requirement: Qualify idle concurrency before raising capacity

Concurrency work SHALL start only after a recorded one-slot go. The rollout SHALL compare two identical successful jobs on one idle 2-vCPU slot and two idle 1-vCPU slots at the same revision, memory per guest and cache state. Advancement requires both jobs to finish once, overlap on two slots, shorter total elapsed time than one slot and verified cleanup.

#### Scenario: One slot has no go

- **WHEN** the one-slot decision is missing or records no-go
- **THEN** no concurrency window is approved or run and one slot remains the limit

#### Scenario: Two slots are faster without overlap

- **WHEN** the two-slot pair takes less time than the one-slot pair but the second job starts after the first finishes
- **THEN** the comparison fails, one slot is restored and the blocker is recorded

#### Scenario: Capacity disappears during the idle test

- **WHEN** local work interrupts the trial or a job is cancelled
- **THEN** record an inconclusive comparison, preserve accepted work, restore the last proven capacity and do not promote the configuration

#### Scenario: A comparison fails

- **WHEN** a job fails or runs twice, there is no overlap, the pair is not faster or cleanup cannot be verified
- **THEN** restore the last proven capacity and record the blocker
- **AND** never record the comparison as a success

#### Scenario: Three jobs compete for capacity

- **WHEN** three eligible jobs arrive with sufficient capacity
- **THEN** count concurrency as proven only if the latest start precedes the earliest finish and each job succeeds once

### Requirement: Limit each higher slot count to its own evidence

Three slots SHALL NOT be tested before two slots pass. At most three disposable guests SHALL run, each serving at most one job. One-slot local-priority evidence SHALL NOT qualify a higher count for use beside local work, and the 5% limits SHALL apply at every accepted count.

#### Scenario: Only one slot has local-priority evidence

- **WHEN** two slots pass the idle comparison but have no local-priority trials at that count
- **THEN** two slots are not accepted for use beside local work
