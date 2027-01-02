## Purpose

Distribute eligible private work across free hosted capacity and trusted local hosts while preserving owner boundaries and queued work.

## ADDED Requirements

### Requirement: Share one label across qualified slots

After two slots pass, a three-slot trial SHALL queue compatible jobs on one label, overlap at most as many as there are safe slots and leave the rest queued. It SHALL NOT change variables, cancel jobs or use paid fallback to move them.

#### Scenario: Five jobs queue together

- **WHEN** Studio-only mode has exhausted hosted allowances and three healthy Studio slots can serve five eligible queued Linux jobs
- **THEN** three jobs can overlap on one label and the remaining two wait until capacity returns
- **AND** all five finish once without intervening variable changes, cancellations or paid fallback
