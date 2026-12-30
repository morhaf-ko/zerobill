## Design

Build a repository-scoped `CI_RUNNER` route with the existing last-resort provider as its sole provider and `zerobill-wait` as its waiting label. The existing policy already handles online, offline and paused fallback states. Guarded recovery uses the same reconciled route and still requires startable capacity before cancelling queued work.

Use the configured routes to resolve ownership and record which scoped routes discovery found. Keep the existing serialized snapshot field so previous snapshots can still show hosted-only rows.
