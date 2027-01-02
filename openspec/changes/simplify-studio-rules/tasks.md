# Tasks

Each live step needs the operator's approval first. Nothing cancels a running job.

## 1. Prove one runner

- [ ] 1.1 Create one Tart VM (2 CPUs, 5 GiB, Docker, the recorded Softnet lists) with GitHub's ordinary runner as a service under its own label. Check: every isolation test passes before registration, and the runner returns online after a VM restart. Rollback: remove the registration and the VM.
- [ ] 1.2 Run the normal checks of one private repository on that label, including a service container and an amd64 image build. Check: the GitHub job shows the local runner's name and passes. If only the amd64 build fails, keep that repository hosted-only.
- [ ] 1.3 Run one transcription and one render three times alone and three times beside a busy runner. Check: no AI run fails and the host does not run short of memory. Record the times. The operator decides whether any slowdown matters.

## 2. Use it when the free minutes run out

- [ ] 2.1 Set `self_hosted_fallback_label` to that label, with no `self_hosted_label`. Check: a run without `--apply` proposes free hosted minutes now. Then pause both hosted providers for one job and see it finish on the local runner. Rollback: resume both providers and remove the setting.
- [ ] 2.2 After a week in which the local runner did real work, record jobs run, failures, the longest wait and paid minutes. Check: paid minutes are zero and the operator confirms that AI work was not disturbed.

## 3. Remove what it replaces

- [ ] 3.1 If 2.2 passes, stop the on-demand controller and host agent, and propose their removal in a separate change. Check: no process, guest or registration of theirs remains. Rollback before removal: start both services again.
