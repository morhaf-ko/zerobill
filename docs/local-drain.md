# Local AI drain

A local AI or render launcher uses `zerobill drain` to close CI admission on the
Studio before it loads a model, and to wait until no CI guest is left. An
operator drains `casa` or `studio` with the same commands. Each
[host agent](host-agent.md) answers on `drain.sock` in its state directory when
its config names `launcher_public_key`.

The host opens the drain socket only after you enable guest startup and
configure the launcher key. Follow the [activation checks](#before-activation)
before using the launcher. If the host cannot confirm the drain, the launcher
does not start the workload.

## Commands

```sh
zerobill drain acquire studio|casa SOCKET KEY HOLDER [TIMEOUT]
zerobill drain resume studio|casa SOCKET KEY HOLDER
```

| Command | Effect |
| --- | --- |
| `acquire` | Closes admission for `HOLDER` and waits until no CI guest is left. Exit status 0 is the receipt, printed as `HOLDER: released`. On any other status, do not load the model. `TIMEOUT` is a duration such as `2h`; without it the command waits until `SIGINT` or `SIGTERM`. |
| `resume` | Ends the drain for `HOLDER`, waiting at most one minute. Admission reopens when no holder is left. A failure leaves the resume unconfirmed: the host may have applied it and the answer was lost. Run it again, which is safe for a holder that only this invocation used. |

The first argument names the host, `studio` or `casa`. It has no default and is
not inferred from the machine or the socket. The command signs it into the
request, and a supervisor refuses a request signed for another host. `SOCKET` is
that host's `drain.sock`, and `KEY` the absolute path of the private key that
matches its `launcher_public_key`. Neither command takes or prints a key, and
neither runs another program.

Only `resume` gives the host back. An `acquire` that fails, times out or is
interrupted can leave the drain in place.

## Launcher script

For AI and render work on the Studio, save this as `with-studio`, set
`DRAIN_SOCKET` and `DRAIN_KEY`, and run each job as
`with-studio COMMAND [ARG...]`. Only one job runs at a time on the machine:

```bash
#!/bin/bash
# with-studio COMMAND [ARG...]: run one local AI or render job with CI drained.
socket=${DRAIN_SOCKET:?} key=${DRAIN_KEY:?}
holder="local-$(date +%s)-$$" # new for every invocation

# One job at a time. Wait here, before CI is drained. The job inherits
# descriptor 9, so the lock lasts until the script and the job have exited.
lock="$HOME/.with-studio.lock"
exec 9>>"$lock" || exit
nested=
if ! lockf -s -t 0 9; then
	read -r running details <"$lock"
	if [ "$running" = "${WITH_STUDIO_HOLDER:-none}" ]; then
		nested=1 # started by the job that holds the lock
	else
		echo "with-studio: waiting for running job $running $details" >&2
		lockf -s -t 7200 9 || {
			echo "with-studio: no lock after waiting up to 2h, running job: $(head -n 1 "$lock")" >&2
			exit 75
		}
	fi
fi
if [ -z "$nested" ]; then
	echo "$holder (pid $$): ${1##*/}" >"$lock" # no arguments: they can hold secrets
	export WITH_STUDIO_HOLDER="$holder"
fi

resume() {
	zerobill drain resume studio "$socket" "$key" "$holder" >&2 ||
		echo "Resume unconfirmed. Once this job holds no memory, run resume again for holder $holder" >&2
}
trap resume EXIT # set before acquire, which can fail after closing admission
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

echo "drain holder: $holder" >&2
zerobill drain acquire studio "$socket" "$key" "$holder" 2h >&2 || exit
"$@"
```

- **A second job waits its turn.** It names the running job's PID and program,
  drains nothing while it waits and gives up with exit status 75 after two hours.
  To stop a waiting job, signal its process group. The lock frees when the script
  and its job have exited, even after `SIGKILL`. A process the job leaves behind
  keeps it: `lsof ~/.with-studio.lock` lists the holders. Only jobs started
  through `with-studio`, by the same user, take turns.
- **A job may call `with-studio` itself.** Calls that inherit
  `WITH_STUDIO_HOLDER` from the running job do not wait, not even for each other,
  so run them one after another. Through `env -i`, `sudo` or a server started
  outside the job the variable is lost, and the call waits for its own job.
- **Keep a holder for each invocation.** Resuming a name ends it for everyone who
  used that name.
- **Keep all the signal traps.** With only the `EXIT` trap, the bash 3.2 that
  macOS ships resumes CI on `SIGTERM` or `SIGHUP` while the job still runs. With
  them, bash waits for the running command first. A signal sent only to the
  script therefore acts after `acquire` or the job returns. To stop sooner, signal
  the process group, as Ctrl-C in a terminal does.
- **Keep the holder line in your logs.** `SIGKILL` or a crash of the script skips
  `resume`. CI then stays drained until you run `resume` with that holder, or the
  host reboots. The `Holders` list in the host agent's `ledger.json` names the
  drains that are left.

The script resumes as soon as `COMMAND` exits, whatever its status. `COMMAND`
must therefore hold the memory itself and stay in the foreground until the memory
is free:

- **Renders:** run the renderer's command line. `open -a` returns at once, so CI
  would resume during the render. For Blender on macOS, use
  `with-studio /Applications/Blender.app/Contents/MacOS/Blender --background project.blend -a`.
  Blender runs without a window and stays attached until the render finishes.
- **Local AI:** a client of a model server can exit while the server keeps the
  model loaded. Run the process that holds the model as `COMMAND`. If your
  runtime cannot do that, unload the model before `COMMAND` exits, and do not use
  this script where an unload can fail.
- **Background work:** do not let `COMMAND` leave a child behind.

## Planned sessions with hosted CI

Use this when you know ahead of time that the Studio is needed for AI work and CI
should run on free hosted minutes meanwhile.
[Hosted-first routing](reference.md#hosted-first-repositories) already sends the
enrolled repositories' new jobs to an eligible hosted provider, and the drain
keeps CI guests off the Studio. Neither the drain nor `with-studio` changes a
route or a pause.

In the [live trial](../openspec/changes/archive/2027-01-02-add-resource-aware-runner-routing/tasks.md#one-slot-qualification), one planned Whisper recording and one
CPU-rendered Blender frame, 10 runs each, stayed within the [5% limit](../openspec/changes/archive/2027-01-02-add-resource-aware-runner-routing/design.md#planned-and-unexpected-ai-requests),
which includes the drain wait. That limit covers planned work only. A drain requested
during a CI job waits for the whole job: 34 and 38 seconds in the two requests measured.
This sequence covers only enrolled `CI_RUNNER` values and `zerobill host` guests. Check
other routes and any other runner on the Studio yourself.

Before the session:

1. In the latest check of the applied controller, every enrolled `CI_RUNNER` has
   provider `github` or `blacksmith`, with no error or warning for it. Confirm the
   value with `gh variable get CI_RUNNER --repo OWNER/REPO`, and that the
   provider still rejects paid usage. If any of this fails, do not plan on hosted
   CI for this session.
2. No job is queued on the pool label, your `hosted_first_label` such as
   `zerobill-shared`. A queued job keeps its label, so a hosted route does not
   move it: let it run first. Run the [job check](#job-check) for each enrolled
   repository. It sees only jobs GitHub has created, and a run queued while
   `CI_RUNNER` held the pool label can still add a `needs` job on it, so let such
   runs finish too.
3. Note the existing `Holders` in the host's `ledger.json` and `paused` in the
   controller's log, so you leave them as they are.

Then hold one drain for the whole session, so CI does not start between jobs.
Set `DRAIN_SOCKET` and `DRAIN_KEY` as for the
[launcher script](#launcher-script):

```sh
session="planned-$(date +%s)"
echo "$session" # keep it: only this name ends your drain
zerobill drain acquire studio "$DRAIN_SOCKET" "$DRAIN_KEY" "$session" 2h
```

If `acquire` exits with any other status, load nothing and run `resume` with
`$session`. After exit status 0, and before you start any AI work, run the
[job check](#job-check) again. If a job is queued on the pool label or a check
does not complete, load nothing, run `resume` and start over. Then run each job
through `with-studio`.
Each call still drains under its own holder, so it waits for a new receipt from
fresh samples and inventory, although your session already holds the host.

If the Studio reboots, the session drain is gone and CI can start again. Stop AI
work. A successful `resume` proves nothing, because it also succeeds for a name
that holds nothing. Once the host agent is sampling again, check `Holders`, then
start over from "Before the session".

During the session, ZeroBill can still change a route. If no hosted provider is
eligible, new jobs queue on the pool label and wait for the drain to end, unless
another pool host takes them. GitHub cancels a job that waits 24 hours for a
self-hosted runner.

After the session, once no AI process holds memory:

1. Run `zerobill drain resume studio "$DRAIN_SOCKET" "$DRAIN_KEY" "$session"`.
2. Check that `Holders` no longer lists your name. Other holders keep CI closed
   until their owners resume them.
3. With no holder left, check that jobs waiting on the pool label start, and that
   the pauses match what you noted.

### Job check

Replace `OWNER/REPO` and run this for one repository. It prints the status and
labels of each unfinished job:

```sh
bash <<'EOF'
set -euo pipefail
repo=OWNER/REPO
for state in requested pending waiting queued in_progress; do
  runs=$(gh api --paginate "repos/$repo/actions/runs?status=$state&per_page=100" \
    --jq '.workflow_runs[].id')
  for run in $runs; do
    gh api --paginate "repos/$repo/actions/runs/$run/jobs?per_page=100" \
      --jq '.jobs[] | select(.status != "completed") | "\(.status) \(.labels | join(","))"'
  done
done
echo "check complete: $repo"
EOF
```

Without the `check complete` line, an empty list proves nothing.

### Why `pause shared` is not part of it

`zerobill pause shared` does not move jobs to hosted runners. While a hosted
provider is eligible it changes nothing, and without one it routes new jobs to
`zerobill-wait` instead of the pool. Those jobs do not run when you resume the
drain.

## What a receipt means

`acquire` succeeds when all of these hold:

- the ledger on disk records the holder,
- the supervisor has read a third distinct sample since the latest drain, or
  since it restarted, and
- a complete inventory, sampled after the latest drain and less than 15 seconds
  old, lists no guest and the ledger commits none.

It does not say how much memory is free. Check that the model fits.

The host agent samples every five seconds. While a drain waits for a host with
no guest committed or listed, it takes up to three samples early instead of
waiting for that interval, which starts again after each. A receipt needs the
same three samples and inventory either way. On macOS `top` and `iostat` each
watch for a second, so each sample takes at least two seconds, and the launcher
checks for the receipt once a second. One
[idle Studio timing](../openspec/changes/archive/2027-01-02-add-resource-aware-runner-routing/tasks.md#one-slot-qualification)
exists, which is not a workload p95. No sample is taken early while a guest
remains: the drain waits for that guest to finish and leave, and early samples
may run after it has.

The host may answer a read with a sample it
finished before the drain, and after the clock is set back that sample can be
stamped later than the drain. Timestamps therefore cannot order the two, but
counting can: the first sample read may have been finished before the drain and
the second begun before it. This needs a host that takes one sample at a time and
answers with the latest one it finished, as `internal/hostmeter` does.

Counting shows that a sample is newer than the drain, not how old it is. Ages
still come from timestamps, so a clock set back between a sample and the
supervisor reading it makes that sample look younger than it is. Releasing a
guest's charge also still compares timestamps.

The supervisor answers these requests while it waits on the host. A drain that
arrives then stops every start the ledger does not yet record. A start already
recorded goes ahead with its full charge, and the guest is withdrawn on a later
check, unless a job got to it first. `acquire` waits for both.

## What a drain costs a queued job

The supervisor starts at most three guests for one job attempt, then blocks it
until GitHub reruns the job or the operator calls `Retry`. A drain gives the
start back, so repeated drains do not block a job, in two cases:

- the guest was already listening, or
- the guest was still booting, its `Start` had returned without error, and the
  Tick that withdraws it read a fresh sample that lists it, not exited, less than
  5 minutes after it was started.

The start still counts when `Start` failed or its return was never recorded, when
the guest exited, vanished or passed the boot limit, and when that Tick had no
valid sample. It also counts when something other than a drain withdraws a
booting guest, such as pressure, a lower lease limit, a withheld repository or a
supervisor restart with no drain held. A guest that would have failed later is
indistinguishable from a healthy one, so a drain that arrives first gives its
start back. The supervisor never cancels or reruns a GitHub job.

## What happens when something goes wrong

| Situation | Result |
| --- | --- |
| A job is running | `acquire` waits. The job finishes and is never stopped or cancelled. |
| `acquire` times out or gets `SIGINT` or `SIGTERM` | Exit status 1. The drain stays until `resume`, and jobs keep running. |
| The sample is stale or invalid, the inventory is incomplete, a guest is unknown or still listed, or autostart is on | No receipt. `acquire` keeps waiting. |
| The ledger cannot be written | Error or no receipt. The running supervisor still keeps admission closed. |
| The supervisor is down or restarts | Error. A recorded drain survives the restart, so run `acquire` again or `resume`. |
| The host reboots | The supervisor drops all drains, and a waiting `acquire` fails. |
| Two launchers send at once | The command resends the request that lost the sequence number. |
| `resume` names a holder that holds nothing | It succeeds. A mistyped holder leaves the real drain in place. |

The supervisor takes at most 16 holders with names of up to 64 bytes. Each
request is signed for one host, one boot session and one sequence number, and
lives at most 35 seconds. The ledger keeps the sequence, so a restart does not
accept an old request.

## Use it from Go

`zerobill drain` calls `internal/localdrain`. A launcher inside this module can
call it directly:

```go
client := &localdrain.Client{Socket: socket, Host: "studio", Key: launcherKey}
defer func() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := client.Resume(ctx, holder); err != nil {
		log.Printf("resume unconfirmed: %v", err)
	}
}()
wait, cancel := context.WithTimeout(ctx, 2*time.Hour)
defer cancel()
if err := client.Drain(wait, holder); err != nil {
	return err // do not load the model
}
// load, use and unload the model before returning
```

A signal that ends the process skips the deferred `Resume`, so handle it with
`signal.NotifyContext` and let the function return.

## Permissions and keys

- The supervisor listens on a Unix socket only, with no TCP port.
- Create the socket's directory with mode `0700`, owned by the user who runs the
  supervisor, before `Listen`. Both ends refuse any other directory. The socket
  gets mode `0600`. macOS limits the socket path to about 100 bytes.
- Run the launcher as the same user.
- The launcher holds its own Ed25519 private key, in a PKCS#8 PEM file. The
  supervisor configuration holds only the public key, and an owner's controller
  key cannot drain. To make the pair, use OpenSSL 3 or later: the LibreSSL 3.3.6
  that macOS ships has no Ed25519.

  ```sh
  umask 077
  openssl genpkey -algorithm ed25519 -out launcher.key
  openssl pkey -in launcher.key -pubout -out launcher.pub
  ```

- Keep the key file at mode `0600`, outside the repository and outside every
  directory a guest can mount. Any process of that user can read it, so the
  signature does not separate that user's processes from each other.
- A request or reply is at most 4 KiB, and each request times out after 5
  seconds. The number of connections is not capped.

## Before activation

The tests run the `drain` commands and the launcher script above against a real
supervisor, ledger and socket over an in-memory host. They do not start a guest or
load a model. Activation needs separate approval and these steps.

Host setup

- Set `start_guests` in the host's config, as
  [the host agent](host-agent.md#before-activation) describes. Studio requires isolated Tart guests and conservative accounting.
- Create the launcher key, and name its public half in `launcher_public_key`.

Checks on the real host, each recorded as passed, failed or unrun:

- The socket and key permissions hold under the user the service runs as.
- A job inside a guest cannot reach the socket or the key.
- A drain during a real job waits for it, and the job finishes.
- Host memory has returned when the receipt arrives. Measure it before and after.
- A drain survives a supervisor restart, and a reboot drops it.
- After sleep and wake, no receipt comes from a sample taken before sleep.
- After the clock is set back, no receipt comes from a sample taken before the
  drain.
- The launcher script runs a real AI job and a real render, and resumes only after
  each has freed its memory, also when interrupted.
