# SDK withdrawal

An opt-in way to take an idle runner away from a running Linux guest, without a [`linuxhost.Fence`](withdrawal.md). It removes the registration with `RemoveRunner` from `github.com/actions/scaleset` v0.5.0, which answers `JobStillRunningError` while a job holds the runner.

It is off by default. The [host agent's](host-agent.md) guest driver, `hostagent.OpenGuests`, turns it on, and runs only for a host config that sets `start_guests`. Nothing here runs against GitHub.

## What it rests on

GitHub documents no contract for this behaviour, and the SDK is in public preview. An operator drill on temporary branches in a private repository looked up a just-in-time runner created through REST with `GetRunner` and removed runners with `RemoveRunner`. An idle runner drew `204`. A busy one drew `JobStillRunningError`, including a runner that was assigned a job and had not started it. All nine jobs succeeded, six of them racing dispatch. Such a drill can disprove the behaviour but cannot prove it, and it used neither ZeroBill's registrar nor its host.

The operator approved code and offline tests only. The tests use the pinned SDK against a fake HTTP service, so they show what ZeroBill does with each answer, not what GitHub answers.

## Turn it on

Both halves are needed, and every slot must be empty. `OpenGuests` sets both for every owner and uses the token in the owner's `token_file` to register and to remove.

- `registration.Config.Withdrawal` maps each opted-in owner ID to a token with Administration write on its enrolled repositories. The SDK client is built per removal and scoped to one repository.
- `linuxhost.Config.Withdrawal` is `true`, `Open` gets a `nil` fence and the registrar as its `Authority`.

`Open` refuses a fence together with withdrawal, and refuses a slot record that holds a guest started without it. A host with withdrawal on and an owner that did not opt in keeps that owner's running guests.

For an opted-in owner `Registrar.Remove` is `Registrar.Withdraw`, so no path sends it the REST `DELETE`, which [forces the removal](https://docs.github.com/en/rest/actions/self-hosted-runners#delete-a-self-hosted-runner-from-a-repository).

## What one withdrawal proves

In this order, and any failure keeps the guest, its registration record and its charge:

1. GitHub still shows the enrolled path as that repository of that owner.
2. The runner list has exactly the recorded ID under exactly this name, and the job records show no unfinished job on it.
3. The SDK's `GetRunner` returns the same ID and the same name, case included, and no scale set ID.
4. `RemoveRunner` answers `204`. `JobStillRunningError` reports the guest as busy.
5. The registrar saves the confirmation.
6. The host reads GitHub again and requires no unfinished job and no listed runner.

Only then does the host stop the unit or VM, without force, and it releases the slot only after a later measurement reports zero for it.

No SDK request is retried or follows a redirect, and each uses a new HTTP/1 connection. Errors from the SDK are reduced to a category and never quote a token or a service response.

## What keeps a running guest

`404`, `AgentNotFoundException`, a runner missing from either lookup, another status, a redirect, a timeout, a lost answer and a confirmation that could not be saved all leave the removal unconfirmed. A later attempt starts again at step 1. Once GitHub no longer lists the runner, nothing is sent: absence is never read as confirmation.

Once GitHub lists no runner under the name, a guest needs no confirmation in three cases: it exited, it never got its registration, which the slot record marks before handing it over, or the host already recorded its withdrawal. A runner still listed goes through the steps above, also for a guest that exited.

## Limits

- A removal that fails or goes unanswered leaves the listener open. A draining guest can still take a job, also under memory pressure or an exclusive local drain, and that job runs to completion.
- If the removal happened and its answer was lost, the guest keeps its charge until it exits by itself or the operator checks it. The runner is expected to leave once its registration is gone, which is untested here. The repository is also [held](testing.md#a-lost-removal-reply), which outlasts the slot and a restart.
- The SDK's own consumer [reports](https://github.com/actions/actions-runner-controller/blob/75465c0b46dd2a78844959f155d42a7860c5d146/docs/adrs/2022-12-27-pick-the-right-runner-to-scale-down.md) that the removal answers success for a runner that does not exist. A runner that disappears between steps 3 and 4 would be recorded as confirmed. Step 6 still catches a job GitHub shows, not one it does not show yet.
- The SDK normally retries a `401` or `403` while a new token settles. Here that attempt fails and the next one starts over.
- An owner's GitHub outage keeps its idle guests charged.

## Turn it off or roll back

Drain the host first. A host without withdrawal needs a fence, and none ships. An older build rejects a slot or registrar record that holds the new fields. No command converts or recreates them, so after a drain keep every record pending an authorized reconciliation.

## Before activation

Studio uses SDK withdrawal only for an offline, idle registration that the host proves never reached its guest. After handoff the Tart pilot uses completion-only drain. It leaves registered
listeners alone and waits for verified exit and deregistration. Keep
production activation gated on qualification of that driver path. The [GitHub runner scale-set controller issue
#4736](https://github.com/actions/actions-runner-controller/issues/4736) reports
that GitHub accepted a removal during a scale-set deletion while a newly started
job was running. That is a different runner lifecycle from the repository-scoped
trial, but it rules out treating busy refusal as a general guarantee. The
two-job Studio trial proves the active-job completion path. It leaves the
idle withdrawal race open.

Each needs operator approval and a disposable scope:

- Race job dispatch against removal many more times than the drill's six. No job may fail or lose its runner after a `204`.
- A job queued around a successful removal stays queued and runs on the next runner.
- A guest whose registration was removed, with the answer dropped, exits by itself.
- The [live checks](testing.md#before-activation) for stop behaviour and memory return on each real host.
- `start_guests` in the host's config.
