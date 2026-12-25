## 1. Implementation

- [x] 1.1 Add the settings, provider and route order, with file, environment and routing tests.
- [x] 1.2 Keep the fallback available with a long queue and between runners, with tests.
- [x] 1.3 Move queued runs onto the fallback only when their pool has no runner, and never drop a cancelled run, with tests.
- [x] 1.4 Update the reference, homelab guide, README and examples.
- [x] 1.5 Queue jobs on the fallback label when nothing is usable, with tests.
- [x] 1.6 Skip runs whose jobs cannot be read and share queue reads within a check, with tests.

## 2. Acceptance

- [x] 2.1 After the operator deploys, confirm that a job runs on the fallback while the primary pool is down and hosted minutes are used up.
