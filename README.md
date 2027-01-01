# zerobill

[![CI](https://github.com/morhaf-ko/zerobill/actions/workflows/ci.yml/badge.svg)](https://github.com/morhaf-ko/zerobill/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/morhaf-ko/zerobill)](https://github.com/morhaf-ko/zerobill/releases/latest)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

**Make your free GitHub Actions minutes last longer.**

zerobill prefers your self-hosted runner when it is usable, then shares available
GitHub and optional Blacksmith free minutes. Connect each private workflow with
one repository variable:

```yaml
runs-on: ${{ vars.CI_RUNNER }}
```

[Connect your first workflow](docs/getting-started.md) ·
[Run with Docker or systemd](docs/service.md) · [Configuration](docs/reference.md)

## How it works

Run one zerobill controller on a computer that stays on. It reads runner status
and usage from GitHub, then updates `CI_RUNNER` in the private repositories whose
workflows use that variable. GitHub Actions schedules jobs on the selected label.

```mermaid
flowchart LR
    Z[zerobill controller] -->|reads runner status and usage| G[GitHub API]
    Z -->|updates CI_RUNNER| W[Your private workflows]
    W -->|runs-on| R[Self-hosted or hosted runner]
```

Your own runner is optional. Without one, zerobill can balance GitHub and Blacksmith
allowances. With GitHub alone, it stops selecting hosted capacity at the reserve.
A laptop runner can stay out by using a different label and a name outside the
configured prefix. zerobill never provisions runners or turns machines on.

Checks run every 5 minutes by default, configurable down to 1 minute. With
`run --apply`, zerobill also cancels and reruns eligible jobs stalled on an
unavailable self-hosted label. If cancellation is unsafe or the replacement
route cannot be verified, the check logs the reason once per run attempt.

## Installation

Choose one installation method. Prebuilt binaries support macOS and Linux on
Intel/AMD (`amd64`) and ARM (`arm64`); Go is only required when building from source.

### With mise

With [mise](https://mise.jdx.dev) activated in your shell:

```sh
mise use -g github:morhaf-ko/zerobill@latest
zerobill version
```

The GitHub backend downloads the release archive for your platform. Update with
`mise upgrade github:morhaf-ko/zerobill`. A mise `latest` setting uses the newest
installed version; it does not download updates on every invocation.

### From a release archive

Download the archive for your operating system and architecture, along with
`checksums.txt`, from [the latest release](https://github.com/morhaf-ko/zerobill/releases/latest).
Verify the archive's SHA-256 against `checksums.txt`, extract it, and place the
`zerobill` executable in a directory on your `PATH`. Check it with `zerobill version`.
Repeat with a newer archive to update. The archive also includes the documentation
and example config.

### From source

With [Go](https://go.dev/doc/install) installed:

```sh
go install github.com/morhaf-ko/zerobill/cmd/zerobill@latest
zerobill version
```

Ensure Go's binary directory (`go env GOBIN`, or `$(go env GOPATH)/bin` when empty)
is on your `PATH`. Rerun the install command to update.

## Try it

After installing zerobill and the [GitHub CLI](https://cli.github.com/), run:

```sh
gh auth login --hostname github.com
zerobill init
zerobill status --refresh
```

Init asks for your GitHub owner and optional providers. It creates a config with
commented defaults and preserves existing files. Status reports the account and
credential source, explains missing access, and prints repository-specific next
commands. Before connecting a workflow, an incomplete status is expected.

Follow the [getting started guide](docs/getting-started.md) to initialize
`CI_RUNNER`, connect one workflow and test a real job. Then preview decisions:

```sh
zerobill run
```

After reviewing the choices, stop preview with Ctrl+C and enable routing:

```sh
zerobill run --apply
```

Installing the CLI does not start a service. Keep that process running, or use the
[Docker Compose or native Linux service instructions](docs/service.md). Configure
and authenticate on that machine; a laptop command does not control a VPS instance.
Run only one applied controller per GitHub owner.

Run `zerobill status` for tables showing capacity, reserves, and the last applied runner. It reads
local state without contacting GitHub. Use `zerobill status --refresh` for live
usage and setup diagnostics.

The first Blacksmith scan reads this month's job history and can take several
minutes. Live status prints progress; the controller's first routing log appears
after the scan finishes. Preserve its state volume so later checks use the cache.

## Providers and access

| Provider | What you set up | What zerobill reads |
| --- | --- | --- |
| GitHub | Private-repository and billing access | GitHub's billing report; with Blacksmith enabled, also job history when the report lags |
| Self-hosted, optional | A GitHub Actions runner or an ARC scale set | GitHub runner status and queued jobs |
| Blacksmith, optional | The [Blacksmith GitHub App](https://www.blacksmith.sh/) | GitHub job labels and durations; usage is an estimate |

The credential order is `GITHUB_TOKEN`, then `GH_TOKEN`, then the stored GitHub CLI
login. An environment token overrides the account shown by `gh auth status`.
`zerobill status --refresh` prints the selected source and next steps when access fails.
Organization roles and available billing reports also matter; adding token scopes
alone cannot fix every access problem. See [token permissions](SECURITY.md).

Blacksmith needs its GitHub App, but zerobill uses no Blacksmith API key or CLI.
For your own machine, follow the [self-hosted runner guide](docs/homelab.md).

## Config and defaults

Only `owner` is required. Init writes your choices and comments out optional
defaults. Uncomment an option to change it:

```yaml
owner: your-org

# Optional label shared only by machines you want used automatically.
# self_hosted_label: home-ci
# self_hosted_on_demand: false

# Enable after installing the Blacksmith GitHub App.
# blacksmith: false

# Keep a reserve, such as 5, unless a GitHub budget blocks paid usage. Unset means 5.
github_reserve_percent: 0
# blacksmith_reserve_percent: 0
# alert_remaining_percent: 20
# check_interval: 5m
# queue_timeout: 2m
# notify: https://ntfy.sh/your-topic
```

The [config example](examples/config.yaml) and [reference](docs/reference.md) explain
ranges and environment settings. Upgrading from v0.3.5 or earlier requires renaming
`runner` to `self_hosted_label`, or `ZEROBILL_RUNNER` to
`ZEROBILL_SELF_HOSTED_LABEL`. Old names fail with a migration message.

### Actions Runner Controller

Set `self_hosted_label` to the scale-set name (for example, `home-ci`) and
`self_hosted_name_prefix` to `home-ci-runner-`. ZeroBill can then detect online
scale-set runners even when GitHub reports no labels. See the [ARC setup example](docs/homelab.md#actions-runner-controller).

## Routing and spending protection

ZeroBill uses this order for the shared `CI_RUNNER` route.

1. Prefer usable matching self-hosted capacity.
2. Otherwise select the hosted provider with the lowest fraction of its usable
   allowance consumed. Init sets both reserves to 0%, so all 2,000 GitHub and
   3,000 Blacksmith minutes are usable. A config or container that does not set
   the GitHub reserve keeps 5%, which leaves 1,900 GitHub minutes usable.
3. Stop selecting a tier at its reserve. Then use the optional
   [self-hosted fallback](docs/homelab.md#a-second-machine-as-the-last-resort).
   When no eligible capacity remains, jobs queue on reserved label `zerobill-wait`.

[Hosted-first routing](docs/reference.md#hosted-first-repositories) spends
confirmed free hosted minutes before the dynamic-capacity controller's pool, for
one [designated owner per billing account](docs/reference.md#billing-accounts).
It is off by default. Verify billing and fallback in a private trial before rollout.

Use `fallback_only_repositories` to route selected repositories’ `CI_RUNNER`
directly to the fallback pool. The [routing reference](docs/reference.md#routing)
describes the repository overrides.

By default a matching runner must be registered and online. Set
`self_hosted_on_demand: true` only for a pool that creates runners per job.
A job waiting past `queue_timeout` makes the pool unavailable. Returning
self-hosted capacity bypasses the 15-minute hold between hosted choices.
See the [availability rules](docs/reference.md#how-a-runner-counts-as-down).

Configure `notify` for routing-change messages and low-capacity warnings. The
default warning is at 20% of each provider’s full allowance remaining. The warning
threshold and both reserves are configurable. [Alert details](docs/reference.md#config) include
restart deduplication and delivery behavior.

zerobill reduces paid overflow risk; it cannot guarantee zero charges. Usage may
lag, running jobs continue, fixed-label workflows bypass routing, and failed API
reads or a stopped controller leave the last variable values in place. Configure
provider spending limits separately. GitHub's budget must have
[Stop usage when budget limit is reached](https://docs.github.com/en/billing/how-tos/set-up-budgets)
enabled. Without that hard limit, set `github_reserve_percent: 5` to absorb
reporting lag. zerobill does not verify provider limits or manage storage charges.

If GitHub blocks jobs before its usage report reaches the limit, run
`zerobill pause github`, and `zerobill resume github` after the allowance resets.
Both take effect at the next check. Rerun a blocked job only once the variable its
`runs-on` uses, such as `CI_RUNNER`, shows an available runner instead of
`zerobill-wait`.

Blacksmith and self-hosted runners still depend on GitHub Actions scheduling.
Automatic hosted-provider outage detection is not implemented. See
[balancing and outages](docs/reference.md#hosted-balancing-and-outages) for manual
provider pauses and their limits.

## Documentation and support

| Guide | Use it to |
| --- | --- |
| [Getting started](docs/getting-started.md) | Connect one private repository and verify its first job |
| [Service setup](docs/service.md) | Run continuously, update, inspect logs and stop |
| [Self-hosted runners](docs/homelab.md) | Set up a runner or use an existing GARM/ARC pool |
| [Reference](docs/reference.md) | Look up config, permissions, routing and failure behavior |
| [Testing](docs/testing.md) | Test unreleased code and isolated provider scenarios |

Report reproducible bugs or suggest improvements through
[GitHub issues](https://github.com/morhaf-ko/zerobill/issues). Include your version
and sanitized diagnostics; keep credentials and private repository details out.
Report vulnerabilities through [private security reporting](SECURITY.md).

Contributions follow [CONTRIBUTING.md](CONTRIBUTING.md). The project is
[MIT licensed](LICENSE).
