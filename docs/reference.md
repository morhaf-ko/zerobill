# Reference

## Config

`~/.config/zerobill/config.yaml`, or `$XDG_CONFIG_HOME/zerobill/config.yaml`:

```yaml
owner: your-org
self_hosted_label: home-ci
self_hosted_fallback_label: spare-ci
hosted_only_repositories: [example-app]
fallback_only_repositories: [example-infra]
github_reserve_percent: 0
blacksmith_reserve_percent: 0
```

Run `zerobill init` to create it interactively. The owner is required; self-hosted capacity
is optional and Blacksmith defaults to off. Init sets `github_reserve_percent: 0`,
comments out optional defaults and leaves existing configs untouched. It does not sign in to GitHub or change workflows.

| Key | Meaning |
| --- | --- |
| `owner` | Required. The GitHub user or organization whose private repositories zerobill routes. |
| `self_hosted_label` | Optional. The GitHub Actions label or ARC scale-set name zerobill writes to route jobs to self-hosted capacity. |
| `self_hosted_name_prefix` | Optional. Also match registered runners whose names start with this exact, case-sensitive prefix. Set alongside `self_hosted_label`. |
| `self_hosted_on_demand` | Defaults to `false`. Set `true` only if your pool provisions runners per job and may have no registrations between jobs. |
| `self_hosted_fallback_label` | Optional. A second self-hosted label, used by fallback-only repositories and by shared routes when no other provider has free capacity. It must differ from `self_hosted_label`. |
| `self_hosted_fallback_name_prefix` | Optional. Like `self_hosted_name_prefix`, for the fallback label. The two prefixes must not overlap. |
| `hosted_only_repositories` | Private repository names under `owner` whose `CI_RUNNER` may use only hosted VMs. |
| `fallback_only_repositories` | Private repository names under `owner` whose `CI_RUNNER` uses only the fallback pool. Requires `self_hosted_fallback_label`. |
| `blacksmith` | `true` to use Blacksmith's free minutes too. |
| `github_reserve_percent` | Percentage kept back from the GitHub Actions allowance. Integer from 0 to 99. `zerobill init` writes 0, which uses the full allowance; when unset, it is 5. Keep 5 unless a GitHub budget blocks paid usage, because usage reports can lag. See [blocked jobs near the limit](../README.md#routing-and-spending-protection). |
| `blacksmith_reserve_percent` | Percentage kept back from the Blacksmith allowance. Integer from 0 to 99. Defaults to 0, which uses the full allowance. |
| `check_interval` | Availability and usage polling interval, default `5m`; accepts `1m` to `1h`. Restart the service after config changes. |
| `queue_timeout` | Treat a self-hosted pool as unavailable once a job waits longer, default `2m`; accepts `1m` to `1h`. |
| `alert_remaining_percent` | Warn at this percentage of each full hosted allowance remaining. Default 20; integer 0–99; 0 disables warnings. Choose a value above the reserves of enabled providers for advance notice. |
| `notify` | An [ntfy](https://ntfy.sh/) topic, Discord or Slack webhook, or other URL that accepts a plain-text POST. Routing changes trigger messages even in preview, where they end in `[log only]`. Zerobill logs failed deliveries of routing messages without retrying them. It sends low-capacity warnings only with `--apply` and complete reads. Zerobill records each successful warning once per provider, owner and UTC month and retries failed warnings on the next successful check. Changing the threshold or webhook does not reset a sent warning. |

Use unqualified repository names in both lists. Names are case-insensitive, and
a repository can appear in only one list. For `fallback_only_repositories`, use
a label unique to your fallback pool. ZeroBill rejects built-in hosted runner
label patterns, Blacksmith runner labels, and case-insensitive matches for the
primary or waiting label. Use a label distinct from any custom hosted runner
names in your account as well.

Containers can set `ZEROBILL_OWNER`, `ZEROBILL_SELF_HOSTED_LABEL`,
`ZEROBILL_SELF_HOSTED_NAME_PREFIX`, `ZEROBILL_BLACKSMITH` (`true`),
`ZEROBILL_SELF_HOSTED_ON_DEMAND` (`true`), `ZEROBILL_SELF_HOSTED_FALLBACK_LABEL`,
`ZEROBILL_SELF_HOSTED_FALLBACK_NAME_PREFIX`, `ZEROBILL_HOSTED_ONLY_REPOSITORIES` and
`ZEROBILL_FALLBACK_ONLY_REPOSITORIES` (both comma-separated lists),
`ZEROBILL_GITHUB_RESERVE_PERCENT`, `ZEROBILL_BLACKSMITH_RESERVE_PERCENT`, `ZEROBILL_ALERT_REMAINING_PERCENT`,
`ZEROBILL_CHECK_INTERVAL`, `ZEROBILL_QUEUE_TIMEOUT` and `ZEROBILL_NOTIFY` instead; when `ZEROBILL_OWNER` is set
the file is not read. Reserve defaults and ranges are the same in both forms.

An explicit legacy `reserve_percent` or `ZEROBILL_RESERVE_PERCENT` still sets the
reserve for both hosted providers. A provider-specific setting overrides it for
that provider. To adopt the new defaults, remove the legacy setting and its
Compose fallback if your copy still defaults it to 10.

Rename old `runner` / `ZEROBILL_RUNNER` settings to `self_hosted_label` /
`ZEROBILL_SELF_HOSTED_LABEL`. Old names fail with an explicit migration message.

State lives in `~/.local/state/zerobill` (`$XDG_STATE_HOME/zerobill`): a cache of this
month's jobs, the latest status snapshot, the last applied decision per variable,
and pauses. Give each owner its own XDG_STATE_HOME, credential, API quota,
billing allowance and notification destination. Run one writer per owner.
The controller rejects a recovery journal or repository list that names another
owner. On a mismatch, restore the original state directory for each owner.
Preserve pending recovery records until their original controller reconciles them.

### Actions Runner Controller

For a scale set named `home-ci`, configure `self_hosted_label: home-ci` and
`self_hosted_name_prefix: home-ci-runner-`. The trailing hyphen is part of the
prefix. A runner matches by label or name prefix. Job routing and stall detection
use the scale-set name. Leaving the prefix unset uses label matching alone.

## Access

zerobill uses `GITHUB_TOKEN`, then `GH_TOKEN`, then the stored GitHub CLI login
(`gh auth token`). `status --refresh` displays the source and authenticated account. Environment
tokens take precedence over the stored login. Reading runners and billing needs `gh auth refresh -s admin:org` for
an organization, or `-s user` for a personal account. A personal account must be the
signed-in user. For a narrower token, see [security](../SECURITY.md).

`status --refresh` exits with 1 when reads fail, no private repositories are visible, or no
workflow uses the routing variables. It prints recovery commands and withholds
usage estimates and recommendations. A billing 404 can mean missing access or an
unavailable billing report; adding scopes is not a guaranteed fix.

GitHub's billing report can lag behind finished jobs. With `blacksmith: true`,
zerobill already reads this month's job history, so it also counts private jobs on
GitHub's standard `ubuntu-*` x64 runners, including running ones, and uses whichever
total is higher. Jobs in archived repositories, and jobs cached before upgrading to
this version, appear only in the report. Without Blacksmith, only the report is used.

Blacksmith requires its GitHub App to be installed, but zerobill calls no Blacksmith
API. Its usage estimate comes from GitHub Actions job labels and durations.

## Routing

| Rule | Value |
| --- | --- |
| Repositories | Private repositories whose workflows read `vars.CI_RUNNER`, `vars.BOT_RUNNER`, or `vars.HOSTED_VM_RUNNER`, rescanned hourly |
| `CI_RUNNER` | Usable self-hosted capacity first, then the less-used hosted allowance, then the self-hosted fallback |
| `BOT_RUNNER` | Optional hosted-first policy, sharing available hosted allowances, then self-hosted, then the fallback |
| `HOSTED_VM_RUNNER` | Optional hosted-only policy for jobs that require VMs |
| Free minutes | GitHub: 2,000 on Free, 3,000 on Pro and Team, read from your plan. Blacksmith: 3,000. |
| Reserve | Stop selecting a free tier at its configured limit: allowance × (100 − the provider’s reserve percentage) / 100 |
| Sharing | Among usable free tiers, the one with the smallest share used, so all last the month |
| Nothing usable | With a fallback pool, jobs wait on its label and start when it is free or back online. Without one, or while it is paused, they queue on reserved label `zerobill-wait`. Never assign this label to a runner. |
| Interval | `check_interval`, default 5 minutes |

## Hosted balancing and outages

zerobill compares `used_minutes / usable_allowance`, where usable allowance is the
monthly allowance after the reserve. It selects the lower fraction, retaining a
usable hosted choice for 15 minutes to avoid switching on every check. For example,
without reserves, 1,000 of 2,000 GitHub minutes and 1,500 of 3,000 Blacksmith minutes
are both 50% used.
Ties choose Blacksmith when enabled. There is currently no configurable hosted order.

Proportional sharing is the default recommendation: it keeps capacity available in
both tiers without another setup decision. Blacksmith-first could suit a user who
prefers that provider's performance, but draining one allowance first leaves fewer
free alternatives later. Neither algorithm detects a provider outage by itself.

A GitHub-hosted compute problem might leave Blacksmith usable if Actions scheduling
and GitHub's API still work. An Actions control-plane outage can affect every runner:
Blacksmith [documented a GitHub broker failure](https://status.blacksmith.sh/cmltqllbp0e9u12d4lpxlwgci)
that prevented its provisioned runners from accepting jobs. Self-hosted runners also
[receive assignments from GitHub](https://docs.github.com/en/actions/reference/runners/self-hosted-runners).
Do not treat multiple runner providers as independence from GitHub.

Hosted-provider queue detection and automatic outage failover are not implemented.
Manual `pause github` or `pause blacksmith` excludes that tier on the next check,
when GitHub's API and another free tier are available. It does not migrate jobs
already queued on the hosted tier. A failed API read leaves existing variables
unchanged, so neither automatic routing nor a pause guarantees recovery during an
API outage. Provider status pages are diagnostic context, not proof of whether a
particular job can start.

## How a runner counts as down

A self-hosted pool is available when GitHub reports a matching runner online.
A pause or a job waiting longer than `queue_timeout` (default 2 minutes) makes the
pool unavailable even when a matching runner is online. Registered runners that
are all offline make the pool unavailable.

With `self_hosted_on_demand: true`, an empty pool is eligible to provision a runner
when a job arrives. After a stall the empty pool stays unavailable until a runner
comes online or the retry period elapses. The retry period is one hour for
per-job pools and six hours for pools previously observed keeping an idle runner.
The pool remains unavailable while a job exceeds `queue_timeout`.

The fallback pool, provider name `fallback`, follows two different rules, because no
other capacity is left when it is used:

- While a runner is online, a job waiting longer than `queue_timeout` does not make
  it unavailable. Jobs queue behind each other on a small machine.
- It stays available for 3 minutes, or two check intervals if longer, after its last
  online runner. One-job runners leave the pool empty between jobs.

When the fallback is offline too, new jobs still queue on its label, because a job
cannot change labels while it waits. A paused fallback gets no new jobs.

Automatic recovery can move queued runs onto any self-hosted pool with a runner online,
but only if their own pool has had none for the grace period (3 minutes, or two checks if
longer). Runs queued behind other jobs on a working pool move only to free hosted minutes.

A usable hosted choice is held for 15 minutes to reduce switching between hosted tiers.
Returning to usable self-hosted capacity bypasses the hold. Moving off a runner that
is down, or a tier at its reserve, happens on the next successful check. A shorter
`check_interval` increases API use; it does not make GitHub's billing report real time.

`BOT_RUNNER` is optional hosted-first routing for users who want to leave their own
machines free from bot jobs:

```yaml
runs-on: ${{ github.actor == 'renovate[bot]' && vars.BOT_RUNNER || vars.CI_RUNNER }}
```

Most users should use only `CI_RUNNER`. When hosted capacity is exhausted, both
`CI_RUNNER` and `BOT_RUNNER` select eligible self-hosted capacity or fall back to
`zerobill-wait`.
Use `runs-on: ${{ vars.HOSTED_VM_RUNNER }}` for individual jobs that must run on
hosted VMs. Keep other jobs on their existing variable. ZeroBill selects
GitHub-hosted Ubuntu or, if enabled, Blacksmith from their observed included
capacity. The only fallback is `zerobill-wait`. The optional
`hosted_only_repositories` policy uses the same provider rules for a whole
repository's `CI_RUNNER`. A job waiting on the reserved label can recover
when capacity returns and the run meets the conditions below. Exhaustion
protects subsequent routing decisions and does not pause existing executions.

For a repository in `fallback_only_repositories`, `CI_RUNNER` uses the fallback
label even when another provider is available. If the pool is offline, jobs
wait on that label. While the fallback is paused, new jobs queue on
`zerobill-wait`. Recovery uses the same scoped route and requires an online
fallback runner before moving a queued run. `BOT_RUNNER` and
`HOSTED_VM_RUNNER` keep their own provider order.

The free-capacity and outage limits are explained in the
[README](../README.md#routing-and-spending-protection).

## What `run --apply` does

Each interval it sets each supported routing variable in the repositories that read it,
writing differing values. A failed provider, pause, or complete discovery read
blocks variable writes for that check. A partial workflow scan omits repositories
it could not inspect. A run whose jobs GitHub answers with 404 is skipped and does not
block writes; `observed` counts it under the queue causes. A failed variable operation is reported for that repository
and route. Pending recoveries are still read and reported in each of these cases.

`runs-on` is evaluated when a job queues. For automatic recovery, zerobill needs a
fresh queued or in-progress run, an unassigned, unstarted job with only the
stalled label, and an eligible replacement confirmed in that job's repository
variable. It reads the workflow at the original commit for `push`,
`workflow_dispatch` and same-repository `pull_request` runs, and matches the jobs
by their static names. Use a single
`${{ vars.CI_RUNNER }}`, `${{ vars.BOT_RUNNER }}`, or `${{ vars.HOSTED_VM_RUNNER }}` label. Fixed labels, group or
multi-label declarations, conditional expressions, matrix and reusable workflows,
and other events can leave recovery for the operator. Routing variables are still
updated according to the normal policy. A stalled self-hosted run is assessed
for cancellation in the same check, after route reconciliation. An ineligible
run reports each reason once per attempt in `recovery`. Later checks reassess
eligibility and can recover the run if the blocker clears.

GitHub runs `pull_request` workflows from a merge commit that its API does not
report for the run. Zerobill recovers such a run only when both conditions hold:

- The run's commit is still the head of exactly one open pull request, and that
  pull request comes from the same repository. Forks, closed pull requests and
  runs superseded by a newer push stay with the operator.
- The workflow file at that commit is identical to the one on the target branch now.
  A pull request that edits the workflow, or whose branch has an outdated copy,
  stays with the operator. A target branch that changed the file and changed it
  back since the run started, or a pull request retargeted since then, is not detected.

`pull_request_target` runs are never recovered.

1. Request normal cancellation once. Already successful, skipped, or neutral jobs
   can remain in the attempt. Running, failed, assigned, or ambiguous jobs block
   cancellation.
2. After at least five minutes, request force cancellation once if the same
   attempt, same affected jobs, and same verified route still qualify. GitHub
   waiting, pending, or requested runs remain under GitHub's scheduler.
3. After confirmed cancellation, use GitHub's failed-jobs rerun endpoint once.
   The cancelled jobs must still match the saved plan. The rerun uses the route of
   that check, which can differ from the saved one or be the original label. While
   no route has capacity or a route cannot be read, the request waits and keeps
   ownership for the next check. Missing workflow files or denied workflow
   access require operator attention. GitHub also reschedules every job that
   directly or transitively needs an affected job. Each such job must either
   exclude the run's event with a plain `github.event_name == '...'` term joined by
   `&&`, or use the affected job's routing variable and have no `always()`,
   `cancelled()`, `failure()` or `success()` in its `if`. Other dependent jobs could run during
   the cancellation or on an unverified runner, so they leave recovery to the
   operator. A dependent job that has queued, started or finished work blocks
   every request.
4. Track the migrated jobs by name in the next attempt. `rerun` reports that their
   replacement labels were confirmed. `recovery` reports queue or GitHub-side
   waiting, runner assignment, and observed execution. A matching sibling label
   does not verify a migrated job. Missing evidence or pickup after the verification
   window requires inspection of the linked run. On a self-hosted label, where a long
   queue is normal, confirmed labels complete the recovery. Dependent jobs are not tracked in
   the new attempt.

Each request's intent is saved before sending it. Restarts preserve ownership
and deduplicate requests and confirmations. Recovery with uncertain state stays
recorded for operator attention, including old state that lacks job identities.
A configured `notify` hook receives an attention warning once after successful
delivery. `force_cancel_requested` records that GitHub accepted a request.

The JSON log reports workflow discovery coverage and `check_delayed_by` when a
check starts late. Inspect `observed.runner.queue` for runner inventory and queue
observations. Busy runners, offline runners, and an empty inventory have different
signals. Queue diagnostics accept a name match for the configured self-hosted
label and require any extra requested labels on the runner. Organization
inventory cannot establish runner-group access for a repository or workflow.
Missing, future, or stale job observations leave queue age unknown. A short wait
with no registration can be a cold start, and a wait beyond `queue_timeout` can
also indicate a pool outage. Where a runner appears eligible and a job stays
queued, inspect GitHub approvals, concurrency, and runner-group access before
attributing a cause.

GitHub's force-cancel endpoint bypasses conditions such as `always()` and has no
atomic attempt precondition. The controller rechecks assignment after verifying
the replacement, then rechecks the run. These reads reduce the race with
external reruns or newly started work. Some GitHub-side orphaned runs cannot be
cleared even by force cancellation; inspect the linked run and follow
[GitHub's troubleshooting guidance](https://docs.github.com/en/actions/how-tos/troubleshoot-workflows#canceling-workflows).
zerobill does not dispatch replacement workflows or bypass concurrency protections.

Keep the state volume across upgrades. Before downgrading an applied controller,
stop it and have the operator inspect pending recovery records: older binaries do
not understand the new request phases. Do not delete the journal to retry recovery.

## Dynamic-capacity status

None of this is activated in production, and none of it changes periodic routing.

| Part | State | Details |
| --- | --- | --- |
| Controller | Wired to `zerobill controller`, and opt-in: it needs its own config with `enabled: true`. It only reads GitHub. | [Controller](controller.md) |
| Linux host | `zerobill host` is opt-in. Its `run` refuses, and starts no guest, unless the config also sets `start_guests`, which requires Casa or Studio with conservative accounting and isolated Tart guests. `host control serve` starts and stops one installed unit for its socket. No listener fence ships; SDK withdrawal is off outside that driver. | [Host agent](host-agent.md), [guest gates](testing.md#linux-guest-gates), [withdrawal](withdrawal.md), [SDK withdrawal](sdk-withdrawal.md), [native lifecycle](native-lifecycle.md), [measurements](hostmeter.md), [local drain](local-drain.md), [Studio attribution](studio-attribution.md) |
| Local drain | `zerobill drain` signs a launcher's or operator's request for `studio` or `casa`. It fails unless that host's agent runs with `start_guests`. | [Local drain](local-drain.md) |
| Apple host | No driver ships. | [Apple guest gates](testing.md#apple-guest-gates) |

Tests use fakes and local fixtures. This repository records no passed live check
for the controller or a host, so treat each one as unrun.

## Queue bridge for the shared label

Only the opt-in [controller](controller.md) runs this. `internal/demand` turns one
owner's polled queue into demand for the admission supervisors, built from the
repositories and workflow SHAs enrolled in the controller's config.

A queued job counts only when its run belongs to the enrolled repository itself,
was started by `push` or `workflow_dispatch`, calls no reusable workflow, and its
workflow file at the run's commit matches a reviewed Git blob SHA.

`pull_request` is not supported. GitHub runs it from a merge commit that the run
record does not name, and the target branch can move afterwards.
`pull_request_target`, `schedule`, `merge_group` and every other event are not
supported either.

GitHub can give a listener any queued job in its repository whose labels it has.
Any of the following therefore withholds the whole repository, including its
otherwise valid jobs, and withdraws its unused listeners on the next accepted
lease. Assigned jobs finish.

- A queued job a shared listener could take comes from an unsupported or
  unverified run.
- A run or job list is truncated or uncounted, or GitHub answers a run's jobs
  with 404.
- A queued or running job has no labels, or a job's attempt differs from its run.
- A job a shared listener could take is running and GitHub names no runner for it.
- The repository is renamed, transferred, archived or no longer private.

In any private repository of the infrastructure owner, a truncated or uncounted
list, a 404 for a run's jobs, a job without labels or a conflicting attempt
leaves the infrastructure count unknown, so Casa gets nothing new. A failed read
of an enrolled repository leaves its owner without a lease.

The credential needs read access to Metadata, Actions and Contents. The
infrastructure count is taken over the repositories the credential can list, so it
must cover every private repository of that owner. A credential limited to
selected repositories makes the count too low without any error. For a personal
owner that counts infrastructure, listing repositories needs that user's token; an
installation token cannot do it. Registering runners needs further permission and
belongs to the [host registrar](testing.md#what-private-host-iac-must-provide),
which runs only with `start_guests`.

Polling cannot prevent GitHub from assigning a job that queues between two polls.
The registrar can only [check it afterwards](testing.md#check-after-assignment).

## Preview without applying changes

`zerobill run` logs decisions, holds and low-capacity warnings as JSON lines.
It leaves GitHub variables and jobs unchanged. Preview starts from the last
applied routes and keeps new decisions in memory, so a restart can repeat a
routing notification. It saves no decisions, alert records or status snapshot.

To avoid webhook messages, leave `notify` or its environment equivalent
`ZEROBILL_NOTIFY` unset. Otherwise, routing changes trigger real messages
marked `[log only]`. Zerobill sends low-capacity and recovery warnings only
with `--apply`.

With Blacksmith enabled, both preview and `status --refresh` can update the
local usage cache (`cache.json`). A successful `status --refresh` also saves
`status-refresh.json` and sends no notifications.

## Running it as a service

Follow [service setup](service.md) for installation, startup, logs, updates and stop
commands. Docker is optional. A native service reads that user's YAML config; the
Compose example uses environment settings and a persistent state volume.

Commands read the config, credential and state on the machine where they execute.
A laptop command does not control an instance on your VPS. Run commands there over
SSH, or use `docker compose exec zerobill zerobill status` and
`docker compose exec zerobill zerobill pause runner 7d` in its Compose directory.
`status` reads the local snapshot without GitHub credentials. Its capacity table shows each provider’s usage, reserve and remaining free minutes.
The routing table shows the last applied runner and any recommendation supported by
a fresh, complete check. The heading shows the age of the check. After upgrading, an applied controller check records assignments for
the configured owner. A check older than three check intervals is stale. Minutes from a previous
UTC month are unavailable. `status --refresh` performs live reads and adds month-end
projections, setup checks and access details. A successful refresh can update displayed usage while the
applied controller supplies assignments and workflow coverage. Check controller logs for write
errors or recovery details.

A pause is read on the next check. Configuration changes require restarting the
controller.

`run --apply --health :8080` optionally serves `/healthz`. It answers `200` while its
loop started or finished a check in the last `max(15m, 3 × check_interval)` and `503`
otherwise. It reports zerobill's loop, not Forge's power state or GitHub access. Read
failures stay in the log; restarting does not repair provider access. Runner health
is read from GitHub, so no direct Forge URL is required.
