## Purpose

Distribute compatible jobs across admitted hosts without widening repository access or spending beyond free allowances.

## ADDED Requirements

### Requirement: Share only compatible capacity

The controller SHALL offer a distinct shared label only to enrolled private repositories with compatible CI jobs. Each slot SHALL have at most one pending or live listener across repositories and count only where eligible. The controller SHALL preserve other routes, provider pauses and repository restrictions and reject conflicting enrollment.

#### Scenario: Five jobs queue together

- **WHEN** three Studio and two Casa slots are ready and five independent compatible jobs queue on the shared label
- **THEN** all five can run concurrently without an intervening variable write

#### Scenario: Infrastructure needs Casa

- **WHEN** a fallback-only repository queues CI while Casa has no safe slot
- **THEN** its route stays on the Casa fallback label even with free hosted minutes or idle Studio guests
- **AND** a paused fallback selects `zerobill-wait` instead

#### Scenario: Only one host reports fresh data

- **WHEN** Studio reports expire while Casa has one confirmed eligible idle runner
- **THEN** only that Casa slot contributes to new shared capacity

### Requirement: Bound overflow and recovery

For enrolled CI the controller SHALL prefer admitted idle shared capacity, then verified free hosted capacity under existing reserves, pauses and holds. Without either it SHALL queue on the shared label if permitted or use `zerobill-wait` if paused. It SHALL preserve verified writes and existing recovery guards. Capacity changes alone SHALL never trigger cancellation.

#### Scenario: A sixth job arrives after the next successful check

- **WHEN** all shared slots are busy and hosted allowances are exhausted, stale or lack confirmed spending protection
- **THEN** no new hosted route or hosted rerun is authorized

#### Scenario: A job already has a label

- **WHEN** the controller selects free hosted overflow after a job queued on the shared label
- **THEN** the queued job retains its label and can start on either matching host
- **AND** a busy or draining host alone does not justify moving the run

### Requirement: Trial decisions before activation

Shadow mode SHALL report sample age, constraints, commitments, recommended and actual slots, route and reason without changing live routing, registration, recovery, notifications or guest state. Promotion SHALL require measured improvement, local workload protection, no interrupted jobs and zero paid minutes.

#### Scenario: The trial harms interactive work

- **WHEN** a trial improves jobs per hour but fails the AI or 3D regression limit
- **THEN** the operator keeps the existing routing policy and disables the trial
