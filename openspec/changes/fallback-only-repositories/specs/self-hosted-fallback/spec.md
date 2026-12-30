## MODIFIED Requirements

### Requirement: Use the fallback only as the last resort

For the shared `CI_RUNNER` and `BOT_RUNNER` routes, the service SHALL select the fallback only when
the primary self-hosted pool and every hosted tier are unusable. Hosted-only routes
SHALL NOT select it.

#### Scenario: Nothing else has free capacity

- **WHEN** the primary pool is down, the hosted allowances are used up and a fallback
  runner is online
- **THEN** the service writes the fallback label instead of `zerobill-wait`

#### Scenario: Better capacity returns

- **WHEN** the primary pool or a hosted tier becomes usable
- **THEN** the next successful check routes new jobs there

## ADDED Requirements

### Requirement: Route listed repositories only to the fallback

For a private repository listed in `fallback_only_repositories` or
`ZEROBILL_FALLBACK_ONLY_REPOSITORIES`, the service SHALL match the name
case-insensitively under the configured owner and SHALL select only the configured
fallback provider for `CI_RUNNER`. Discovery, assignments, recovery and status SHALL
use the same scope. Other routes SHALL retain their provider order.

#### Scenario: Another provider is available

- **WHEN** a listed repository reads `CI_RUNNER` and the fallback is unpaused
- **THEN** the service selects the fallback label whether the fallback is online or offline

#### Scenario: Fallback is paused

- **WHEN** the fallback is paused for a listed repository
- **THEN** the service selects `zerobill-wait` for its `CI_RUNNER`

#### Scenario: Invalid repository assignment

- **WHEN** the fallback is missing, its label overlaps a built-in hosted runner
  label pattern, a Blacksmith runner label, the primary label or the waiting
  label, or a listed repository is also listed as hosted-only
- **THEN** configuration fails validation
