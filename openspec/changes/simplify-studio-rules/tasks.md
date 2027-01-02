# Tasks

Each live step needs the operator's approval first. Nothing cancels a running job.

## 1. Runners beside AI work

- [ ] 1.1 Return the enrolled personal repository to `ubuntu-latest`, stop the on-demand controller, its host agent, watchdog and router on the Mac, and remove the drain from the AI launcher while keeping its lock. Check: one AI job runs, a second waits for it, and the repository's checks pass on GitHub. Rollback: restore the launcher and start the services.
- [ ] 1.2 Build one Tart base (2 CPUs, 5 GiB, Docker, the recorded Softnet lists, weekly Docker cleanup) and one ordinary runner from it with a test label. Check: every isolation test passes before registration, one private repository's normal checks pass on it, including a service container and an amd64 image, and it returns online after a Mac restart. Rollback: remove the registration and the VM.
- [ ] 1.3 Clone it to three. Run one transcription and one render three times alone and three times while all three runners are busy. Check: no AI run fails and the operator accepts the recorded times. Otherwise turn off one VM and repeat.

## 2. Routing

- [ ] 2.1 Add both routing labels to the three runners, set `self_hosted_label` and `self_hosted_fallback_label`, and resume the self-hosted provider. Check with real jobs: a first job runs on the Mac, a job queued after a 2-minute wait runs hosted, and with both hosted providers paused a new job queues on the Mac and finishes. Rollback: pause the self-hosted provider and remove the last-resort label.
- [ ] 2.2 After one week, record jobs on the Mac and hosted, failures, the longest wait and paid minutes. Check: paid minutes are zero, no job got stuck and the operator confirms that AI work was not disturbed.

## 3. Remove what it replaces

- [ ] 3.1 If 2.2 passes, propose deleting the on-demand code and its specs in a separate change.
