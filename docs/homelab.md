# Self-hosted runner guide

A spare machine, such as an old laptop, a mini PC or a gaming PC you are not using, can
run your CI for free. It needs only outbound HTTPS; GitHub never connects to it.

## 1. Install GitHub's runner

Use GitHub's own runner, so no third-party code holds your registration token.

1. Open **Settings → Actions → Runners → New self-hosted runner** on your organization,
   or on a repository for a personal account. In an organization, register it there and
   not on one repository, so zerobill sees whether it is online.
2. Run the commands GitHub shows, adding a label for zerobill:

   ```sh
   ./config.sh --url https://github.com/YOUR_ORG --token TOKEN_FROM_THAT_PAGE --labels home-ci --unattended
   ```

3. Run it as a service so it starts with the machine:

   ```sh
   sudo ./svc.sh install && sudo ./svc.sh start
   ```

4. Install Docker if your jobs use `services:` or `docker build`.

Keep it safe:

- Private repositories only. On a public repository, a fork's pull request could run code
  on your machine. Organization runner groups block public repositories by default.
- Run it under its own user, with nothing it should not reach, such as SSH keys.

## 2. Tell zerobill

```yaml
owner: your-org
self_hosted_label: home-ci
```

Run these checks on the machine hosting zerobill. Its GitHub credential needs access
to the same owner and the runner must be allowed to serve your private repositories.
No Forge IP address, inbound port or direct connection from zerobill is required:
both communicate with GitHub. When reads succeed, zerobill prefers usable matching
runners. GitHub reporting delays and the configured check interval affect detection.

## Travel

On the controller machine, pause the runner before switching it off. This lets jobs
go straight to the hosted tiers without waiting for queue-stall detection:

```sh
zerobill pause runner 14d
```

Wait for a successful applied check on that controller. Inspect `paused.runner`
and the route in its JSON log, then verify the repository's actual runner variable.
While the runner is paused and hosted free capacity is at its reserve, jobs queue
on `zerobill-wait`. Use the [private acceptance workflow](testing.md#private-repository-acceptance)
if you need proof that GitHub can assign and start a job on the selected route.

`zerobill resume runner` brings it back early. Verify the next successful applied
check before relying on self-hosted capacity.

## Actions Runner Controller

GitHub can list ARC scale-set runners with empty labels. For a scale set named
`home-ci`, use the scale-set name for workflow routing and match the registered
runners by the prefix in their names:

```yaml
owner: your-org
self_hosted_label: home-ci
self_hosted_name_prefix: home-ci-runner-
```

Include the trailing hyphen to match the scale set's runner names precisely.
With a warm pool, ZeroBill sees capacity when GitHub reports a matching runner
online. For an empty pool that provisions after a job queues, see the
[on-demand availability rules](reference.md#how-a-runner-counts-as-down).

## A second machine as the last resort

Set `self_hosted_fallback_label` for a smaller or slower machine that should run jobs
only when your main runner is down and the free hosted minutes are used up:

```yaml
self_hosted_label: home-ci
self_hosted_fallback_label: spare-ci
self_hosted_fallback_name_prefix: spare-ci-runner-
```

Give the machine only the fallback label, or GitHub can also assign it jobs meant for the
main runner. Jobs also wait on this label while the machine is off, and start when it
returns. Pause it with `zerobill pause fallback`. To use the fallback label for
all jobs that read `vars.CI_RUNNER` in one repository, add its name to
`fallback_only_repositories`, for example `[example-infra]`. Repositories in
`hosted_only_repositories` use hosted VMs for that variable. Check that your jobs
work on the fallback runner’s CPU architecture, and set `platforms:` on image builds.

## Runners created per job, such as GARM

[GARM](https://github.com/cloudbase/garm) creates a runner for each job. Configure
the pool and label together:

- **Use the label every pool shares.** If GARM has a forge pool and a laptop pool, both
  labelled `home-ci` with priorities, set `self_hosted_label: home-ci` only if you want
  both included. Give optional machines a separate label to exclude them. GARM still picks which pool
  runs the job; zerobill only decides between your pools and the free tiers.
- **Keep an idle runner online** with a warm pool, such as GARM's
  `min-idle-runners`. Zerobill sees the pool return on a successful check once
  a matching runner is online.
- **Opt in for pools that register only after a job queues.** Set
  `self_hosted_on_demand: true` to allow a pool with no matching registrations.
  See the [availability rules](reference.md#how-a-runner-counts-as-down) for
  retry timing after a queue stall.
- **Register the pools where zerobill reads runners:** at organization level when
  `owner` is an organization, on the repositories for a personal account.

A job can wait longer than `queue_timeout` (default 2 minutes) if its runner
goes offline after the job queues or an on-demand pool fails to start it. When an eligible hosted
tier has free capacity, zerobill can move `CI_RUNNER` and recover a queued job that
passes the [recovery guards](reference.md#what-run---apply-does). Later jobs read
the new label. Compare cold-start time with `queue_timeout`, and check the runner
inventory for busy runners or extra labels. On organizations, check the runner
group's allowed repositories and workflows in GitHub. Check run status and
environment approvals before treating a GitHub wait as a pool outage.
