# Failures and what to do

Partial cleanup is never success: `down`, `stop`, `rm`, `teardown` and pruning try every independent container, report each failure and exit nonzero. `down` and `teardown` change nothing if they cannot read all they would take or a container is not the stack's own, and `teardown` goes on to networks, volumes and images only once every container is gone.

| Situation | Do this |
|---|---|
| `up` failed or timed out | [Fix, then `up` again](#after-a-failed-up) |
| `up --rollback` was killed or says "rollback incomplete" | [`dill recover`](#up---rollback) |
| A command was interrupted or lost the engine | [Treat as unknown](#unknown-outcomes) |
| A job is unknown or still running | [Job outcomes](jobs.md#outcomes) |
| Restore failed; data unknown | [Restore again or accept in Brine](data.md#restore) |
| Brine refuses a stack after an unknown outcome | Inspect, then acknowledge the request in Brine |

## `up` fails before it disrupts

Before it stops, removes or creates anything, `up` resolves images per `pullPolicy`, then creates a never-started **probe** container for each service it will change, with its mounts, devices and options, and removes it. For `gpus`, and on Docker for `devices`, it starts a second one with a program that does not exist, since only a start looks for them: nothing of the image runs. It also reads [storage markers](data.md#storage-markers). A failed pull, probe or marker stops the run with no container, network or named volume changed; the error names the service and field, not its value. Pulled images remain. `plan` and `--dry-run` do not probe.

Probes are named `dill-probe-<random>`, labelled `dill.probe=<stack>`, and invisible to `plan` and `ps`. The next `up` removes leftovers.

**A probe cannot catch** what only a start can: a busy host port, a command that cannot start, host permissions or kernel limits, a volume its driver cannot create, or a service that never becomes ready. Then the old container may already be gone and that service stays down.

## After a failed `up`

Without `--rollback`, `up` removes none of the containers it started, so you can read their logs; the error names them. Services it did not reach keep their old containers, and one whose old container was being stopped at that moment is still replaced and started. A container the engine refused to start is removed, unless it holds [anonymous volumes](data.md#anonymous-volumes). Replaced containers and migrated data are not restored.

Run `up` again. `plan` compares configuration only and may show no change for an unready container; `up` still starts stopped ones, reruns a failed `completed` dependency and waits for readiness. A service that never gets ready fails until you change the recipe or pass `--force-recreate`. `afterUp` jobs that were skipped are not run later: use `dill job`.

Cancelling with Ctrl-C or SIGTERM leaves the same state: new containers stay, running or not. It can take a stop's grace period and up to two minutes more, because what is stopped by then is started first. Where services share a network, that is the owner, its consumers and what they depend on.

The error ends with "left without a running container" and the names if a service could not be started again.

## `up --rollback`

Replaced containers are stopped and renamed `NAME.dill-previous`, kept until every selected service is ready. If one fails, the timeout passes or you interrupt, the new containers are removed and the previous ones put back, with their settings and anonymous volumes. The command still fails.

- Putting the previous containers back gets the time the recipe's stop grace periods and health checks add up to: at least two minutes, and beyond that at most `--timeout`. "rollback incomplete" names the services that are back and those not confirmed back.
- **Data is not restored.** A migrated database stays migrated. Back up first.
- Refused, before any change: with `--prune`, with a shared network among replaced services, or with lifecycle jobs.
- "Ready" means a passing health check, or just running if none. Declare one.
- `plan` still shows the update as pending afterwards. The old image is not removed.

| Message or state | Fix |
|---|---|
| "rollback incomplete" | Inspect, then `dill recover --previous` |
| "the update is live, but the previous container … was not removed" | `dill recover --current` |
| Dill was killed: `plan` and `up` refuse the stack | `dill recover --previous` (old back) or `--current` (keep new, remove old) |

`up --take-over` goes back the same way: the containers Dill did not make are renamed `NAME.dill-taken-over` and put back if the new ones are not healthy. After a killed one, `--previous` puts them back and `--current` keeps them, stopped.

`dill recover` without a flag only lists, and exits 2 if there is something to choose. It refuses a stack whose update, sent by Brine, also replaced bound files: recover that one in Brine, which puts files and containers back together. `--current` refuses a service with no replacement. **Until you recover, an engine restart can start an old `restart = "always"` container.**

## Unknown outcomes

Nothing is retried automatically. Inspect before retrying.

- A failed or cancelled **create** may have reached the engine without returning an ID, so the container may exist. The Podman client also retries requests on transport errors, so one failure is not proof that no earlier create happened.
- **`stop`, `down`, `rm` killed, or ended by a second Ctrl-C:** the engine may still finish the request. Check `dill ps`; running the command again is safe.
- **`stop` or `down` lost the engine:** up to four containers were being stopped at once, so up to four can be stopped or unknown, not only one. No other stop is begun after that, and what an unknown container depends on is not touched.
- **`teardown --delete-volumes`:** an error other than a refusal means [volume data may be partly gone](data.md#delete-a-stacks-data).
- **`cp`, `exec` interrupted:** a copy may be partial, and the process in the container may still run.

What each signal does: [cancellation](capabilities.md#cancellation).

## Readiness waits

`up` and `wait` fail at once, without waiting for `--timeout`, when a container is unhealthy, crash-looping (first restart after a non-zero exit, even with retries left), or exited and will not be restarted (`no`; or `on-failure` after exit 0 or used-up retries). A crash after a service was seen ready is not caught; a health check narrows that window. Run one-shot work as a [job](jobs.md) or make dependents wait with `completed`.

`--timeout` (5m) covers waiting, not image pulls.

## Rootless Podman on AppArmor

Seen on Ubuntu with Podman 5.7: removing a container reports `rootless netns: kill network process: permission denied` after it is gone, because the `pasta` profile denies the signal. Use a distribution package with a fixed policy; do not disable AppArmor. A rollback run through Brine then restores the containers but ends unknown: inspect and acknowledge.
