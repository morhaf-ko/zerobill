## ADDED Requirements

### Requirement: Use the same runners first and last

When the same runners carry the primary and the fallback label, the service SHALL prefer the primary label, use free hosted capacity while a primary job has waited past the queue timeout, and select the fallback label when no free hosted capacity is left. It SHALL NOT use paid minutes.

#### Scenario: The runners are full and free minutes are left

- **WHEN** a job has waited on the primary label past the queue timeout and a hosted tier has free minutes
- **THEN** new jobs use that hosted tier

#### Scenario: The runners are full and the free minutes are spent

- **WHEN** a job has waited on the primary label past the queue timeout and no hosted tier has free minutes
- **THEN** new jobs queue on the fallback label and the same runners finish them

### Requirement: Bound local CI by a fixed size

A Mac shared with AI work SHALL run its CI in VMs with a fixed number, CPU count and memory size. AI work SHALL NOT wait for CI. The VMs SHALL NOT reach the host, the local network or host credentials, and SHALL serve one owner's private repositories only.

#### Scenario: AI work starts while every runner is busy

- **WHEN** AI work starts while all local runners have a job
- **THEN** the AI work starts at once and the jobs finish within the VMs' fixed size
