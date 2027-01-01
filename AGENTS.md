# Agent guide

zerobill is a Go CLI and controller that routes private GitHub Actions jobs to free runner capacity by writing repository variables such as `CI_RUNNER`. Read [README.md](README.md) for setup, [docs/reference.md](docs/reference.md) for config, routing and failure contracts, and [CONTRIBUTING.md](CONTRIBUTING.md) for contribution rules.

## Code

- `internal/policy` picks routes and stays pure: no I/O, no clock reads. `internal/collect`, `internal/discover` and `internal/github` read GitHub, `internal/apply` writes variables and recovers jobs, `internal/notify` posts webhooks, and `cmd/zerobill` wires the commands.
- Add a test with each behaviour change. Tests serve recorded GitHub responses through `httptest`, so they need no credentials.
- Track spec changes with OpenSpec under `openspec/`.

## Checks

Run `go vet ./...` and `go test -race ./...`. Both run against local fixtures and need no credentials or live services. Container, release and private-repository acceptance gates are separate and listed in [docs/testing.md](docs/testing.md).

## Running zerobill

Do not run zerobill against a real owner unless the operator asks. Preview is not free of side effects. Without `--apply`:

- `run` and `status --refresh` read live GitHub data using `GITHUB_TOKEN`, `GH_TOKEN` or the stored GitHub CLI login.
- When `notify` is configured, a routing change in `run` sends a real message marked `[log only]`, and a restart can repeat it.
- With Blacksmith enabled, both commands can update the local usage cache (`cache.json`).
- `status --refresh` can save `status-refresh.json` even with Blacksmith disabled. Isolate config and state as [docs/testing.md](docs/testing.md#local-testing) shows.

With `hosted_first_repositories` set, the last three points do not apply: neither command writes a file or sends a message ([hosted-first shadow](docs/reference.md#hosted-first-shadow)). They still read live GitHub data.

`run --apply` also writes routing variables in connected private repositories, sends low-capacity and recovery warnings, and records applied state. It can cancel or force-cancel an entire eligible workflow run and request a rerun of failed jobs. Only one applied controller may manage an owner.

## Operator boundaries

The operator owns `--apply` runs, pauses, real webhooks, credentials and token scopes, provider spending limits, releases, deployments and this repository's `CI_RUNNER` and `RELEASE_RUNNER` variables. Keep tokens, real repository names and live logs out of code, examples and issues.
