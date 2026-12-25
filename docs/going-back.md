# Going back

| You want | Use | Changes containers | Changes data | Changes stack files |
|---|---|---|---|---|
| A failing deploy to undo itself | [Rollback](#rollback) | yes | no | no |
| To finish an update that was cut off | [Recover](#recover) | yes | no | no |
| To run an earlier successful deploy again | [Go back to this version](#go-back-to-this-version) | yes | no (optional restore) | no |
| A service's saved data back | [Restore data](snapshots.md#restore) | yes | **yes, later writes are lost** | no |
| An earlier version of the files | [Source restore](source-history.md) | no | no | yes |

None of these restores a database or volume except **Restore data**, which only
covers what your snapshot command saved. None pushes to Git, or changes
variables or secret stores.

Rollback, Recover and Go back are Dill's, on Brine's own host and on paired hosts
whose agent supports them.

## Rollback

**Put the old containers back if this fails** is on by default on a deploy or
update review; changing it plans again. Replaced containers are kept until every
selected service is ready, and put back if one fails, times out or is cancelled.

- The result reads **previous containers restored**. It is not a success and the
  deployed revision does not advance. **Data is not restored.**
- If Dill cannot tell whether all containers are back, the result is **unknown**
  and blocks the stack. On rootless Podman, an AppArmor policy that stops Podman
  ending its network process causes this although the containers are back.
- **Ready** means a health check in the recipe. A health check only declared by
  the image is not waited for, so turning unhealthy later does not roll back.
- Dill refuses rollback for some projects (lifecycle jobs or a shared network,
  for example). Brine shows why and offers a review without it. If that fails,
  new containers stay as they are and services not reached keep the old ones.
  An agent of v0.32.0 or older removes the new containers instead.
- An agent without rollback support says the old containers are not put back.

### Automatic deploys

Git auto-deploy, triggers and schedules follow the stack's **Put the old
containers back if an automatic deploy fails** setting, under **Git settings**
(Git stacks) or **Automatic deploys**. Owner only. It is **on for new stacks**.

- If it is on and the host or Dill cannot roll back, **nothing is deployed**
  (`rollback_unsupported`). Update the agent or turn it off.
- A changed bound file goes back with its container: the host keeps the old
  file (content, owner, mode) before writing the new one, and replaces the
  container instead of restarting it.
- Exception: where the old file cannot be kept (missing on the host, over
  64 MiB in all, or an agent of v0.34.0 or older), the update deploys
  **without** rollback. The record says so.
- A rolled-back deploy is a failure (`rolled_back`); Git auto-deploy does not
  send that commit again.

API: `PUT /api/stacks/{name}/auto-rollback` with `{"auto_rollback":true}`.
`GET /api/stacks/{name}` shows `auto_rollback` when on.

## Recover

A killed update can leave containers set aside as `*.dill-previous`, and the
stack is refused as `update_interrupted`. Choose **Recover previous containers**
or **Recover current containers**; there is no default. Acknowledge an unknown
request first.

- The review lists each container's image, ID and creation time; empty means
  nothing to settle.
- It also lists the bound files the update had replaced. **Previous** puts the
  old files back before the old containers start, and restarts a running
  container that was not yet replaced; **current** leaves the files as they are.
- It needs no project, so it works when files are missing or broken.
- **Previous** moves the deployed revision back only if Brine's own update is the
  request just before; otherwise it is unknown.
- Brine never removes set-aside containers or their images itself.

API: `POST /api/stacks/{name}/recover` with `{"choice":"previous"}` or
`"current"`, with the role of a deploy.

## Go back to this version

On **History**, this deploys an earlier successful deploy again: the files the
host kept, run with the image IDs its containers had. Nothing is pulled. It is
reviewed like a deploy, with rollback on. The button says what it goes back to:
the commit, the images that differ from what runs, or the time.

- Restores containers and configuration, **not data**. What the newer version
  wrote stays, and the old one may not read it.
- Variables and secrets are the **current** ones; the review names variables that
  changed. Hook jobs run again.
- The workspace or Git files do not change; the stack page shows which version
  runs. Git auto-deploy would deploy the new version again on its next commit,
  so the review offers to pause it.
- Offered only when Brine has the image IDs, the host still has the files, the
  engine is the same and the agent can run recorded images. Otherwise the history
  says what is missing.
- A matching data snapshot is offered, unticked.
- The containers then run an image by its ID. Brine shows the tag it was
  deployed as, and the review shows the tag beside the ID.

### Kept images

The agent keeps replaced images under `localhost/dill-kept/`: 2 per service
(`--keep-images`, `0` keeps none). The image of each snapshot is kept under
`localhost/dill-snapshot/` until the snapshot expires or its save fails,
whatever `--keep-images` says. **Images** marks them and offers no Remove;
`DELETE /api/images/{id}` needs `kept=true`.
[Disk usage](containers.md#disk-usage) never removes them. **Do not prune a Dill host**
([known limits](known-limits.md)).

API: `POST /api/stacks/{name}/goback` with `{"request":"<request_id>"}`, with the
role of a deploy. It plans and applies, rolls back on failure where it can, and
pauses Git auto-deploy unless `"pause_auto_deploy": false`.
