# Test before releasing

## Local testing

To test unreleased changes, build the checkout. Installing `@latest` or pulling the
published image tests the latest release instead. Versions through v0.3.5 use the
old `runner` setting; newer configs use `self_hosted_label`.

With Go and Git installed, start from a checkout:

```sh
git clone https://github.com/morhaf-ko/zerobill.git
cd zerobill
go run ./cmd/zerobill version
```

Check out the branch you want to test. If you already have a checkout, use it directly. Create a separate
config so testing does not alter your existing setup:

```sh
export GH_CONFIG_DIR="${GH_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/gh}"
export XDG_CONFIG_HOME="$(mktemp -d)"
export XDG_STATE_HOME="$(mktemp -d)"
go run ./cmd/zerobill init
```

`GH_CONFIG_DIR` preserves your existing GitHub CLI login before changing the XDG
location; only zerobill's config and state are isolated. Run these commands in a separate test shell and close it when done.

Inspect `$XDG_CONFIG_HOME/zerobill/config.yaml`. Only your owner and selected options
should be active; optional defaults are commented. To use an existing config, copy
it into this isolated directory and rename `runner` to `self_hosted_label`.

Status and preview make no GitHub changes and use your normal GitHub credential:

```sh
go run ./cmd/zerobill status --refresh
go run ./cmd/zerobill run
```

Press Ctrl+C to stop preview. Preview writes no GitHub variables, cancels or reruns no
jobs, and saves no decisions. A configured `notify` URL still receives routing-change
messages ending in `[log only]`; leave `notify` unset to preview without outbound
messages. Low-capacity warnings are logged, not sent, until `--apply`. Both commands
can update the local Blacksmith usage cache in the isolated state directory.
`status --refresh` also saves its refresh snapshot there and never sends notifications.

For a local installed command, run `go install ./cmd/zerobill`. This installs the
checkout, bypassing cached `@main` lookups. Only one applied controller may manage
an owner. Do not run this candidate with `--apply` alongside a deployed controller.
For unreleased Docker testing, build a local candidate image; do not use the old
published image with the new settings.

## Private-repository acceptance

Use a dedicated private test repository and a credential restricted to it, with the
organization runner and billing reads zerobill needs. A full-access credential could
let `--apply` discover and update other connected repositories under the owner.
Do not use an existing production controller or shut down a shared runner for this test.

Copy [the acceptance workflow](../examples/acceptance.yml) into
`.github/workflows/acceptance.yml` on the test repository's default branch. It is
manual-only, imports no actions, checks out no code, and runs one bounded diagnostic
job on `CI_RUNNER`. Set up the variable using status's command before dispatching it.
Keep private repository names, credentials and job logs out of public evidence.

Check this sequence with isolated controller config and state:

1. Run `init`; verify defaults, file permissions and overwrite refusal.
2. Run `status --refresh`; follow any access instructions and verify the expected owner,
   credential, private repository and self-hosted label.
3. Run `run --apply` and inspect its log plus the actual `CI_RUNNER` variable.
   Dispatch the acceptance workflow; inspect GitHub's job record to confirm the
   selected labels and successful execution on your self-hosted runner.
4. Pause `runner` on this isolated controller. Wait for its next successful check,
   verify `paused.runner` in the log, and read back the actual `CI_RUNNER` variable.
   Confirm hosted free capacity and provider spending limits before dispatching
   again. Verify actual job labels, runner assignment and execution in GitHub.
   Resume the runner and verify self-hosted preference returns.
5. Stop and restart the controller; verify it uses the same config/state and does
   not send another already-recorded low-capacity warning.

Do not consume an allowance to test exhaustion or send alerts to real operator
webhooks. The local HTTP-fixture journey covers reserve/exhaustion, runner offline,
low-capacity delivery/retry, restart deduplication and failed reads without spending
provider minutes. A live hosted job can still be billed. When a route uses the
intentional `zerobill-wait` label, leave the canary undispatched. The label must
stay unregistered. To inspect a recovery that already happened, compare the
original and rerun attempts in GitHub. Check the migrated job's name, replacement
label, runner assignment and started steps. A controller `rerun` log alone
confirms the label.

## Release gates

Run the repository checks:

```sh
go vet ./...
go test -race ./...
```

CI also checks GoReleaser configuration, workflow syntax and automation security.
The native CLI setup smoke, local container startup and private-repository job
acceptance are separate gates: a green test suite does not prove a deployed service
or a real job ran. Record each as passed, failed or unrun.

Before tagging: merge the reviewed exact head, verify main CI, and verify the
README and examples describe the release's supported config format. After tagging: verify release checksums and attestations, and smoke
the published binary and container image. Follow [security](../SECURITY.md) for
verification commands. A release candidate is not a published release or deployment.

Remote-client profiles and automatic hosted-outage failover are
outside this release's periodic-routing scope.
