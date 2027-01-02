## REMOVED Requirements

### Requirement: Finish one private Linux pilot without changing routes

**Reason**: The pilot is finished.
**Migration**: Spending protection and the ban on rerouting by cancellation remain in "Prefer verified free capacity for enrolled Linux jobs".

## MODIFIED Requirements

### Requirement: Trial decisions before activation

Shadow mode SHALL report sample age, commitments, reasons, proposed slots, actual slots and routes without mutating routing, notifications, recovery, registrations or guests. Promotion SHALL require zero interrupted jobs, zero paid minutes and the operator's agreement that local work was not disturbed.

#### Scenario: A trial harms interactive work

- **WHEN** throughput improves but the operator finds that AI or 3D work was disturbed
- **THEN** the operator rolls back, retaining safe service for queued labels through drain
