# Stopping and removing stacks

These are planned, reviewed and sent like a [deploy](deploying.md).

## Start, stop, restart, down, teardown

They are offered when the target's agent lists them.

| Action | Does |
|---|---|
| **Stop**, **Start**, **Restart** | Containers only. Start and Restart send the project and write its secret files first; they are not deploys |
| **Down** | Removes the stack's containers and runs down jobs. **Keeps images, volumes, networks and files** |
| **Teardown** | Removes containers, images (also those kept for going back) and the stack's own unused networks. Keeps files, and volumes unless you ask. Skips down jobs. Needs the stack's name |

Anything something else uses is kept. If the project cannot be read or
evaluated, Stop, Down and Teardown find containers by label, without hooks or
ordering, and the review says so. Start and Restart are refused instead.

A review with nothing to change offers only **Discard**, except after a deploy
that did not succeed, where applying starts what is stopped.

One container's **Start**, **Stop** or **Restart** plans and applies for its
service in one step; anything needing review is refused. **Emergency stop** stops
the container directly in the engine.

### Deleting a stack's data

The teardown review has **Also delete this stack's data**, off by default. It
lists every volume to be deleted and every one kept, with why. **This cannot be
undone.**

- A volume is deleted only if the recipe names it, Dill made it for this stack,
  no container (running or stopped) uses it, and its labels, creation time and
  driver still match the review. A stack that is down but shares a volume is not
  detected.
- Always kept: external volumes, bind mounts, unlabelled volumes, other drivers
  or driver options, Dill's state, snapshot storage, and, while snapshots are on
  record, volumes no service mounts. On Podman, a volume whose name starts
  another volume's name is kept.
- **Snapshots stored in a service's own data volume are deleted with it.** The
  review says so.
- Nothing is forced. If a container cannot be removed, no volume is. Only an
  engine refusal means a volume was kept; after another error the result is
  **unknown** and data may be partly gone.
- Triggers, schedules, Git auto-deploy and the API cannot ask for it.

If a down or teardown fails, do not retry at once. Check the stack's
**Containers** tab and the engine, then clean up by hand if needed, without
pruning. See [after a failed up](../dill/docs/lifecycle-failures.md).

## Delete a stack

**Delete never deletes a volume.** The confirmation says what stays on the host:
volumes (named, or unknown), secret and uploaded project files, images (Teardown
removes them) and saved data. The stack's schedules and triggers are deleted
with it.

On the stack page, when Brine wrote secret files for the stack, **Also delete the
secret files Brine wrote there** removes them first. Files Dill does not manage
stay, and the stack is not deleted if the removal fails.

- **On a paired host**, it removes only Brine's record, and only when the host is
  connected, shows none of the stack's containers and no request is open.
  Otherwise use **Teardown** first. For an unreachable host see
  [move or forget](hosts.md#change-upgrade-move-remove).
- **On Brine's own host**, the page takes the stack down first and deletes it only if
  that succeeds. If the project cannot be used, containers are removed by label,
  which needs the stack's name (the stack page asks; the list refuses).
  `<data-dir>/local-agent/stacks/<stack>` and its data stay, and a new stack of
  that name finds them.
  Through the [API](api.md#delete) you say whether its containers are removed or
  kept.

The [versions of its files](source-history.md) and its variables are deleted with
the stack. Secret files otherwise stay (see
[secrets](secrets.md#removing-files)). Deploy records stay in History, but a new
stack of the same name starts without them.
