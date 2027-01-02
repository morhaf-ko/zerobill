## ADDED Requirements

### Requirement: Bound local CI by a fixed size

A Mac shared with AI work SHALL serve the fallback label from one VM with a fixed CPU and memory size. AI work SHALL NOT wait for CI. The VM SHALL NOT reach the host, the local network or host credentials, and SHALL serve one owner's private repositories only.

#### Scenario: AI work starts during a CI job

- **WHEN** AI work starts while the local runner is busy
- **THEN** the AI work starts at once and the CI job finishes within the VM's fixed size

#### Scenario: The free minutes are spent

- **WHEN** no hosted provider has free capacity
- **THEN** new jobs use the local runner's label and no paid minute is used

#### Scenario: The operator needs the whole machine

- **WHEN** the operator stops the local runner after its current job
- **THEN** later local jobs wait until it returns and none is cancelled
