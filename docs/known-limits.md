# Known limits

Entries marked **may** depend on your engine and are unconfirmed on a real one.

## Built-in limits

- One engine per Brine or agent process; a stack has one target. Changing it
  moves no data: [move the stack](moving-a-stack.md) for that.
- One run goes through its stacks one at a time, and a run interrupted by a
  restart is not resumed.
- [Groups](groups.md#order-when-a-host-starts) order only the apps Brine starts
  itself. The engine starts the others by their restart policy, in its own order.
- Going back to a Brine without groups leaves the rules they gave each stack as
  that stack's own, and limited alert destinations are told everything.
- No prune: only [unused images](containers.md#disk-usage) are removed, after a
  review. Volumes, containers and build cache are not.
- The last container of each job stays, as its log and result are read from it,
  until the job runs again or its stack is taken down, also when the job has left
  the recipe. An image pulled for a job or a snapshot command stays too: nothing
  records who pulled it.
- [Logs](containers.md#logs) can be read only of containers that exist, so a
  replaced or removed one takes its lines with it. A host with an older agent
  gives no times: its stacks' lines are in the order they arrive, and no span of
  time can be saved.
- [Shared networks](containers.md#shared-networks) are bridge networks with an
  IPv4 subnet of your choice; IPv6 addresses are the engine's. A subnet is
  checked against the host's main route table only: routes that a VPN keeps in a
  table of its own, as Tailscale does, are not seen.
- That a stack names a network as external is known from its plans and deploys.
  A recipe never planned on the host does not stop its network being removed.
- Live host figures work with up to 128 hosts on a page.
- No container stats where the engine reports none (Podman without cgroups), or on
  a Podman host with an older agent.
- [Saved registry logins](deploying.md#private-registries) are for deploys,
  updates and update checks. A pull from the **Images** page and the `dill`
  program do not use them. A Docker Hub login is not used to pull where Docker has
  registry mirrors, which would see it. On Podman it is used only for images
  written with `docker.io/`. The host asks the registry before it hands a login to
  the engine, but the engine then asks again by itself, so a registry that answers
  the two differently could still lead the login elsewhere.
- A version is judged by its number, not by when it was published. An old tag
  with a higher number is offered as newer: check the plan and release notes. An
  [update rule](deploying.md#updates-by-themselves) would take it.
- A [waiting rule](deploying.md#waiting-before-a-new-version) counts from when
  Brine first saw a version, not from its release. It checks that a tag has not
  moved just before it updates, not while it pulls.
- An update rule knows an update as bad only when the deploy fails, so give
  services a health check. A rollback does not undo what the new version did to
  data.
- [Changes from Brine](git.md#changes-from-brine) reach only the Pkl files directly
  in a stack's folder.
- Git LFS files are not fetched, and a stack's folder cannot be inside a
  [submodule](git.md#submodules).

## Stopped or killed

A container left at exit code 137 was killed. Brine tells a stop from a crash
[by what the engine knows](containers.md#stopped-crashed-or-killed), and shows it
as wrong when in doubt:

- On Docker, one that you stopped by hand, that ignored the stop and has the restart
  policy `no` or `on-failure`, says **was killed**: Docker does not say who did it.
- Podman 5 forgets at a reboot who stopped a container, so one that you stopped
  before it says **was killed** afterwards. Podman 6 remembers.
- A program that ends with an error code when it is stopped, such as 1, says
  **crashed**.

One crash is missed. A signal sent through the engine, even `docker kill -s HUP` to
reload a program, counts as a stop to the engine from then on, and it does not
start that container again. If something outside the engine later kills it, it says
**Stopped**. This holds on Docker for the policies `always` and `unless-stopped`,
and on Podman for all.

After a reboot, Podman can give code 0 for a container that ran until then and did
not come back: it says **Stopped**.

## Secret files do not work on rootless Podman

- **You see:** Plan, Deploy, Start and Restart are refused for a stack that
  grants a secret, on rootless Podman, rootless Docker and engines with
  user-namespace remapping.
- **Why:** user IDs in such a container are other ones on the host, and Dill
  writes each [secret file](secrets.md) for the ID the recipe names.
- **Do:** use a rootful engine, or a stack variable, which anyone who can inspect
  the container can read.

## An app stays down after a reboot

- **You see:** an app with a [storage marker](stack-files.md#storage-markers) that
  is down although its storage is there.
- **Why:** the engine does not try again after storage was late.
  [Brine starts the app](reliability.md), but not while Brine, or the agent on
  a paired host, does not work.
- **Do:** get Brine or the agent to work again, or start the app with `dill start`
  or the engine's own start.

On an older Podman, such as 5.4, an app with `restart = "unless-stopped"` stays down
after every reboot. Plan warns; use `"always"`
([the table](../dill/docs/recipe.md)). The catalog's apps keep `unless-stopped`:
with `"always"`, Docker would start after a reboot what you stopped.

- The [restic and rclone blocks](offsite-backups.md) need a rootful engine.

## Bringing a running app in misses some settings

- **You see:** blockers or notes on New stack: more than one copy of a service,
  a GPU that is not NVIDIA's, a network driver other than bridge, a fixed address on the app's own
  network, `container_name`.
- **Why:** Dill has no such setting, the recipe needs a subnet of its own first,
  or the old container still holds the name, which becomes a network alias here.
- **Do:** read both lists before **Create stack**; change the recipe or keep the
  app where it is. A project of more than 100 containers is refused.
- podman-compose does not record `depends_on`, so the recipe has none and the notes
  say so: add it yourself.
- Several apps at once, or part of one, need a host agent of this version or
  newer. An older one still brings in a whole app.
- Podman does not say which GPUs a container asked for, and rootless Podman none
  of its devices: add `gpus` or `devices` to the recipe yourself.

## A macvlan or ipvlan container is cut off from its own host

- **You see:** the host, and Brine or a proxy running on it, cannot reach the
  container; other machines can.
- **Why:** Linux does not pass traffic between a parent interface and its macvlan
  or ipvlan children.
- **Do:** attach a second, bridge network for what the host must reach.

## A fixed address can already be in use

- **You see:** a container that answers only sometimes.
- **Why:** nothing can tell whether another machine uses an address.
- **Do:** keep fixed addresses out of the router's DHCP pool.

## What a move with data does not cover

- Both hosts need the same engine kind and CPU architecture.
- Sockets are not copied; apps make them again. Device files stop the move.
- A file with more than about 50,000 holes, as some disk images have, cannot be
  copied.
- Volumes that only snapshot commands use, and saved snapshots, stay on the old
  host.
- A copy that is cut short starts again from the beginning of that volume. All
  data goes through Brine, so its link to both hosts sets the speed.
- The app is down for the whole copy. For large data, the
  [guide by hand](moving-a-stack.md#3-large-data-copy-most-of-it-first-optional)
  copies most of it first.
- Once the new host has begun to take over (**Unlock the new host**), a move can
  be neither cancelled nor returned until that host answers.
- After a cancelled move the app stays down until you apply its plan.
- The mark that keeps the old copy from starting does not stop `docker run` or
  `docker start`, and a volume prune can remove it. The agent's own note still
  stops deploys then, but not `dill`.
- SELinux hosts and Docker with user namespaces are untested (may).

## What the Files tab does not show

- A stack without containers shows nothing: Brine finds the data by what containers
  have mounted. Data of a stack that was taken down is still there.
- Volumes with another driver or with options, and single mounted files, cannot be
  opened.
- A file that an app writes meanwhile can arrive part old and part new. What is
  added to it is left out, and one that gets shorter fails.
- Holes in a file are sent as zeros, and hard links as separate files, so a folder
  can be larger than on disk.
- SELinux hosts are untested (may).

## Pruning deletes what Dill keeps

- **You see:** a restore says "the image of this data is no longer on the
  engine", Go back is refused, or a state marker volume vanishes (**may**).
- **Why:** Dill keeps old and snapshot images, set-aside containers and a marker
  volume on the engine.
- **Do:** never run `docker system prune -a`, `docker container prune` or
  `docker volume prune` on a Dill host. A pruned image does not return; a marker
  volume returns when the agent next opens its folder or deploys.

## Disk usage cannot see every use of an image

- **You see:** an image removed that was about to be used again.
- **Why:** engines do not say when an image was last used. A pull of the very
  same image by another tool, a `dill` run on an engine without a Brine agent,
  or a stack that was stopped before its host noted recipe images, leaves no
  trace.
- **Do:** pull it again; untick images other tools rely on.

## Docker 29 drops an image you build over
- **You see:** after a build on the host, `docker ps` shows a bare image ID, and
  **Go back to this version** says the image is not there.
- **Why:** with the containerd image store, building over a tag deletes the old
  image, even while a container runs it. The container still restarts, so
  rollback works, but Dill cannot keep the image.
- **Do:** give each build its own tag, or tag the running image before you build.
- **May:** such a build also looks pulled, so the update check asks a registry
  for it and cannot tell, where it would have said the image is local.

## A clock far ahead expires snapshots

- **You see:** stored snapshots listed as expired, with "Deletes saved data" in
  a review.
- **Do:** fix the host clock before the next deploy. Automatic deploys delete
  expired snapshots [without review](snapshots.md#deleting-expired-snapshots), at
  most ten per deploy, and it cannot be undone. The newest is never removed.

## SELinux blocks bind mounts (may)

- **You see:** "permission denied" on a bind mount with SELinux enforcing.
- **Why:** the folder's label does not let containers use it. Dill changes a label
  only when the recipe asks. This is not tested on a host with SELinux.
- **Do:** set [`relabel`](../dill/docs/recipe.md) on the mount. For a folder of the
  system it is refused: mount a folder of the app's own. Podman does not say
  which mounts of a running project have `z` or `Z`: after bringing one in, set it.

## Moving the engine socket breaks triggers and backups

- **You see:** "Backup schedule is for another target"; triggers stop matching.
- **Why:** a local target is identified by engine name and socket path.
- **Do:** start Brine with the old path, or save each schedule and trigger again.

## A full disk stops a deploy

- **You see:** "request journal unavailable; inspection required", and
  acknowledging fails too.
- **Do:** free space, check what runs on the engine, then acknowledge.

## A stack created with the clock ahead cannot be applied

- **You see:** Plan works, Apply says "the request was already sent or no longer
  exists".
- **Do:** wait until the clock passes the stack's creation time and plan again, or
  recreate the stack.

## A new engine or restored data forgets snapshots (may)

- **You see:** an empty snapshot list and no "data unknown" warnings, though the
  archive files exist.
- **Why:** records belong to the engine's ID.
- **Do:** keep the old state folder and check by hand before deploying.

## Docker live-restore can cut off the agent (may)

- **You see:** after a Docker restart the host shows **Engine unavailable**.
- **Why:** the Docker join command mounts the socket file, and the daemon makes a
  new one. Podman's command mounts the folder.
- **Do:** `docker restart brine-agent`.

## What an agent's draft cannot do

- **You see:** "Not checked" or "Not planned" on a draft.
- **Why:** a draft is evaluated without the network, so a package that is not
  downloaded yet stops it. A paired host with an older agent plans none.
- **Do:** update the host's agent. For a package, accept the draft only after
  reading it, then plan the stack: that may download.

A recipe can learn where it is evaluated and act by it, so a draft's check and plan
say what it gives now, not what it gives later. The plan before a deploy counts.

An agent can also learn a little more than it is told. Without the right to
variables' values, a check still tells how many digits a number has and whether a
variable is set, and a plan that finds no difference confirms a guess at what
runs, 20 an hour for each stack. A new stack's name that is taken is refused, which
tells that it exists. Restarting Brine starts the hour again.

A draft can take 2.5 GB of memory for a second or two on Linux ([measured](security.md#agents));
elsewhere only its 45 seconds bound it. One is evaluated at a time, so your check
can wait up to a minute for an agent's; it goes before every other that waits.
Brine's log counts an agent's reads by the hour, so a crash can lose the count of
the last one. An agent's client must be able to
send a token; one that only signs in through a browser cannot connect.
