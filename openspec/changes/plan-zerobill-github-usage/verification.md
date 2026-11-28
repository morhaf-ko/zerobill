# Implementation verification

## Request fixture

`go test ./cmd/zerobill -run TestPollingRequestBudget -count=1 -v` drives 60
one-minute controller checks per case with 15 private repositories and one
variable per repository. Each workflow discovery sees two files per repo.
The busy case has six attempts of one run with 12 active-run job observations.
The rollover case switches billing months after 30 measured ticks. All calls
go to a deterministic in-process REST fixture. The counts are measured HTTP
attempts and counts of statuses other than 304. The fixture does not measure
actual GitHub charges or latency and returns matching ETags on most unchanged
responses. It excludes startup and workflow recovery mutations.

| Quiet hour endpoint class | Baseline attempts | Implemented attempts | Implemented non-304 |
| --- | ---: | ---: | ---: |
| Organization runners | 60 | 60 | 0 |
| Queued runs | 900 | 900 | 15 |
| In-progress runs | 900 | 900 | 15 |
| Repository inventory | 61 | 60 | 0 |
| Runs created this month | 900 | 900 | 15 |
| GitHub billing usage | 60 | 60 | 60 |
| Variables | 900 | 180 | 15 |
| Workflow directories | 15 | 15 | 0 |
| Workflow files | 30 | 0 | 0 |
| Total | 3,826 | 3,075 | 120 |
| Mean per tick | 63.77 | 51.25 | 2.00 |

| Fixture | Baseline attempts and non-304 | Step 2 attempts and non-304 | Final attempts | Final non-304 |
| --- | ---: | ---: | ---: | ---: |
| Quiet | 3,826 | 3,075 | 3,075 | 120 |
| Busy | 3,844 | 3,093 | 3,093 | 148 |
| Rollover | 3,826 | 3,075 | 3,075 | 135 |

The busy case adds six all-attempt jobs requests (six 200) and 12 latest jobs
requests (six 200 and six 304). Changed run views add five 200 responses for
runs-created and eleven for in-progress lists compared with the quiet case.
Month rollover adds 15 new 200 responses for the new runs-created query.

The quiet baseline and step 2 match the [design](design.md). Step 3 keeps live
capacity and inventory reads, so attempts remain higher than the design's
2,259/hour projection. Holding this implementation's 60 unconditional billing
reads fixed, a 75% ETag hit rate among the other 3,015 quiet requests would
result in about 814 charges per hour. No validator support would leave all
3,075 quiet attempts potentially chargeable. The real hit rate and shared
bucket acceptance require comparable production windows.

## Capacity, recovery and identity

The existing billing report cannot quantify unreported or in-flight usage.
The Blacksmith history can omit older re-runs and does not establish a bound
from effective concurrency and vCPU mix. Keep those collectors live, including
a current owner inventory for full Blacksmith coverage. Discovery reuses that
inventory when the scans coincide. A release with an evidence-backed bound
can revisit the five-minute projection.

The tests cover a billing request crossing midnight UTC, Retry-After across
checks, partial variable writes, periodic drift, pagination after 304, and
later jobs queuing under an unchanged active run. A full terminal inventory
page is read unconditionally so a new next link can be found. Large history
responses cannot evict active-run validators. Interrupted discovery resumes
at its next unfinished repository. An interrupted Blacksmith collection
retains completed attempts but withholds a capacity result until a complete
check. The controller fixture runs the whole sequence on one-minute ticks:
it finds a later job, switches the variable on the first tick beyond its
queue timeout, cancels, submits and verifies the replacement attempt, and
switches back on the tick when the idle runner returns.

