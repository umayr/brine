# Lifecycle failures and compatibility

`down`, `stop`, `rm`, `teardown`, and orphan removal report resource-scoped failures and return a nonzero status instead of treating partial cleanup as success. Independent resources are attempted where possible. A failed stop is reported even if the subsequent remove succeeds; a failed remove identifies a resource that may be retained. Existing `rm` and `teardown` confirmations remain. Existing scripts that relied on a zero exit status after failure must handle the nonzero status. Starting an existing container reports start failures even when a later readiness check might have succeeded; the engines' explicit already-running response remains idempotent.

Container mutations use inspected or newly created IDs. If cancellation is observed as a readiness response arrives or after the final readiness check before deployment completes, the deployment fails rather than reporting success. A failed or cancelled create may have reached the engine without returning an ID; its outcome is unknown and the named resource may remain. Inspect before retrying. This change does not restore replaced containers or application data.

The pinned Podman client binding retries transport errors, including on create
requests. A failed request may already have reached the engine, and an automatic
retry is not proof that no earlier create occurred. Cancellation prevents a
normal HTTP transport from sending a request whose context is already cancelled,
although the binding may still invoke the transport again. Inspect unknown
outcomes; automatic retry safety for ambiguous transport failures remains open.

`down` removes no network: it names each declared managed network it keeps, and the stack's own stays too. `teardown` removes the stack's own networks by ID, only while no container, running or stopped, is attached, and never an external one. With `--delete-volumes` it also deletes the stack's volumes, without force: each only if its labels say Dill made it for this stack and, right before the removal, no container has it and its labels, creation time and driver are those reviewed. A volume the recipe does not name is kept. A stack that is down but shares a volume is not detected. Podman resolves a volume name as a prefix, so there a volume whose name begins another volume's name is kept, each removal is sent once, and the volumes are listed afterwards: if another one is gone, the outcome is unknown and names it. Only the engine's refusal (a conflict) means a volume was kept; after any other error its data may be partly gone and the outcome is unknown. External and unlabelled volumes, volumes with a driver other than `local` or with driver options, Dill's state volumes and restore markers, and volumes that may hold stored snapshots are kept. If a container of the stack could not be removed, no volume is. Each is reported as removed, kept with the reason, or unknown. Teardown resolves image IDs before deletion and reports image inspection failures or responses without an ID rather than treating the image as absent; `--force` removes only the recipe's own image tag, so other tags of a shared image stay; an image that any container uses is kept, forced or not. A forced removal untags by name and only if the name still resolves to the reviewed image ID; otherwise the image is retained. A tag that another stack shares and no container uses is removed too, and that stack's next deploy pulls it again.
These resource-scoped Go errors and human-readable diagnostics are internal, not a stable JSON protocol. Versioned machine-operation results, durable outcomes, general cross-process locking and full recovery remain separate work (#19, #42 and #43). Ordinary configured stop/removal now uses [dependent-first order](compose-import-compatibility.md#dependencies); that does not implement the entire #11 lifecycle contract. Independent cleanup does not imply a transactional deployment. Concurrent external modifications remain possible; image and volume resources have shared-engine semantics.

## `up` fails before it disrupts

Before the first stop, remove or create, `up` resolves the images of the
services it will create or recreate, per `pullPolicy`, then creates one probe
container for each without starting it. A probe has the service's mounts,
devices, image and options, joins no network, and is removed at once with its
anonymous volumes. If a pull or a probe fails, the run stops there: no
container or network has changed. A probe error names the service and the field
the engine rejected, such as `mounts[0].source`, and never its value. There is
no flag to skip probing; `plan` and `--dry-run` do not probe.

A bind with `expect`, or a volume declared with it, must also hold a storage
marker: a small file at its root with the given ID. Dill reads it from the probe
and stops before any change when it is missing, different or unreadable. So an
unmounted NAS stops the run, rather than an empty folder being used in its place.
See [storage markers](../README.md#storage-markers).

Images pulled for a failed run remain. Probes create and fill no named volume:
an existing one is mounted without copying the image's files into it, and an
anonymous volume stands in for a missing one.

Probes are named `dill-probe-<random>` and labelled `dill.probe=<stack>`, never
`dill.managed`, so `plan`, `ps` and pruning do not see them. If Dill is
interrupted, the next `up` of the stack removes what was left.

A probe cannot find what only a start can: a busy host port, a command that
cannot start, a service that never becomes ready, or, on Docker, a missing host
device. Because it creates no named volume, it also misses a volume that its
driver cannot create, which fails when `up` creates it.

## After a failed `up`

Without `--rollback`, an `up` that fails, times out or is interrupted removes
none of the containers it started, and the error names the services whose new
containers were left in place. Services it had not reached keep their old
containers. A container whose start the engine refused is removed, unless it
carries [anonymous volumes](../README.md#volumes-an-image-declares).

Run `up` again to continue. `plan` compares configuration only, so it can show
no change while a container is not ready. `up` still starts a stopped container,
runs a failed `completed` dependency again and waits until each service is
ready. One that never gets ready fails again, until you change the recipe or
pass `--force-recreate`.

`afterUp` jobs run only after every service is ready. A failed `up` names those
it did not run. The next `up` does not run them for a container it keeps; run
them with `dill job`.

## `up --rollback`

Replaced containers are renamed, not removed, and are put back if any selected
service fails, the timeout passes, or the caller cancels. A service without a
replacement (a new one) is removed as usual. The error says which services were
restored. Two failures need a person:

- **"rollback incomplete"**: a previous container could not be put back. Inspect
  the stack, then run `dill recover --previous`.
- **"the update is live, but the previous container … was not removed"**: run
  `dill recover --current`.

`dill recover` never guesses: without `--previous` or `--current` it lists what
is set aside and exits with a usage error. `--current` refuses when a service has
no replacement. Through the `host` package the same is a reviewed `Recover`
request, which needs only the stack's name and the choice.

Known limit: on rootless Podman, an AppArmor policy that keeps Podman from
ending its network process (`rootless netns: kill network process: permission
denied`, seen on Ubuntu with Podman 5.7) makes removing a container report an
error after it is gone. A rollback through the `host` package then restores the
containers but ends as unknown, because the engine reported a failed clean-up.
Inspect the stack and acknowledge the request. `resource-audit.md` in `design/`
describes the same fault outside rollback.

## Readiness waits

`up` and `wait` fail at once, without waiting for `--timeout`, when a
container is unhealthy, is crash-looping, or has exited and its restart policy
will not start it again: `no` with any exit code, or `on-failure` with exit
code 0 or a used-up retry limit. Run one-shot work as a job, or make its
dependents wait on it with the `completed` condition. A container that exits
after a readiness check has seen it running is not caught; a health check
keeps it from counting as ready before then.
`up` reads the exit of a service with a `completed` dependent instead of
waiting for readiness. If it also has a `ready` or `healthy` dependent, it
waits for readiness first and fails at once if the service exits before that.

## Job outcomes

Dill reads a job's outcome from its retained container, so a job that exited
successfully counts even if Dill was interrupted before seeing it. Nothing
reruns a job whose last attempt never reached a known exit.

A manual prerequisite needs a success for the current revision: the image ID,
command, environment, user, network, `capDrop` and `noNewPrivileges`. Policy and
ordering fields are not part of it. If the image was removed from the engine,
Dill cannot check the revision and the prerequisite refuses until
`dill job NAME` runs again.

- **Still running** (after Ctrl-C, `--timeout` or a lost connection; the job is
  left alone): wait for it to finish, or stop it with
  `docker stop NAME` or `podman stop NAME`. A stopped job has failed and can be
  run again.
- **Created, not started** (the command could not start, or Dill was interrupted
  in between) or **unknown**: check what the job may have changed, fix the cause,
  then run `dill job NAME --retry`. This removes the old container.
- **Timed out**: Dill stops the container and records a failure. If the stop
  fails, the outcome is unknown.
- **Removed by hand**, or by `down`, `rm` or `teardown`: the record is gone and
  manual prerequisites refuse until the job runs again.

A job container left by an earlier Dill version has no labels and reads as
unknown. Two Dill processes are not locked against each other; the second one
refuses while it sees the first one's container created or running. Checked
operations, including Brine remote deploys, do not run jobs yet (#42).
