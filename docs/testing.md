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

Inspect `$XDG_CONFIG_HOME/zerobill/config.yaml`. Only your owner, selected options and
`github_reserve_percent: 0` should be active; optional defaults are commented. To use an existing config, copy
it into this isolated directory and rename `runner` to `self_hosted_label`.

Both commands use your normal GitHub credential and leave GitHub variables and
jobs unchanged. For a preview without webhook messages, leave `notify` unset
in the test config before starting.

```sh
go run ./cmd/zerobill status --refresh
go run ./cmd/zerobill run
```

Press Ctrl+C to stop preview. A configured webhook receives routing changes
marked `[log only]`. With Blacksmith enabled, both commands can update the
usage cache in the isolated state directory. A successful `status --refresh`
also saves a local snapshot. See [preview behavior](reference.md#preview-without-applying-changes).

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
or a real job ran. Record each as passed, failed or unrun. The dynamic-capacity
[controller canary](controller.md#before-a-live-canary), the
[local drain checks](local-drain.md#before-activation) and the guest checks below
are further gates, and tests with fakes or fixtures pass none of them.

Before tagging: merge the reviewed exact head, verify main CI, and verify the
README and examples describe the release's supported config format. After tagging: verify release checksums and attestations, and smoke
the published binary and container image. Follow [security](../SECURITY.md) for
verification commands. A release candidate is not a published release or deployment.

Remote-client profiles and automatic hosted-outage failover are
outside this release's periodic-routing scope.

## Cross-host dispatch

`internal/dispatch` offers each queued attempt to one supervisor, Studio or Casa,
and `internal/control` carries status reads and signed leases to them over mutual
TLS. The opt-in [controller](controller.md) command runs the dispatcher and the
server end. No command runs a host's end. The tests run real supervisors over fake
guests and loopback connections.

An attempt leaves a host only after that host accepts a later lease and holds no
guest for it. A host that cannot be read, or that refuses new leases, keeps its
offers, so there is no automatic failover from a host that stays away. Rebooting
it is not enough: it has to come back and accept a lease.

A host gets a new offer only when its status shows all of these. Otherwise the
other host may take the job if it qualifies.

- it accepted the owner's lease from the previous renewal;
- it lists the job's repository for that owner;
- its clock is within 5 seconds of the controller's.

The first renewal after a restart sends leases without offering new work.
This wait is silent. If an owner's queue read fails every other renewal,
that owner can keep waiting. Check for two consecutive successful reads.
A failure that begins after an
accepted lease can still leave the next offer on that host until it accepts again.

To recover, synchronize the clocks, or add the repository to the host's config
and restart its supervisor. No dispatch state needs editing: the next accepted
lease reopens the host and releases what it no longer holds.

A host remembers the last lease it accepted until it reboots. Reboot both before
starting from a new dispatch state, or the dispatcher sends nothing.

Drain before removing an owner from the config: freeze, then wait until nothing
is held or unreadable. The dispatcher refuses to open a state that holds offers
of a missing owner, because only that owner's key can release them.

Still unrun on real hosts, and needed before activation: delivery over the
private network, a host outage and reboot, a controller restart, clock
synchronization and a frozen rollback.

## Apple guest gates

No Apple host driver ships, and no command starts an Apple guest. The tests in
`internal/supervisor` run against a fake host. They check admission, memory and
CPU charges, clone names and discard requests. They cannot show that a real guest
is isolated, clean or able to run a simulator.

Before activating Apple jobs, the operator runs these on the Studio host with a
private test repository. Record each as passed, failed or unrun. Activation needs
separate approval after all of them pass.

- **Image:** record the trusted image's digest, macOS, Xcode and simulator
  runtime versions.
- **Clean clone:** run two jobs in a row. The first writes markers to the home
  directory, workspace, DerivedData, caches and keychain. The second finds none.
  Its registration runs one job only. If the driver reports a second job on a
  clone, the supervisor alerts, lets it finish and then discards the clone. That
  alert fails this gate.
- **Leftovers:** with no job running or queued, create an isolated disposable
  clone under an unused managed guest name, idle and without a runner
  registration. The inventory lists it, the supervisor alerts, leaves it in place
  and starts nothing, and the driver refuses to start a guest under that name.
  Delete only that clone, then confirm that admission resumes. Do not interrupt a
  job or force a restart to make a leftover.
- **Isolation:** from inside a job, host files, shared folders, broker and GitHub
  credentials, signing keys, management sockets, the LAN and the host are all
  unreachable.
- **Builds and simulator:** an unsigned build and the simulator tests pass with
  10 GiB, then with 8 GiB. No signing identity is present.
- **Sizing:** measure VM overhead, peak memory, time until the runner listens
  (limit 5 minutes) and time until it takes a job (idle limit 60 seconds).
  Compare success rate, throughput and p95 completion time with 12 GiB on
  identical jobs.
- **Sharing:** run Apple and Linux guests together. Both stay within the host
  budget, and deleting a clone returns its memory.
- **Rollback:** set the macOS guest cap to 0 and restart the supervisor process,
  not the host or a guest. Keep the `apple` profile defined: a lease that names
  an unknown profile is rejected whole, Linux jobs included. Running jobs
  finish, unused Linux listeners are replaced after a fresh lease, and queued
  Apple jobs wait without paid fallback.