The existing installation cannot be selected for runtime delivery without
proof of complete repository coverage, the exact organization billing report
and an approved renewable installation-token source. No credentials, grants
or App configuration are required for this source change. Revisit the
[installation gates](design.md#installation-identity) only if the production
measurements justify it. Events still need webhook ownership and would not
remove the required runner checks, so there is no event pilot in this change.

## Production acceptance

Use the v0.6.1 telemetry release for the quiet baseline. The operator waived
the busy baseline on 2026-11-28. Compare the reduced-volume release at
comparable completed checks. Inspect
per-endpoint status counts, latency, health, routing/recovery logs and the
operator's independently measured shared quota. Apply and rollback through
the platform's existing version declaration with its tag and digest.

### v0.6.2 production rollout

The operator merged [platform PR #590](https://github.com/morhaf-labs/vps-infra-v2/pull/590)
at `8833727ef5bf74867ce9e6d2b4aa1cf317a06601`. Its
[main-push apply](https://github.com/morhaf-labs/vps-infra-v2/actions/runs/46164659308)
passed. The pod started at 16:23:27 UTC on 2026-11-28 and reported a ready
replica on the expected immutable image. Its running image ID matched
`sha256:3bf4f70c86a063a2b82cf8b3b4121fb85a7338d2036ccddf189c81d24ff3e24d`.
The initial inspection showed zero restarts and readiness at `/healthz`.


### Post-apply routing and request comparison

The read-only rollout inspection found **zero healthy checks** in the
16:23:27–16:33:49 UTC startup window. The first check waited for discovery.
After discovery found the 15 managed repositories, all nine checks hit the
one-minute deadline while reading Blacksmith monthly history. The elapsed
deadline prevented the billing request and the service skipped routing writes.
Check starts remained 60 seconds apart. No routing changes, cancellations or
reruns occurred in the window.

| Endpoint class | v0.6.1 quiet-hour attempts | v0.6.2 startup attempts | v0.6.2 304 | v0.6.2 no HTTP response |
| --- | ---: | ---: | ---: | ---: |
| `login` | 0 | 1 | 0 | 0 |
| `owner_type` | 0 | 1 | 0 | 0 |
| `org_plan` | 0 | 1 | 0 | 0 |
| `org_runners` | 49 | 15 | 5 | 0 |
| `runs_queued` | 735 | 195 | 60 | 0 |
| `runs_in_progress` | 735 | 195 | 60 | 0 |
| `jobs_latest` | 4 | 1 | 0 | 0 |
| `repo_inventory` | 50 | 14 | 4 | 0 |
| `runs_created` | 1,985 | 262 | 0 | 9 |
| `jobs_all` | 13 | 2 | 0 | 0 |
| `billing_usage` | 49 | 0 | 0 | 0 |
| `workflow_directory` | 18 | 18 | 0 | 0 |
| `workflow_file` | 50 | 50 | 0 | 0 |
| `variable` | 735 | 0 | 0 | 0 |
| `run` | 1 | 0 | 0 | 0 |
| **Total** | **4,424** | **755** | **129** | **9** |

The v0.6.2 startup window had 617 HTTP responses other than 304, including
two 404s and zero 403s or 429s. All 253 successful `runs_created` responses
advertised an ETag. That endpoint returned zero 304s and reached a p95
response-header latency of 2,144 ms. The 129 HTTP 304s show that live
conditional requests reached GitHub. They do not establish a comparable
hourly reduction because v0.6.2 completed no healthy checks. The minimum
shared core quota reported in ZeroBill response headers was 3,346 in the
startup window.

The exact released code passed the focused conditional pagination, late-job
discovery and guarded recovery tests again. The production result demonstrates
minute poll starts and failed routing verification. That window left
task 2.4 unverified. No recovery operation was forced in production.

### v0.6.3 fix-forward regression

A controller regression replays 40 monthly history requests with
simulated transport time and production-like cache pressure. On v0.6.2,
the cold check times out and evicts early pages. The next check redownloads them, hits the deadline
again and skips writes. With compressed history pages in the same byte
budget, the next check revalidates the cached prefix, finishes all providers
and reconciles variables. An incomplete cold check still blocks writes.
A separate 100-run REST page measured 1,270,475 JSON bytes and 75,558
bytes with fast DEFLATE compression.

A two-request CLI diagnostic returned 304 with a weakly equivalent ETag.
v0.6.2 needed an unconditional GET in a fixture reproducing that response.
v0.6.3 accepts the weak match for `If-None-Match` and still verifies the
response URL and cached body. Both fixes preserve pagination, the
one-minute interval and fresh capacity reads.

The [verified rollback](https://github.com/morhaf-ko/zerobill/pull/32#issuecomment-7243501861)
restored v0.6.1 and ten healthy completed checks. Use its existing image
digest as the rollback target for the next promotion.

### v0.6.3 production rollout

The operator merged [platform PR #594](https://github.com/morhaf-labs/vps-infra-v2/pull/594)
at reviewed head `969f989` and merge commit `19df79a`. Platform main
advanced before that workflow applied. The
[owning main-push apply](https://github.com/morhaf-labs/vps-infra-v2/actions/runs/46187869513)
passed at `37d396f` with the approved pin.

The production pod started at 20:49:43 UTC on 2026-11-28. Kubernetes reported
one ready replica, zero restarts and the expected running image digest
`sha256:02d6edf795f79439182e34f1f25c27886231a2d0d2123114a626a8cc54dba28a`.
The initial check discovered repositories. The next cold check hit the
interval deadline and skipped writes. Its successor finished at 20:52:24 UTC,
observed all three providers across 15 repositories and reported zero errors.
The next three checks also completed without errors. The startup inspection
recorded 150 history responses with HTTP 304.

### Live request comparison

From 20:53 to 21:53 UTC on 2026-11-28, v0.6.3 completed 60 healthy apply
checks with all three providers and 15 managed repositories. Check starts
were 60 seconds apart, including the longest gap. The window contained
4,565 HTTP attempts, 4,472 HTTP 304s, 91 HTTP 200s and two HTTP 404s. There
were zero access-denied or throttled responses and zero transport failures.
The window recorded zero variable changes, cancellations and reruns.

The v0.6.1 production baseline made 4,424 HTTP attempts over 49 healthy
checks. The v0.6.3 hour made 3.2% more HTTP attempts with 11 more completed
checks. Attempts per check fell from 90.29 to 76.08 (15.7%). Responses
other than 304 fell from 90.29 to 1.55 per check (98.3%). Authorized
HTTP 304s are exempt from primary REST charges. Non-304 responses are the
comparison proxy for potential charges. The independent quota check is
recorded separately below.

The live traffic included 900 queued and 900 in-progress list reads, which
is 15 of each per check. Monthly-history response headers fell from a
2,097 ms p95 to 453 ms. The exact released code passed conditional
pagination and the end-to-end failover and guarded recovery fixtures.
The production window exercised regular polling and conditional revalidation.
Recovery mutations were exercised in the fixtures.

| Endpoint class | v0.6.1 attempts | v0.6.3 attempts | v0.6.3 304 | v0.6.3 other responses | p95 headers before / after (ms) |
| --- | ---: | ---: | ---: | ---: | ---: |
| `billing_usage` | 49 | 60 | 0 | 60 | 643 / 596 |
| `jobs_all` | 13 | 10 | 5 | 5 | 468 / 344 |
| `jobs_latest` | 4 | 7 | 4 | 3 | 428 / 373 |
| `org_runners` | 49 | 60 | 57 | 3 | 639 / 523 |
| `repo_inventory` | 50 | 60 | 55 | 5 | 566 / 640 |
| `run` | 1 | 0 | 0 | 0 | 299 / — |
| `runs_created` | 1,985 | 2,400 | 2,388 | 12 | 2097 / 453 |
| `runs_in_progress` | 735 | 900 | 897 | 3 | 331 / 313 |
| `runs_queued` | 735 | 900 | 900 | 0 | 319 / 310 |
| `variable` | 735 | 150 | 150 | 0 | 315 / 309 |
| `workflow_directory` | 18 | 18 | 16 | 2 | — / 305 |
| `workflow_file` | 50 | 0 | 0 | 0 | 333 / — |
| **Total** | **4,424** | **4,565** | **4,472** | **93** | |

The workflow-directory p95 baseline has separate 200 and 404 figures in
[task 2.1](tasks.md#21-production-request-measurements). A combined baseline
percentile cannot be derived from those aggregates.

### Personal REST core quota

The operator added this acceptance on 2026-11-28 when retiring the dotfiles
`give-agents-github-identity` mission. Run it after the reduced-volume ZeroBill
release is healthy in production and the operator is doing normal multi-mission
work with the personal GitHub CLI identity. Use the existing personal
credential and its shared `core` bucket.

Run the sampler in the background. Take a sample at the start and once per
minute through the one-hour mark. Each sample calls `gh api rate_limit` once
and records its UTC timestamp and `resources.core` limit, remaining and
reset time. Read the sampler output once, after it finishes. Record the
window, number of samples, minimum remaining, any quota resets and the
pass or fail result here and in the polling PR evidence. A window passes
when every sample is strictly above 2,500 remaining. A missing sample
leaves acceptance unverified.

The operator confirmed that normal multi-mission work would be underway.
The quota sampler did not start because v0.6.2 failed the completed routing
check gate. That release produced no personal CLI acceptance result. The
ZeroBill response-header minimum above is a separate observation.

For v0.6.3, the first quota hour ran from 20:53 to 21:53 UTC on 2026-11-28
under the default first-healthy-check assumption for normal multi-mission
work. All 61 samples reported the 5,000-request personal REST core limit.
The hour **failed** with a minimum of 1,486 and 19 samples at or below
2,500. It started at 1,653, before the bucket reset at 21:11:28 UTC, and
finished at 4,730. The next sample window began after the bucket had
replenished on the healthy v0.6.3 deployment.

### Replenished quota window

The second window ran from 21:53:45 to 22:53:45 UTC on 2026-11-28 after the
bucket had replenished. It used the same personal CLI identity and normal
multi-mission work assumption. It returned 61 valid samples across
61 scheduled reads. The minimum remaining quota was 4,476,
from 4,729 at the start to 4,476
at the end. The API reported reset times of 22:11:33, 23:11:46, 23:11:49 UTC.
The window **passed** with 0 samples at or below 2,500.

The second hour began on v0.6.3. The production v0.8.0 pod started at 22:22:49 UTC.
That release descends from the fix-forward commit and uses the same
`internal/github` code. After discovery and one cold deadline, all three
providers returned a healthy check at 22:25:29 UTC. This window measures
the operator's shared personal bucket across both releases. The v0.6.3
live request comparison used its own full hour.
