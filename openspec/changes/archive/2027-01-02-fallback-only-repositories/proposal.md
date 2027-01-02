## Why

Some repositories need the existing fallback runner's environment while other repositories can use the shared route. Their workflows should be able to keep using `vars.CI_RUNNER` and the controller's pause and recovery behavior.

## What changes

Add a YAML and environment repository list that restricts `CI_RUNNER` to the configured fallback pool. Match repository names without regard to case and reject conflicting assignments.

## Capabilities

### Modified capabilities

- `self-hosted-fallback`: Allow listed repositories to select the fallback ahead of any other provider.

## Impact

Configuration, route ownership, status output and the existing recovery path.
