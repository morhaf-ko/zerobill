# Dynamic-capacity controller

`zerobill controller` offers verified queued jobs to your own Studio and Casa
hosts. It is disabled by default and separate from `zerobill run`: it reads its
own config and writes no GitHub variable. It changes periodic routing only when
you also set up
[hosted-first repositories](reference.md#hosted-first-repositories), which makes
`run` read this config's enrollment.

[`zerobill host`](host-agent.md) is the host's end. It starts no guest unless its
config sets `start_guests`. Studio also requires isolated Tart guests. The controller offers
nothing until [every configured host reports its guarantee](#job-memory). Treat this page as
the contract for that work and for review, not as a deployment guide. Running it
against a real owner needs operator approval.

## Commands

```sh
zerobill controller init /etc/zerobill-controller/controller.yaml
zerobill controller run /etc/zerobill-controller/controller.yaml
```

`init` checks the config and writes the empty dispatch state. It never replaces
a state file. Run it only while no host holds a lease or guest from an earlier
state. Do not delete the state to get past an error.

`run` serves the hosts until `SIGINT` or `SIGTERM`, then exits with status 0.
Leases already sent expire within 30 seconds. A second signal ends the process at
once.

Neither command reads `config.yaml`, `ZEROBILL_*` routing settings,
`GITHUB_TOKEN`, `GH_TOKEN` or the GitHub CLI login.

## Config

```yaml
enabled: true                # required to opt in
writer: controller-1         # names this controller to the hosts; keep it stable
listen: 10.0.0.2:7443        # literal private IP and port
state: /var/lib/zerobill-controller/data/dispatch.json
certificate: /etc/zerobill-controller/controller.crt
key: /etc/zerobill-controller/controller.key
# studio_only: true          # Studio alone, see below
# casa_only: true            # one repository, Casa alone, see below
hosts:                       # one certificate per configured host
  studio: /etc/zerobill-controller/studio.crt
  casa: /etc/zerobill-controller/casa.crt
label: zerobill-shared       # a new label for this pool; hosted_first_label
profile: standard            # must exist in each host's supervisor config
job_memory_mib: 2048         # memory every job on the label needs
# poll_interval: 10s         # 5s to 30s
# freeze: true               # drain for rollback, see below
# billing_accounts:          # hosted-first only: the one owner that may spend
#   github:                  # each billing account you confirmed
#     org-billing: example-org
owners:                      # one or two
  - login: example-org
    id: 1                    # numeric account ID
    organization: true       # false for a personal account
    token_file: /etc/zerobill-controller/example-org.token
    signing_key: /etc/zerobill-controller/example-org.lease.key
    infrastructure_label: example-infra
    repositories:
      - id: 10               # numeric repository ID
        name: example-org/example-app
        workflows:
          .github/workflows/ci.yml:
            - 0123456789abcdef0123456789abcdef01234567
```

Every path must be absolute. Unknown settings are errors.

In two-host mode, at least one owner must set `infrastructure_label`. It counts that owner's queued
and running Casa infrastructure jobs across all its private repositories. While
the count is unknown, Casa gets nothing new. Each counted job takes one of Casa's
slots, except as described in
[One managed Casa slot](#one-managed-casa-slot).

`workflows` lists the Git blob SHAs you reviewed for each workflow, as printed by
`git rev-parse COMMIT:.github/workflows/ci.yml`. Editing a workflow withholds
its repository until you add the new SHA and restart. See
[the queue bridge](reference.md#queue-bridge-for-the-shared-label) for which runs
and events count.

The controller rejects overlapping owners: a repeated account ID, login,
repository, token or signing key.

`label` must not be a hosted, default or waiting label. Use one that no existing
runner or route uses. Hosted-first routing sends enrolled repositories here with
the same value in `hosted_first_label`, and refuses a repository this config
would not verify. `run` reads the file only; give its user read access to it and
none to the keys or tokens. The controller ignores `billing_accounts`, which only
`run` uses; see [billing accounts](reference.md#billing-accounts).

### Job memory

In either mode that includes Casa, Casa shares 5120 MiB between two slots, so one slot has at most 2560 MiB
including the VM overhead. The usable `job_memory_mib` is 2560 minus Casa's
calibrated overhead, for example 2304 with 256 MiB of overhead. `init` and `run`
require a value from 1 to 2560. The real check uses what each host reports: if
any configured host guarantees less than `job_memory_mib` with every slot full, the
controller offers nothing and reports `cannot guarantee`.

The controller also makes no new offer until it has read all configured hosts and each has
shown that guarantee. It reports `no current proof` for a host it is waiting for.
Running jobs finish, and offers made before a restart stay on a host that passes
the check.

In two-host mode, one host may go unreadable while the other keeps taking new jobs. A
read that shows less than `job_memory_mib`, or no boot session yet, withdraws the
proof until a later read passes. The controller keeps proof in memory only, so
after every restart, including one for a new config, profile or host certificate,
it needs both hosts again. One host being down then stops new offers to both.

### The requirement in each lease

Status can be out of date by the time a lease arrives, so every signed lease also
carries `job_memory_mib`. A host agent checks it against its own profiles:

| When | A profile that guarantees less |
| --- | --- |
| It receives a lease | The host refuses the whole lease if any job in it names that profile |
| It keeps an unused listener | The host withdraws it on the next Tick |
| It starts a guest | The host starts none |

The host also refuses a lease whose requirement is missing or is not a positive
whole number. A refused lease changes nothing: it starts no guest, and an earlier
lease can remain in force. The controller sets expiry 30 seconds ahead.
The host refuses expired leases and those with more than 35 seconds left
on its clock. A clock mismatch can delay reassignment until the host
accepts a later lease.
Drains still apply and assigned jobs finish. A host keeps leases in memory only,
so after a restart it starts nothing until a new one arrives.

The controller and hosts must run the same lease format. A host that checks the
requirement refuses an older controller's leases, and an older host refuses the
new field. Either way no new guest starts and unused listeners expire.

The check trusts each host's configured profiles. Neither status nor a lease
carries a hardware or config fingerprint, so a profile that overstates what its
guest gets is not detected. Freeze and drain (see [Rollback](#rollback)) before
changing a host's profiles or hardware.

### One managed Casa slot

Casa can run one managed slot beside an infrastructure runner that the
supervisor does not manage. The first infrastructure job then leaves the managed
slot open. From the second on, the slot gets nothing new and an unused listener
is withdrawn. A running job finishes.

This applies only while the count is complete and Casa reports all of:

- one configured Linux slot (`Linux: 1` in its supervisor config),
- that slot permitted now,
- a shared ceiling (`SharedMiB`) of at least 1 and at most 2560 MiB.

The controller cannot check the rest. Before you configure Casa this way,
provide one existing infrastructure runner outside the supervisor that:

- runs one job at a time,
- takes only infrastructure jobs, never the shared label or another route,
- is limited to 5120 MiB minus `SharedMiB`.

No other unsupervised runner may use Casa's ceiling. Without these, a shared job
can start beside work the 5 GiB ceiling has no room for.

A host reports its configured slot count in its status. A controller without that
field rejects the whole status of a host that sends it, so upgrade the controller
first. A newer controller treats a host that does not send it as unknown, and
every infrastructure job takes a slot.

### Studio only

Set `studio_only: true`, keep only `hosts.studio` and omit `casa_only` and
every `infrastructure_label`. Enroll only repositories eligible for local
jobs. Keep hosted-only infrastructure outside this controller. Studio can
serve several owners without contacting Casa or reserving slots for it.

Set a positive `job_memory_mib` that Studio can guarantee at full concurrency.
For example, use 4096 only if every matching slot guarantees 4096 MiB for
the job after overhead. The controller waits for a fresh Studio guarantee
after a controller restart or Studio reboot.

When switching modes, [freeze and drain](#rollback) the old pool first.
Use a separate `state` path, run `init` and reboot any host that held a
lease from the previous state. Keep the old state for rollback.

### Casa only

`casa_only: true` runs one private repository's jobs on Casa without Studio. It is
off by default and meant for a first run on a disposable machine. With it:

- `hosts` pins `casa` and nothing else. Studio cannot connect or get a lease.
- `owners` lists one owner with one repository and no `infrastructure_label`, so
  the controller never lists the owner's other repositories. Its token needs
  access to that one repository only, and an installation token is enough. The
  controller reads the token once, at startup.
- Everything else on this page still applies. Casa must show its guarantee after
  every restart before it gets an offer.

The controller cannot check two things, so you must provide them:

- **A dedicated label.** No other runner, route or controller may use `label`.
- **No infrastructure jobs on that host.** Nothing counts them, so one could take
  memory that a job was promised.

Without either single-host option, both pins stay required: a missing Studio certificate is an
error and never turns a config into a Casa-only one.

`init` marks the state file with the setting, and `run` refuses a file written
under the other one. To switch in either direction, freeze and drain under the
old setting as described under [Rollback](#rollback). Then give the new setting
its own `state` path, run `init` and reboot Casa, which otherwise refuses to work
with a state older than its last lease.

## Network

Hosts dial the controller. It accepts TLS 1.3 connections only from the
pinned host certificates.

`listen` takes a literal loopback, RFC 1918, IPv6 unique local or `100.64.0.0/10`
address. Wildcards, host names, link-local and public addresses are rejected. A
private address does not prove the network is private: firewall the port,
including any port forwarding or load balancer in front of it.

If the address is assigned at startup, such as a pod IP, replace `listen` with:

```yaml
listen_ip_from_env: true
listen_port: 7443
```

The controller then takes a bare IP address from
`ZEROBILL_CONTROLLER_LISTEN_IP` and applies the same rules. A missing or invalid
value stops the start. Without `listen_ip_from_env: true` the variable is never
read. In Kubernetes, set it from `status.podIP` with the downward API.

The controller certificate needs a subject alternative name for the IP or DNS
name the hosts dial. A new certificate needs a new pin on the other end and a
restart there. Keep controller and host clocks within 5 seconds of each other.

## Keys and credentials

With OpenSSL 3 or later:

```sh
umask 077
# TLS identity; repeat for each host, on that host.
openssl req -x509 -newkey ed25519 -nodes -days 365 -subj /CN=controller \
  -addext subjectAltName=IP:10.0.0.2 -keyout controller.key -out controller.crt
# One lease signing key per owner. Give hosts only the .pub file.
openssl genpkey -algorithm ed25519 -out example-org.lease.key
openssl pkey -in example-org.lease.key -pubout -out example-org.lease.pub
```

Copy only certificates and `.pub` files between machines. A host's private key
stays on that host.

Each owner needs its own token with read access to Metadata, Actions and
Contents, one token per file. It must see every private repository of the
infrastructure owner; a token limited to selected repositories makes the count
too low without an error. A personal account that counts infrastructure needs a
user token.

### File permissions

| Files | Required |
| --- | --- |
| TLS key, signing keys, tokens | Mode `0600` or `0400`: nothing for group or others |
| Config and certificates | Not writable by group or others |
| All of the above | A regular file of at most 64 KiB, owned by the controller's user or root |

Symlinks are followed, as mounted secrets use them, and the target is checked.
In Kubernetes, a root-owned `0400` secret is unreadable to a non-root user, and
`fsGroup` adds group read, which the controller rejects. Copy such secrets into
a memory-backed volume as the controller's user with mode `0400`.

## What it writes

The controller only sends `GET` requests to GitHub. On its machine it writes:

| Path | Content |
| --- | --- |
| `state` | Host mode, lease sequence number, open offers and the host each is on, which host last gave an attempt up, the last owner served and the freeze flag |
| `state.lock` | Empty lock file that keeps out a second process |
| `state.<random>` | Temporary file during each atomic replacement of `state` |
| Standard output | JSON lines, described below |

It writes nothing else: no `applied.json`, `cache.json`, `paused.json` or
`status-refresh.json` from `zerobill run`, and no webhook message.

`state` must be a clean absolute path with no symlink in it. Its directory must
exist, belong to the controller's user or root and not be writable by group or
others. On a Kubernetes volume with `fsGroup`, create a `0700` subdirectory.
Keep it on a local or block volume, where file locks work.

Run exactly one replica and stop the old one before starting the new one. The
lock only excludes processes that share the file.

## How it decides

- Each owner is polled on its own, every `poll_interval` after the last poll
  ends. A poll gives up after 30 seconds.
- Leases are renewed every 10 seconds and last 30 seconds.
- Before offering new work, the controller checks that the host accepted the
  owner's previous lease on this boot, lists the repository and reports a
  clock within 5 seconds of the controller's, allowing for the round trip.
  The first offer waits one renewal after a restart or missed lease.
  If a host stops accepting leases just after this check, its last offer
  can still wait there. Check the owner's key, repository list and clock
  on that host. Restore lease acceptance without editing the dispatch state.
- A failed poll drops that owner at once. A hung poll drops it one minute after
  the last good poll began. A dropped owner's unused listeners expire.
  Once an offer lapses, the controller sends an empty lease to confirm that
  the host has retired the old offer. Running jobs finish.
- One owner's failure does not stop the other's leases.
- An offer stays with its host until that host proves it free, including across
  controller restarts. The host must accept a later lease and report no guest
  for the attempt. A timeout alone cannot move a job to the other host.
  If a host stays offline, its offers stay there.
- Before removing an owner, freeze and drain as described under
  [Rollback](#rollback). Keep the owner configured until all configured hosts report
  no outstanding work. If startup finds an offer for a missing owner, restore
  the owner and finish draining.

## Aging jobs

GitHub allows a job
[24 hours in a self-hosted queue](https://docs.github.com/en/actions/reference/limits).
For each enrolled repository, `owners.<login>.alerts` names the oldest queued job
on `label` once it was created 12 hours or more ago. That threshold is a trial
value and is not configurable.

```text
example-org/example-app run 7 job 8 is still queued 12 hours or more after its creation at 2026-01-01T00:00:00Z; GitHub allows a self-hosted job 24 hours in the queue
```

The job is named whether or not it is offered, including when it is skipped or
its repository is withheld. The warning holds the creation time rather than an
age, so it alone causes no new output line. Another job takes it over when the
named one stops being the oldest.

A queued job with a missing creation time, one before its run's or one ahead of
the controller's clock is reported as `queue age unknown` and is not offered. A
controller clock that runs slow therefore delays new jobs by that much. An
unreadable timestamp fails the owner's whole poll.

The warning only reports. It starts, cancels and reruns nothing and sends no
webhook. Nothing is stored, so a restarted controller reports it again. No
warning appears when:

- the owner's poll fails, which `error` reports instead,
- the repository was renamed, replaced, transferred, archived, made non-private
  or is not visible, which withholds it before its jobs are checked,
- GitHub does not list the job, as in a truncated list or a run whose jobs answer
  404.

Age counts from the job's creation, so time it spent waiting for an approval or a
concurrency group counts too, and the warning can come early.

## Output

The first line reports the address. After that, a line is written only when
something changes:

```json
{"event":"leases","time":"2026-01-01T00:00:00Z","offers":{"1/10/7/1/8":"studio"},"held":1,"unreadable_hosts":0}
```

`offers` maps owner, repository, run, attempt and job IDs to a host. `held`
counts offers and guests still outstanding, including guests a host lists outside
its ledger. `unreadable_hosts` counts hosts that did not answer, and hosts with no
complete inventory sampled in the last 15 seconds. A host of the second kind, or
one with a guest outside its ledger, gets nothing new, and `alerts` names it.
`owners` explains a missing or withheld queue and carries its
[aging jobs](#aging-jobs), `alerts` carries dispatcher problems and `error` means
nothing was sent. There is no health endpoint or webhook.

A host answers while it waits on its own probes and GitHub, from what it recorded
last:

- Whether admission is open, and the slot count, come from its last finished
  check. A host whose read hangs can look open until its inventory turns 15
  seconds old.
- If the ledger cannot be written, status can show a change that a restart
  forgets, such as a recovered slot. The host starts nothing while writes fail.
- A ledger write that stalls, rather than fails, still delays status, leases and
  drains until it returns.

## Rollback

1. Stop routing jobs to the pool: with hosted-first, run `zerobill pause shared`
   or [return the repositories to their usual route](reference.md#rolling-back)
   while this controller keeps running. Then wait until queued jobs on the label
   have cleared. Nothing cancels them for you.
2. Stop the controller, set `freeze: true` and start it again. It makes no new
   offers and hosts withdraw unused listeners. Running jobs finish.
3. Wait for a line with `"held":0` and `"unreadable_hosts":0`. A guest outside a
   host's ledger keeps `held` above zero until you remove it, since no part of
   zerobill touches it.
4. Stop the controller, then restore the previous supervision.

A zero describes the hosts when they were last read. It cannot rule out a guest
that something else starts afterwards, so step 4 still needs the previous
autostart to be off until you restore it.

Removing `freeze` thaws the state at the next start.

## Before a live canary

The [isolated Studio retest](testing.md#studio-linux-assignment-trial) verified
completion-only drain and resume through the controller on one slot. A
registered idle guest keeps the drain pending until it exits and deregisters.

Each of these is open for production:

- A `zerobill host run` with `start_guests` on each configured host.
  For one host, select [Studio only](#studio-only) or [Casa only](#casa-only).
- For Casa, qualify [SDK withdrawal](sdk-withdrawal.md) before relying on it.
- The live checks in [the Linux guest gates](testing.md#linux-guest-gates).
- Calibrated host profiles and thresholds, including each configured host's overhead.
- For [one managed Casa slot](#one-managed-casa-slot), the infrastructure runner
  outside the supervisor with its label scope and memory limit.
- Proof of guest isolation, one-job repository-scoped registration and memory
  return on the real hosts.
- Operator approval for credentials, network exposure and the first run.
