## 1. Plan evidence

- [x] 1.1 Count v0.6.0 calls by endpoint and distinguish source estimates, measured production ticks and shared quota. See the production evidence and endpoint inventory in [design.md](design.md).
- [x] 1.2 Compare conditional polling, events, change detection, slower intervals, GraphQL and duplicate removal against GitHub's API documentation. See the endpoint inventory, rollout order and webhook and GraphQL assessment in [design.md](design.md).
- [x] 1.3 Evaluate the existing App installation, identity and permission boundaries, and operator steps. See installation identity in [design.md](design.md).
- [x] 1.4 Specify staged request budgets, failure behavior and one-minute failover acceptance. See the model and cache behavior in [design.md](design.md) and the [proposed specification](specs/github-polling/spec.md).

## 2. Implementation

- [x] 2.1 Instrument endpoint counts and record the v0.6.1 quiet production baseline. See [production request measurements](#21-production-request-measurements). The operator waived the busy window on 2026-11-28 to finish the mission that day.
- [x] 2.2 Add shared inventory, workflow SHA reuse and per-variable reconciliation, with partial-write and drift tests. See [verification](verification.md).
- [x] 2.3 Verify conservative capacity refresh and preserve failover during cold, quota-limited and month-rollover conditions. Keep the fresh-read fallback where usage cannot be bounded. See [verification](verification.md).
- [x] 2.4 Verify conditional pagination, workload savings and end-to-end failover and guarded recovery. See the [v0.6.3 live comparison](verification.md#live-request-comparison) and [fix-forward regression](verification.md#v063-fix-forward-regression). The v0.6.2 failure remains recorded.
- [x] 2.5 Evaluate App migration and optional event delivery against the design gates. See [verification](verification.md).
- [ ] 2.6 After the reduced-volume production rollout, verify the operator’s personal REST core quota stays above 2,500 remaining at each sample during one hour of normal multi-mission work. Record the result in this ledger and the polling PR. See [production quota acceptance](verification.md#personal-rest-core-quota).

### 2.1 Production request measurements

ZeroBill [v0.6.1](https://github.com/morhaf-ko/zerobill/releases/tag/v0.6.1)
adds request telemetry to the v0.6.0 production code. The
[platform apply](https://github.com/morhaf-labs/vps-infra-v2/actions/runs/46155293192)
ran at merge `e6575e7` and updated one resource. On 2026-11-28, the new pod
started at 14:36:15 UTC on image digest
`sha256:5e5794dc256961e3f7484eed2bcee6aac875ee29e0e86cba303feedb8de3459a`.
It had one ready replica, zero restarts and a one-minute interval. The first
applied check completed at 14:37:49 UTC across 15 managed repositories without
errors.

Use UTC hours after startup. Request counts use each transport result's
timestamp. Completed checks use the container log timestamp. The design's
3,826-request reference models 60 healthy ticks and one discovery scan.
Quota headers describe the shared personal REST bucket. The client events
attribute attempts to ZeroBill.

#### Quiet hour

2026-11-28, 14:38–15:38 UTC. ZeroBill issued **4,424 requests** across 49
completed apply checks and 15 managed repositories. That is 598 above the
modeled reference (+15.6%), or 90.3 requests per completed check. Monthly run
list pages accounted for 1,985 requests. The hour had four active-run jobs
reads, 13 history jobs reads, zero variable changes, zero cancellations and
zero reruns. All checks completed without errors.

| Endpoint class | Method | Status | Attempts | p95 response headers (ms) |
| --- | --- | ---: | ---: | ---: |
| `billing_usage` | GET | 200 | 49 | 643 |
| `jobs_all` | GET | 200 | 13 | 468 |
| `jobs_latest` | GET | 200 | 4 | 428 |
| `org_runners` | GET | 200 | 49 | 639 |
| `repo_inventory` | GET | 200 | 50 | 566 |
| `run` | GET | 200 | 1 | 299 |
| `runs_created` | GET | 200 | 1,985 | 2,097 |
| `runs_in_progress` | GET | 200 | 735 | 331 |
| `runs_queued` | GET | 200 | 735 | 319 |
| `variable` | GET | 200 | 735 | 315 |
| `workflow_directory` | GET | 200 | 16 | 338 |
| `workflow_directory` | GET | 404 | 2 | 225 |
| `workflow_file` | GET | 200 | 50 | 333 |
| **Total** | | | **4,424** | |

There were 4,422 HTTP 200s, two 404s and zero 304s, 403s or 429s. All 4,424
responses included `core` quota samples with limit 5,000. The minimum
remaining values in the two reset windows were 338 and 2,790.
The per-endpoint totals were [posted on the polling PR](https://github.com/morhaf-ko/zerobill/pull/32#issuecomment-7241636955).
