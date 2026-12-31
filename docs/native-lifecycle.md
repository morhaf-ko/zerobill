# Native scale set lifecycle

The supervisor may stop an idle guest only after it proves that the guest's runner
can take no job. `internal/linuxhost` asks a host-side `Fence` for that proof, and
no `Fence` exists. This note records whether GitHub's scale set APIs can supply
it, as of 2026-12-31.

## Decision

- **No-go** for activating milestone 2 with either scheduler. Nothing proves
  withdrawal yet. A [live drill](#live-drill-results) found no counterexample,
  which is not proof.
- **No-go** for replacing polling with the scale set listener in milestone 2. It
  cannot hand back an acquired job, rebuild job identities after a restart or
  show that it delivers work at zero advertised capacity.
- **Go** for implementing one smaller change behind a disabled opt-in: keep
  polling and withdraw a runner with a removal that GitHub refuses for a busy
  one. The operator approved the implementation and offline tests, not
  activation. The removal rests on a limited sample and on behavior that GitHub
  does not document as a contract.

## Which removal can serve as the fence

GitHub documents the REST endpoint as one that
[forces the removal](https://docs.github.com/en/rest/actions/self-hosted-runners#delete-a-self-hosted-runner-from-a-repository)
of a runner. A registrar built on it cannot withdraw a runner safely, even if a
busy runner happens to draw an error.

The pinned SDK's `RemoveRunner` calls another API,
`DELETE _apis/distributedtask/pools/0/agents/{id}`, and reports
`JobStillRunningError`. The official controller, ARC, removes idle runners with
it and keeps any runner that draws this error. Its
[design record](https://github.com/actions/actions-runner-controller/blob/75465c0b46dd2a78844959f155d42a7860c5d146/docs/adrs/2022-12-27-pick-the-right-runner-to-scale-down.md)
says the service refuses a runner that has been assigned a job and raises the
error from the database call. That suggests an atomic check and delete. It is an
inference from the official consumer, and the SDK is in public preview.

The same record says the call answers success for a runner that does not exist.
Take the ID from the registration response or a lookup by name, never from a
guess.

## What the listener can do

"Tested" names a fixture in `internal/collect/testdata/scaleset`. The fixtures use
the real SDK against a loopback server, so they show client behavior only.

| Need | Answer | Basis |
| --- | --- | --- |
| Reserve host resources before acquiring | Partly. A ledger write can precede `AcquireJobs`. The listener then deletes the offer even if the service granted only part of it, and nothing documents a new offer for the rest. | Tested: `TestPartlyAcquiredOfferIsDeleted` |
| Start from zero warm capacity | Unproven. The service assigns work against the advertised ceiling, so the host must reserve before it advertises. A live drill has not shown delivery at zero. | [SDK README](https://github.com/actions/scaleset/blob/v0.5.0/README.md), `TestColdLimit` |
| Start only for acquired work | By count only. Any runner in a scale set can take any job assigned to it, and `TotalAssignedJobs` includes running jobs. | SDK README |
| Lower capacity and keep accepted jobs | Running jobs: yes, if removal refuses. Acquired jobs without a runner: no. A poll already in flight keeps the old ceiling, and no call gives a job back. | Tested: `TestDrop`, `TestAcquisition` |
| Cancel after acquiring, before a runner is online | Memory is safe. With no guest, drop the reservation. With a guest, remove its runner. The official runner [exits once its registration is gone](https://github.com/actions/runner/blob/v2.339.1/src/Runner.Listener/Runner.cs), possibly after retries. | Upstream source |
| Expiry | GitHub requeues a job that a runner does not pick up [within 60 seconds](https://docs.github.com/en/actions/reference/runners/self-hosted-runners), reassigns an unclaimed scale set job up to three times and cancels a job [queued for 24 hours](https://docs.github.com/en/actions/reference/limits). The result after the third reassignment is undocumented. | GitHub docs, SDK README |
| Retry | The SDK resends acquisition and registration after a server error. Only an SDK example comment says acquiring twice does nothing. Store the runner name before registering and look it up after an unclear answer. | Tested: `TestAcquisition`, `TestLostRegistrationIsFoundByName` |
| Pressure | Remove idle runners and keep busy ones. Acquired jobs that get no runner may expire, so alert on them. Local limits still win. | Follows from the rows above |
| Restart | A new session returns totals, with no list of acquired requests. Deleted messages are gone. A session left by a crash can reject the next one for a while, and ARC retries for five minutes. | Tested: `TestDrop`; [ARC listener](https://github.com/actions/actions-runner-controller/blob/75465c0b46dd2a78844959f155d42a7860c5d146/cmd/ghalistener/main.go) |
| Delivery loss | GitHub redelivers messages that were not deleted. An empty poll carries no totals. Removal depends on no message, so a lost one cannot block memory return. | SDK README |

## When memory returns

Release a guest's charge in this order:

1. Ask for removal. Only `nil` or `RunnerNotFoundError` means the registration is
   gone. `JobStillRunningError` means a job holds it. Every other answer keeps the
   charge, including a bare `NotFoundError`, which any wrong URL also produces
   (`TestRemovalAnswers`).
2. Read GitHub's job records and require no unfinished job for that runner. This
   stays necessary because an administrator can force a busy runner out, and the
   SDK resends a removal whose answer was lost (`TestRemovalIsResent`).
3. Stop the guest gracefully, or let it exit.
4. Release the charge after a later measurement reports zero for the slot.

Every charge is then eventually released if GitHub becomes reachable again,
removal behaves as described, each job ends and the host's stop and measurement
work. A self-hosted job ends within
[five days](https://docs.github.com/en/actions/reference/limits). There is no
shorter bound. During a GitHub outage an idle guest keeps its charge, and a host
that cannot confirm a shutdown keeps it until the operator acts.

## Smallest viable path

Keep verified polling as the only scheduler, a repository-scoped REST
just-in-time registration for each guest and the supervisor's job-keyed ledger.
Add no listener, scale set or acquisition state.

The drill for this path has four checks:

1. Check that the agents endpoint accepts the ID of a runner registered through
   REST. ARC uses it only for scale set runners.
2. Check that it refuses a runner that holds an unstarted job and one that runs a
   job, and that the refusal is JSON. The SDK reads the exception name from no
   other kind of answer.
3. Race job dispatch against removal many times. No job may fail or lose its
   runner after a successful removal. A drill can disprove this guarantee but
   cannot prove it.
4. Confirm that a job queued around a successful removal stays queued and runs on
   the next runner.

The [2026-12-31 drill](#live-drill-results) met checks 1, 2 and 4 in the cases
it tried and found no counterexample to check 3. Behind the opt-in, implement
`linuxhost.Authority.Remove` with the SDK, return `ErrBusy` for
`JobStillRunningError` and remove before reading jobs. The SDK becomes a preview
dependency of the shipped binary.

This path gives up one property of the `Fence` design. A removal that fails or
goes unanswered leaves the listener open, so a draining guest can still take a
job, including during pressure or an exclusive local drain. That job then runs to
completion.

If a later run contradicts check 1, this removal is available only to scale set
runners, and the listener's gaps above still apply. If it contradicts check 2, 3
or 4, no safe withdrawal exists. In both cases keep the current deployment.

## Live drill results

The drill ran on 2026-12-31 UTC with operator approval, on temporary branches in
an existing private repository. It used a restricted app, separate disposable
ARM64 Linux containers, runner 2.339.1 and scale set SDK v0.5.0. Every
registration, replacements included, used the repository REST endpoint
`actions/runners/generate-jitconfig` with runner group ID 1. This repository
holds no script or fixture that reproduces the drill.

First, an empty REST just-in-time registration: the SDK's `GetRunner` confirmed
the exact runner by ID and name, `RemoveRunner` answered HTTP 204 and a separate
REST list showed zero runners.

Then nine synthetic push jobs, each with one step, a unique label and no
checkout, ran without hosted runners:

| Jobs | When `RemoveRunner` was called | Answer | Job ran on |
| --- | --- | --- | --- |
| 1 | While the job ran | HTTP 400, `JobStillRunningError` | Original runner |
| 1 | Assigned but not executing: the container was paused before dispatch, REST showed the runner busy and the container was unpaused after the call | HTTP 400, `JobStillRunningError` | Original runner |
| 1 | Idle, before dispatch | HTTP 204 | Replacement, after queueing |
| 4 | Racing dispatch, with varied timing | Removed | Replacement |
| 2 | Racing dispatch, with varied timing | `JobStillRunningError` | Original runner |

All nine jobs succeeded on their first attempt. The typed error means the SDK
read an exception name from a JSON answer. In GitHub's jobs API, the time from
job creation to start was 2, 5, 2 and 2 seconds on the four original runners and
77, 78, 77, 77 and 77 seconds on the five replacements. No cause is assumed.

Afterwards no trial branch, runner or container remained, the original services
were active and the default branch head was unchanged.

The sample is small and cannot prove that removal is atomic. The drill did not
test production wiring, listener exit or VM memory return, and it does not
authorize deployment. It changed no zerobill code or dependency.

## Reproduce

These are the offline fixtures, not the live drill. Run them from the repository
root with the modules cached.

```sh
(cd internal/collect/testdata/scaleset && GOPROXY=off go test -count=1 -mod=readonly -race -v .)
```
