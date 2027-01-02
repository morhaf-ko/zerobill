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

Tasks 3.1 to 3.3 change no live routing or service. Tasks 3.4 and 3.5 are live and wait for the operator.

- [x] 3.1 Add the tools from the design to a copy of the runner image, and keep the tested image. Check: in a fresh clone, as the runner user, the organization's shared PostgreSQL and browser checks pass and an amd64 container runs. The clone is gone afterwards.
- [x] 3.2 Write the organization settings and the login service, without a token and without loading it: one set, two new labels, a limit of two and every condition in the design. Check: `plutil -lint` passes, `runscaler validate` with a dummy token passes its settings and Tart parts and gets only a 401 from GitHub, and a comparison with the tested settings shows only the address, set name, labels, image and token name.
- [x] 3.3 Open the router change in the platform repository, without merging it. Check: its checks pass, and its policy preview changes only the router's settings.
- [ ] 3.4 Go live on the Mac: confirm that no other organization runner has a name starting with `runner-`, return the enrolled personal repository to `ubuntu-latest`, stop the on-demand services, remove the drain from the AI launcher and start the login service with an organization token. Check: `runscaler validate` passes with that token before the service is loaded, GitHub lists the set, it returns after the operator logs in again, and one AI job runs beside two CI jobs. Rollback: as in 2.1.
- [ ] 3.5 Merge the router change, then resume self-hosted routing. Check with real jobs: a first job runs on the Mac, a job queued after a 2-minute wait runs hosted, and with both hosted providers paused a new job queues on the Mac and finishes. Rollback: pause both the self-hosted route and the last resort, then revert the router change.

## 4. The remaining repositories

- [ ] 4.1 Route the platform repository. Check: its checks and one job that joins the private network pass on the Mac.
- [ ] 4.2 Add the personal private repositories that use noticeable minutes, with their own router. Check: one repository passes the three routing checks in 3.5.

## 5. Decide from a real week

- [ ] 5.1 After one week, record jobs on the Mac and hosted, failures, the longest wait, paid minutes and time with no VM. Check: paid minutes are zero, no job got stuck and the operator confirms that AI work was not disturbed. Then the operator may raise the limit to three, and decide whether to remove the older runner VMs.
- [ ] 5.2 Propose deleting the on-demand code and its specs in a separate change. Check: that change validates and lists what remains.
