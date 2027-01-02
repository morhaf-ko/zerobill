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
| `hosted_first_repositories` | Opt-in. Private Linux repository names whose `CI_RUNNER` prefers free hosted minutes. Requires `hosted_first_label`, `hosted_first_controller` and `hosted_job_minutes`. See [hosted-first repositories](#hosted-first-repositories). |
| `hosted_first_label` | The [dynamic-capacity controller](controller.md)'s `label`. Only hosted-first repositories are routed to it. It must differ from both self-hosted labels and from hosted, default and waiting labels. |
| `hosted_first_controller` | Path of the controller config that enrolls the hosted-first repositories. ZeroBill reads its enrollment and [billing accounts](#billing-accounts), and opens none of the keys or tokens it names. |
| `spending_blocked_providers` | `github`, `blacksmith` or both: the providers you confirmed reject paid usage. Hosted-first repositories use no other hosted provider. |
| `hosted_job_minutes` | Minutes claimed for each unfinished hosted job, or its elapsed time if longer. Integer from 1 to 360, with no default. |
| `blacksmith` | `true` to use Blacksmith's free minutes too. |
| `github_reserve_percent` | Percentage kept back from the GitHub Actions allowance. Integer from 0 to 99. `zerobill init` writes 0, which uses the full allowance; when unset, it is 5. Keep 5 unless a GitHub budget blocks paid usage, because usage reports can lag. See [blocked jobs near the limit](../README.md#routing-and-spending-protection). |
| `blacksmith_reserve_percent` | Percentage kept back from the Blacksmith allowance. Integer from 0 to 99. Defaults to 0, which uses the full allowance. |
| `check_interval` | Availability and usage polling interval, default `5m`; accepts `1m` to `1h`. Restart the service after config changes. |
| `queue_timeout` | Treat a self-hosted pool as unavailable once a job waits longer, default `2m`; accepts `1m` to `1h`. |
| `alert_remaining_percent` | Warn at this percentage of each full hosted allowance remaining. Default 20; integer 0–99; 0 disables warnings. Choose a value above the reserves of enabled providers for advance notice. |
| `notify` | An [ntfy](https://ntfy.sh/) topic, Discord or Slack webhook, or other URL that accepts a plain-text POST. Routing changes trigger messages even in preview, where they end in `[log only]`, except in a [hosted-first shadow](#hosted-first-shadow). Zerobill logs failed deliveries of routing messages without retrying them. It sends low-capacity warnings only with `--apply` and complete reads. Zerobill records each successful warning once per provider, owner and UTC month and retries failed warnings on the next successful check. Changing the threshold or webhook does not reset a sent warning. |

Use unqualified repository names in all three lists. Names are case-insensitive,
and a repository can appear in only one list. For `fallback_only_repositories`, use
a label unique to your fallback pool. ZeroBill rejects built-in hosted runner
label patterns, Blacksmith runner labels, and case-insensitive matches for the
primary or waiting label. Use a label distinct from any custom hosted runner
names in your account as well.

Containers can set `ZEROBILL_OWNER`, `ZEROBILL_SELF_HOSTED_LABEL`,
`ZEROBILL_SELF_HOSTED_NAME_PREFIX`, `ZEROBILL_BLACKSMITH` (`true`),
`ZEROBILL_SELF_HOSTED_ON_DEMAND` (`true`), `ZEROBILL_SELF_HOSTED_FALLBACK_LABEL`,
`ZEROBILL_SELF_HOSTED_FALLBACK_NAME_PREFIX`, `ZEROBILL_HOSTED_ONLY_REPOSITORIES` and
`ZEROBILL_FALLBACK_ONLY_REPOSITORIES`, `ZEROBILL_HOSTED_FIRST_REPOSITORIES`,
`ZEROBILL_SPENDING_BLOCKED_PROVIDERS` (comma-separated lists),
`ZEROBILL_HOSTED_JOB_MINUTES`, `ZEROBILL_HOSTED_FIRST_LABEL`, `ZEROBILL_HOSTED_FIRST_CONTROLLER`,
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
`run --apply` locks `apply.lock` in that directory and exits if another process
holds it. The lock cannot see a controller with another state directory or on
another host.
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

## Hosted-first repositories

Hosted-first is off unless you list repositories. It needs the
[dynamic-capacity controller](controller.md). The [host](host-agent.md) can
start isolated Linux guests on Studio when you enable `start_guests` and configure
Tart. Verify billing protection and fallback together in a private trial before
enrolling additional repositories.

```yaml
hosted_first_repositories: [example-service]
hosted_first_label: zerobill-shared
hosted_first_controller: /etc/zerobill-controller/controller.yaml
spending_blocked_providers: [github]
hosted_job_minutes: 10
```

Enrollment changes one variable, `CI_RUNNER`, in the listed repositories:

1. The least used eligible hosted provider, with the same reserves, pauses and
   15-minute hold as other hosted choices.
2. Otherwise `hosted_first_label`, even with no listener. A job queued there is
   what makes the controller start one.
3. `zerobill-wait` only while the pool, provider name `shared`, is paused.

`self_hosted_label` and the fallback pool are never used for these repositories.
Every other repository and variable keeps its existing order and numbers. Public
repositories are ignored.

Pausing `shared` therefore does not move work to a hosted provider. To free the
Studio for AI work, see
[planned sessions with hosted CI](local-drain.md#planned-sessions-with-hosted-ci).

### Limit writes to enrolled variables

Use `zerobill run --apply-hosted-variables` for a hosted-first pilot. The normal
GitHub credential reads usage across the owner. Give `ZEROBILL_VARIABLES_TOKEN`
Variables write access only to the enrolled repositories. The flag requires
that token and hosted-first enrollment. It writes and verifies only the
enrolled `CI_RUNNER` values. It never cancels or reruns jobs. Changes affect
future jobs. A job already on the pool stays there until capacity returns.

Use a separate state directory and stop any other writer for the owner first.
This mode refuses an outstanding recovery journal. To roll back, stop the
writer and restore the recorded previous value manually after checking the
queue. Removing a repository from enrollment stops its writes in this mode.

### Verified writes

After a write to an enrolled repository, ZeroBill reads `CI_RUNNER` again. Until
a read returns the label it wrote, the log reports `write not verified`, the
route is not recorded as applied or written, and no run is recovered on that
variable. The next check writes and reads again. If the unconfirmed label is a
hosted one, the log warns that the repository `may route to` it, and `notify`
receives that once.

Before its first write, ZeroBill saves the value it found in `applied.json`,
under `hosted_variables` as `previous`. `null` means the repository had no
variable. GitHub also answers `404` when the token cannot see a repository, so
absence counts only when listing the repository's variables succeeds without
`CI_RUNNER`. If ZeroBill cannot read or save the value, it writes nothing.
Anyone who can write the variable chooses that string, so ZeroBill never copies it
into the log or a `notify` message, and never writes a label because it was
recorded.

### What the controller must be able to verify

Before each write, ZeroBill checks that the controller would accept the
repository's jobs. A repository that fails gets no `CI_RUNNER` write and no
recovery. It keeps the value it has, the log reports `refused` with the reason,
and other repositories route as usual. It must pass all of these:

- The controller config at `hosted_first_controller` is enabled, its `label` is
  `hosted_first_label`, and it enrolls the owner and the repository.
- Studio-only routing requires a positive `job_memory_mib`, only the Studio
  certificate pin and no `infrastructure_label`. The two-host pool allows at
  most 2560 MiB and requires an infrastructure label distinct from the pool
  label. The dedicated Casa trial cannot receive hosted overflow.
- The repository has the enrolled numeric ID and owner ID, and is private and not
  archived.
- On the default branch, no job calls a reusable workflow.
- Every workflow with a job that could queue on the pool is triggered only by
  `push` or `workflow_dispatch` and is at a reviewed blob SHA. A job could queue
  there unless `runs-on` has a literal label no listener has, or is exactly
  `${{ vars.BOT_RUNNER }}` or `${{ vars.HOSTED_VM_RUNNER }}`. Runner groups and
  other expressions count.

So a repository whose pull request checks read `CI_RUNNER` cannot enroll. Give
those jobs a fixed hosted label first, or leave the repository on its usual route.

Before recovery moves a run onto the pool, ZeroBill also applies the controller's
[run rules](#queue-bridge-for-the-shared-label) to that run. A run that fails
them stays parked.

ZeroBill cannot check these, so check them yourself:

- every enrolled job runs on Linux and fits in `job_memory_mib`;
- the hosts guarantee `job_memory_mib` with every slot full. Only the running
  controller sees that, and offers nothing while it cannot prove it;
- no other runner or workflow uses the pool's label;
- the controller is running. ZeroBill reads its config file, not its state;
- the hosted tiers can run these jobs.

A check of the default branch cannot see other branches. The controller verifies
each run at its own commit and withholds the whole repository if one run fails,
so a branch that adds an unsupported trigger delays that repository's jobs on the
pool until the run ends.

`run` adopts the enrollment it reads when it starts, and reads the config again
on every check. It refuses every hosted-first repository while the file cannot be
read or is invalid, or while it enrolls this owner differently than at start: its
label, IDs, infrastructure label, repositories or reviewed SHAs, with reordering
counted as a change. Undoing the edit resumes routing on the next
check. To adopt it, restart the controller and `run`. Only
[`billing_accounts`](#billing-accounts) changes without a restart. An edit made
during a check takes effect on the next one.

### Billing accounts

An allowance belongs to a billing account. Two owners can share one, and two
logins do not prove two accounts. The controller config therefore names, for each
hosted provider, the billing accounts you confirmed and the one owner that may
spend each on hosted-first routes:

```yaml
billing_accounts:
  github:
    org-billing: example-org        # billing account: designated owner's login
    personal-billing: example-person
  blacksmith:
    org-billing: example-org
```

The account name is your own. GitHub's billing usage report names organizations,
not the account that pays, so ZeroBill cannot look it up. It ignores case and
surrounding spaces, and cannot tell that two different names are one account.

A provider takes no new hosted-first work for an owner, and the log gives a
`billing_accounts` reason, when:

- no account designates that owner, as for every further owner of a shared one;
- the owner is designated for two accounts of that provider;
- the owner's account is listed twice under two spellings, or is blank.

The route then takes another eligible provider or `hosted_first_label`. A config
that `run` cannot read, or that fails its checks,
[refuses the repositories](#what-the-controller-must-be-able-to-verify) instead,
at start and on any later check, so they keep their current value, which can be a
hosted label. Providers are independent of each other, and
`spending_blocked_providers` is still required.

Before you designate an account, confirm these yourself:

1. On each owner's GitHub billing page, which account pays. Give one account one
   name. A budget with
   [stop usage](https://docs.github.com/en/billing/how-tos/set-up-budgets), or no
   payment method, is what blocks paid GitHub usage.
2. For Blacksmith, which serves
   [organizations only](https://docs.blacksmith.sh/introduction/quickstart), the
   organization's billing, and a GitHub Actions
   [spend limit](https://docs.blacksmith.sh/blacksmith-administration/spend-limits)
   set to `Block new work`. A new limit only notifies.
3. That every owner's `run` reads the same file. Two copies can designate two
   owners for one account.
4. With `run` without `--apply` for each owner, that only the designated one
   lacks the `billing_accounts` reason for that provider.

To move a designation, remove the old entry, wait for a check of the old owner's
`run` to show the reason, then add the new one.

The designation limits hosted-first routes and nothing else:

- every owner's other routes, including unlisted `CI_RUNNER` repositories,
  `hosted_only_repositories`, `BOT_RUNNER` and `HOSTED_VM_RUNNER`, still choose
  hosted providers, and fixed hosted labels in workflows still spend them;
- a `run` without hosted-first repositories never reads the file;
- the designated owner counts only its own jobs and billing report. It does not
  see what another owner spends on a shared account. To stop that spending, run
  `zerobill pause github` or `pause blacksmith` for the other owner, and check
  its fixed labels. The reserve and the provider's spending block are the
  remaining protection.

### Hosted usage

A hosted provider is eligible only if you list it in
`spending_blocked_providers` and the owner is designated for its
[billing account](#billing-accounts). That list is your confirmation: ZeroBill
does not read provider budgets. To withdraw a confirmation, remove it and
restart. The credential must see every private repository of the owner, or their
queued and running jobs go unclaimed.

ZeroBill counts finished jobs plus a claim for each billable queued or running
hosted job across the owner's repositories: `hosted_job_minutes`, or the elapsed
time if longer, scaled by vCPU/2 for Blacksmith. For GitHub it takes the larger
of the billing report and the finished job history, then adds the claims.

In the log, `observed.github.claimed_minutes` and
`observed.blacksmith.claimed_minutes` are what hosted-first routes deduct on top
of `used_minutes` for unfinished and not yet billed jobs. Their sum is what those
routes compare with the allowance. A zero is reported, and the field is absent
when nothing was accounted. While the provider is ineligible because its usage cannot be proven, treat it as
a lower bound. `status --refresh` prints the same figure under its capacity table.

Jobs from earlier runs that finish this month count too, in full. GitHub
[cancels a run after 35 days](https://docs.github.com/en/actions/reference/limits),
approval waits included, and
[allows a rerun for 30 days](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/re-run-workflows-and-jobs),
so ZeroBill reads the runs created since the first of last month, and those of any
status created up to 65 days before this month. It also reads older runs still
queued or running. Each check therefore lists the runs from before last month once
per repository, or day by day when that range holds more than 1,000, and reads the
jobs of the unfinished ones. The first check of a month also reads the jobs of
earlier runs that were unfinished or unseen when the old month ended.

A hosted provider is ineligible while its usage cannot be proven:

- for GitHub, a private job ran this month, or is waiting, on a hosted runner
  other than standard Linux, such as Windows, macOS or ARM;
- for Blacksmith, a job did the same on a Windows or macOS runner;
- for GitHub, the billing report lists Actions minutes under another SKU than
  `Actions Linux` outside your public repositories, or any Actions minutes with a
  net amount above zero;
- for GitHub, the plan cannot be read during the current check, or is not `free`, `pro` or `team`: an
  enterprise or unrecognized plan may share its allowance with other
  organizations;
- a job that ran has no start or end time;
- GitHub cannot list a run's jobs, or lists fewer runs or jobs than it counts.

A failed read still blocks every write. A variable can then stay on a hosted
label, so the log warns that it `still routes to` that label, and `notify`
receives the warning once until the route can be updated again.

Claims cannot cover jobs GitHub has not created yet, such as those waiting on
`needs`, or a `requested`, `pending` or `waiting` run that lists no job. Nothing
says how many there will be or where they will run. A run deleted before ZeroBill
read it is missed, and one created or rerun during a check may count only from the
next. The provider's spending block is what stops charges.

`hosted_runs` in the log lists, once per run attempt, jobs of enrolled
repositories on hosted labels that ZeroBill leaves alone:

- a queued job whose provider takes no new work, with the reason;
- a job that finished without reaching a runner and was not skipped or cancelled;
- a run that failed without listing any job.

ZeroBill cannot tell why the last two failed. A spending block is one
possibility, and nothing it reads confirms that. It never reruns them. With
`run --apply` and `notify`, it also sends them once. Only failures from the last
48 hours are listed. If the provider did block them, pause it, and rerun the jobs
yourself once `CI_RUNNER` shows capacity.

### Recovery

ZeroBill never cancels, force-cancels or reruns a run with a job waiting or
running on `hosted_first_label`, whether the pool is full, asleep, withdrawn or
offline, and whether or not the repository is still enrolled. GitHub cancels a job
that waits 24 hours for a self-hosted runner.

`run --apply` records each pool label in `applied.json` before it routes anything
there, and keeps the record with no expiry. A later config that drops the label,
or gives it to `self_hosted_label` or the fallback, still recovers nothing queued
on it. A recovery already in progress finishes: a rerun sent to the pool is
confirmed there, and a run only cancelled so far restarts on the route the new
config selects. Deleting the state directory removes this protection.

Runs parked on `zerobill-wait` recover as described below, including onto the pool
when no listener is registered. Runs stalled on `self_hosted_label` recover as
before. During a hosted incident, run `zerobill pause github` or
`pause blacksmith`: later jobs take another tier or the pool, and queued jobs
keep theirs.

### Cutover

1. Pick a new label. Check that no runner or workflow uses it.
2. Enroll the repositories in the controller config with their reviewed blob
   SHAs, add your confirmed [billing accounts](#billing-accounts), then start the
   controller ([commands](controller.md#commands)).
3. Note each repository's `CI_RUNNER` value (see
   [restoring a recorded value](#restoring-a-recorded-value)).
4. Add the settings above and run `zerobill run` without `--apply`. This is a
   [shadow check](#hosted-first-shadow): it writes no file and sends no message.
   From the second check, after workflow discovery, each repository that would be
   refused appears in `warnings` with the reason.
5. Restart `run --apply` with the same state directory, with one repository first.

In a container, mount the controller config read-only at
`hosted_first_controller`. Like the controller, ZeroBill requires it to belong to
its own user or root and not be writable by others.

### Rolling back

Move routing first and keep the controller running until the pool's queue is
empty, then [freeze and stop it](controller.md#rollback). Removing a repository
from the list returns it to the usual routing. Restoring a recorded value puts
back what `CI_RUNNER` held before, and only lasts while `run` stays stopped.

#### Returning to the usual routing

Remove the repository from the list and restart `run --apply` with the same state
directory. A rollback has two parts, tracked separately:

1. **The usual route resumes.** ZeroBill writes what the usual order selects now
   and reads it back. Until that read returns the label, each check warns
   `hosted-first rollback not verified`, across restarts, `notify` receives it
   once and no run is recovered on the variable. After it, the repository routes
   like any other.
2. **The recorded value is restored.** This is complete only when a read after
   part 1 finds the recorded value, or confirms there is no variable if there was
   none. It completes at once when the usual route selects the recorded value.
   Otherwise each check warns `hosted-first exact restoration pending` and
   `notify` receives it once. The warning changes no route and does not mark the
   check incomplete. ZeroBill does not write the recorded value or delete the
   variable: [restore it yourself](#restoring-a-recorded-value) if you want it
   back. No setting dismisses the warning.

Enrolling the repository again while restoration is pending keeps the recorded
value. Once restoration is verified, the next enrollment records the value found
then.

If no workflow on the default branch reads `CI_RUNNER` any more, ZeroBill writes
nothing there, so only the second part applies.

Jobs already queued on the pool keep that label and are never recovered, so leave
the repository enrolled in the controller until they finish. To stop new jobs from
reaching the pool while keeping the enrollment, run `zerobill pause shared`
instead.

#### Older releases

A release without these settings does not fail on them when the config comes from
the environment: it ignores `ZEROBILL_HOSTED_FIRST_*`,
`ZEROBILL_SPENDING_BLOCKED_PROVIDERS` and `ZEROBILL_HOSTED_JOB_MINUTES`, applies
the usual routing to the enrolled repositories, which can select a hosted label
with no confirmed spending block, and recovers their parked jobs on that basis. It
does not read `hosted_first_label`, so it leaves runs queued there alone unless
you name that label as one of its self-hosted labels. A YAML config fails to load
on the unknown keys, but `ZEROBILL_OWNER` replaces the file.

An older release also ignores the recorded pool labels and previous values, and
can drop them when it saves `applied.json`.

Before you downgrade, follow the rollback above with the current release, stop
`run`, and remove the `ZEROBILL_HOSTED_FIRST_*` settings.

#### Restoring a recorded value

ZeroBill records the value under `hosted_variables` in `applied.json`, in the
state directory. Deleting that directory loses it, so also note it yourself before
you enroll, and check that a job ran on that label:

```sh
gh variable get CI_RUNNER --repo OWNER/REPO
```

To have ZeroBill verify the restoration, first remove the repository from
`hosted_first_repositories` and let `run` confirm the usual route: the
`rollback not verified` warning is gone. A value restored before that is replaced
without counting. Then read the record, using the repository name in lower case:

```sh
recorded=$(jq -er '.hosted_variables["owner/repo"].previous' applied.json) &&
  printf '%q\n' "$recorded"
```

Treat the value as untrusted: look at it before you use it, and keep it quoted.
The command prints nothing when the record is `null`. There was no variable then:
keep it while a workflow reads it, and delete it yourself only if none does.

To restore it:

1. Check the log and the `cancelled` entries in `applied.json` for pending
   recoveries. Stopping the
   controller between a cancellation and its rerun leaves that run cancelled, so
   let them finish or take them over yourself.
2. Stop the applied controller and confirm the process has exited, for example
   with `systemctl --user status zerobill` or `docker compose ps`. You are now the
   only writer. Every repository of this owner keeps its last value until the
   controller runs again, including hosted labels that keep spending.
3. Check that the recorded value is still safe today. Do not write it otherwise:

   | Recorded value | Write it only if |
   | --- | --- |
   | Your self-hosted label | A runner with that label is online, and this repository may use it. The fallback label stays with the repositories already allowed. |
   | `hosted_first_label` | The controller is running and still enrolls this repository. |
   | `ubuntu-latest` or a Blacksmith label | The provider's spending block is on, the provider has free minutes left and has no open incident. |
   | `zerobill-wait` | Always free of charge. Jobs queued on it do not start while the controller is stopped. |
   | Anything else | You can name the runners that serve it and what they cost. |

   If it is not safe, write `zerobill-wait` instead. The restoration then stays
   pending.
4. Write it and read it back. The read must return the value you wrote:

   ```sh
   gh variable set CI_RUNNER --repo OWNER/REPO --body "$recorded"
   gh variable get CI_RUNNER --repo OWNER/REPO
   ```

5. Start `run` again. Its first check after workflow discovery reads the variable
   before writing and logs `read back as recorded`. It then writes the usual
   route, as described below.

These commands need the variable access that `run --apply` already uses. Queued
jobs keep their labels, and nothing is cancelled. Keep the controller running for
jobs on the pool: GitHub cancels a job that waits 24 hours for a self-hosted
runner.

Starting `run` again replaces the recorded value: with the usual routing
if you removed the repository from `hosted_first_repositories`, and with
hosted-first routing if it is still listed. ZeroBill has no setting that keeps one
repository's literal value while it routes the others.

The repository tests rehearse both rollbacks against recorded responses. They
cannot show these, which need your own evidence on a private canary:

- a job ran on the recorded value before you enrolled;
- `run` and any other writer are stopped;
- runners, spending block, free minutes and incidents at the time you restore;
- GitHub's read after your write, and that the queued jobs later ran.

### Not verified against a real bill

Tests serve recorded responses. No real account has confirmed that:

- the billing report names standard Linux minutes `Actions Linux`, names a
  repository as `name` or `owner/name`, or reports zero `netAmount` for included
  and public usage. GitHub documents the fields, not these values;
- the plan is reported as `free`, `pro` or `team` for every account with its own
  allowance, or how enterprise organizations share theirs. GitHub's REST and
  billing pages do not say;
- how far the report lags behind finished jobs;
- a budget that stops usage rejects the next job. ZeroBill reads no budget;
- Blacksmith bills the minutes ZeroBill estimates, or shares its free tier the way
  your confirmation assumes;
- the report leaves out self-hosted minutes. A separate minutes SKU for them would
  keep GitHub ineligible;
- GitHub's run and job counts always match what it lists. If they do not, hosted
  tiers stay ineligible and jobs wait on the pool's label.

Check these on a private canary with a spending block in place before relying on
hosted-first routing.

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

None of this is activated in production. Only
[hosted-first repositories](#hosted-first-repositories) connect it to periodic
routing.

| Part | State | Details |
| --- | --- | --- |
| Controller | Wired to `zerobill controller`, and opt-in: it needs its own config with `enabled: true`. It only reads GitHub. | [Controller](controller.md) |
| Linux host | `zerobill host` is opt-in. Its `run` refuses, and starts no guest, unless the config also sets `start_guests`, which requires Casa or Studio with conservative accounting and isolated Tart guests. `host control serve` starts and stops one installed unit for its socket. No listener fence ships; SDK withdrawal is off outside that driver. | [Host agent](host-agent.md), [guest gates](testing.md#linux-guest-gates), [withdrawal](withdrawal.md), [SDK withdrawal](sdk-withdrawal.md), [native lifecycle](native-lifecycle.md), [measurements](hostmeter.md), [local drain](local-drain.md), [Studio attribution](studio-attribution.md) |
| Local drain | `zerobill drain` signs a launcher's or operator's request for `studio` or `casa`. It fails unless that host's agent runs with `start_guests`. | [Local drain](local-drain.md) |
| Apple host | No driver ships. | [Apple guest gates](testing.md#apple-guest-gates) |

Tests use fakes and local fixtures. This repository records no passed live check
for the controller or a host, so treat each one as unrun.

## Queue bridge for the shared label

The opt-in [controller](controller.md) runs this, and hosted-first routing applies
its trust rules before it writes. `internal/demand` turns one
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
applied routes and keeps new decisions in memory. It saves no decisions, alert
records or status snapshot. A restart can repeat a routing notification.

To avoid webhook messages, leave `notify` or its environment equivalent
`ZEROBILL_NOTIFY` unset. Otherwise, routing changes trigger real messages
marked `[log only]`. Zerobill sends low-capacity and recovery warnings only
with `--apply`.

With Blacksmith enabled, both preview and `status --refresh` can update the
local usage cache (`cache.json`). The first check after upgrading fetches completed attempts again if the cache predates pricing verification. A successful `status --refresh` also saves
`status-refresh.json` and sends no notifications. A hosted-first config does
neither, as below.

### Hosted-first shadow

`status --refresh` checks enrolled workflows against the controller config
before recommending a runner. If the controller would refuse a repository,
its `CI_RUNNER` row shows `unchanged` and the reason. A recommendation
assumes the running controller uses that same config.

With `hosted_first_repositories` set, `run` without `--apply` and
`status --refresh` write no file and send no message, for every route and not
only the enrolled ones. They write no `cache.json`, `applied.json`,
`status.json` or `status-refresh.json`, so their claims exist only in their
output. A set `notify` receives nothing, and no variable or job changes on
GitHub. You can run them with the applied controller's state directory: they
read its routes, pauses and usage cache.

The shadow reads `cache.json` and keeps what it adds in memory, so later checks
reuse it. Without a cache from `run --apply`, each start of `run` and each
`status --refresh` reads this month's job history again, which costs GitHub API
requests and can take several checks. A bare `zerobill status` shows only what
`run --apply` or an earlier non-hosted-first refresh saved.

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
