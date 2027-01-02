# Tasks

Each live step needs the operator's approval first. Nothing cancels a running job. Stop at the first failed step and follow the stop rule in the design.

## 1. Before anything runs

- [x] 1.1 Review runscaler without running it. Check: two separate readings, a vulnerability scan and the tag's commit agree on a verdict with conditions, recorded in the design.
- [x] 1.2 Show that the problem is real. Check: demand, memory and the cheaper alternative are recorded in the proposal.

## 2. One test on the Mac

- [x] 2.1 Run one job end to end: build the pinned commit, prepare one local image, stop the on-demand services, let the AI launcher run without its drain, and run one job from a private test repository. Check: the job passes, its VM is gone and its memory is back. Rollback: stop runscaler, delete its home, restore the launcher and start the services.
- [x] 2.2 Run the other checks in the design's pass table. Check: every row has a recorded result.
- [x] 2.3 Restore the services and the launcher, then decide. Check: one AI job starts through the normal launcher, and the record says go, or stop with the reason.

## 3. Organization jobs

- [ ] 3.1 Return the enrolled personal repository to `ubuntu-latest`, stop the on-demand services for good, remove the drain from the AI launcher, and start runscaler as a login service with an organization token, one set, both labels and a limit of two. First check that no other organization runner has a name starting with `runner-`. Check: it returns after a Mac restart and one AI job runs beside two CI jobs. Rollback: as in 2.1.
- [ ] 3.2 Set both labels in the router, set `self_hosted_name_prefix: runner-` and no last-resort prefix, and resume the self-hosted provider. Check with real jobs: a first job runs on the Mac, a job queued after a 2-minute wait runs hosted, and with both hosted providers paused a new job queues on the Mac and finishes. Rollback: pause the self-hosted provider and remove the last-resort label.

## 4. The remaining repositories

- [ ] 4.1 Route the platform repository. Check: its checks and one job that joins the private network pass on the Mac.
- [ ] 4.2 Add the personal private repositories that use noticeable minutes, with their own router. Check: one repository passes the three routing checks in 3.2.

## 5. Decide from a real week

- [ ] 5.1 After one week, record jobs on the Mac and hosted, failures, the longest wait, paid minutes and time with no VM. Check: paid minutes are zero, no job got stuck and the operator confirms that AI work was not disturbed. Then the operator may raise the limit to three.
- [ ] 5.2 Propose deleting the on-demand code and its specs in a separate change. Check: that change validates and lists what remains.
