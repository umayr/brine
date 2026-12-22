# Connecting other hosts

A host connects to Brine with a Brine agent: the same image, started with
`brine agent`. The agent connects out to Brine, so the host needs no open port.

The agent answers reads about its host, starts, stops and restarts containers,
pulls and removes images and, with deploy access, deploys stacks with Dill. It
replaces the HTTPS targets of earlier releases: see
[old HTTPS targets](#old-https-targets).

A separate [host helper](host-helper.md), which runs scripts the host's owner
lists, can save a service's data before an update. It is optional and off by
default: the pairing command neither mounts its socket nor names it. See
[connecting Brine to the helper](host-helper.md#connecting-brine-to-the-helper).

## Turn it on

Start Brine with `--agents-enabled`. It needs sign-in, so it can't be combined
with `--no-auth`. Hosts run the published image of the same Brine version. If you
built Brine yourself, set `--agent-image` to an image the hosts can pull.

## Pair a host

In Brine, open Hosts and choose **Add host** to get one command. Run it in a root shell on the host. Putting
`sudo` in front isn't enough for Podman, whose command has two parts. For
rootless Podman, run it as the user instead (see below).

- The command works once, for 15 minutes, until Brine restarts.
- It contains a secret, so don't share or save it. If you put `sudo` in front,
  other users on that host can see it while the command starts.
- It sets what the host allows: **read-only** or **deploy**. The host keeps that
  setting and enforces it; Brine can't raise it. Deploy access is close to root
  on that host.
- To change the name or access, open the host and choose **Edit**. Its command
  first removes the running `brine-agent` container, then starts the new one; the
  host keeps its key and identity (for an engine change, see rootless Podman
  below). **Add host** never removes a container, so a
  host that is paired with another Brine is not taken over. If Brine refuses the
  new command, the host keeps its old pairing.

On Podman, the command needs Podman's API socket running
(`systemctl enable --now podman.socket`).

For rootless Podman, choose **Podman, rootless**:

- Run the command as the user whose Podman runs the stacks, in that user's own
  login shell, without `sudo`. The shell fills in the user's id and home: the
  agent reaches the user's socket at `/run/user/<uid>/podman/podman.sock` and
  keeps its folder at `~/brine-agent` (`--state-dir`), mounted at the same path.
- The user's socket must be running (`systemctl --user enable --now
  podman.socket`). To keep the agent running after the user logs out and start
  it again after a reboot, enable lingering (`loginctl enable-linger <user>`)
  and `systemctl --user enable podman-restart.service`.
- Rootless Podman cannot deliver secret files: Dill reports it, and Brine
  refuses a deploy to this host for a stack that has managed secret files.
  Deploy, variables and Git sources work as on rootful Podman.
- The host's page shows the engine as `Podman <version>, rootless`, and **Edit**
  pairs it again the same way.
- Changing a host's engine in **Edit** (for example from Podman to rootless
  Podman) leaves the running agent in place: the new command cannot remove it,
  and a rootless user cannot remove root's container. The dialog shows the
  command to run first: `sudo podman stop -t 200 brine-agent && sudo podman rm
  brine-agent` for rootful Podman, the same without `sudo` as the user for
  rootless Podman, or `sudo docker stop -t 200 brine-agent && sudo docker rm
  brine-agent` for Docker.
- Rootful and rootless agents keep their key in different folders, so changing
  between them pairs a new host with the same name. Change the target of its
  stacks to the new host, then revoke the old one.
- Rootless Docker is not offered. An agent on rootless Docker that you started
  yourself shows as `Docker <version>, rootless`, and **Edit** offers Docker.

Keep `/var/lib/brine-agent` (`~/brine-agent` on rootless Podman) on the host:
it holds the agent's key. To upgrade
the agent, replace its container with a newer image and the same folders; it
needs no new command.

Brine refuses an agent from a release older than the oldest it works with
(v0.15.0 now). **Agents from v0.14.x and earlier are refused and must be upgraded**: they lack the bound-file shipping and the broker-removal field, so a deploy through one would differ without saying so. Raise `hosts.MinAgentVersion` when a change breaks older agents; adding an optional field does not. A refused agent retries with the agent's usual backoff, growing to a minute between tries. The host shows
**Refused** with the reason, naming the agent's version, Brine's version and
what to do ("upgrade the agent"), and Brine uses nothing on it until the agent
is replaced; the pairing is kept. An agent whose version is not a release, such
as a development build, is not checked.

Agents from v0.15.0 on are accepted even when older than Brine, but may not know
newer recipe settings, such as `snapshot`. When such an agent refuses a recipe,
the page and the API also say to upgrade it, naming both versions.

## What the agent reads

- It talks to the engine through its socket: `brine agent --engine docker` (the
  default) or `--engine podman`, with `--engine-socket` for another path.
- Environment values never leave the host, only their names. Container logs are
  sent as they are.
- Start and restart of a container that Dill manages go through Dill for its one
  service when its stack deploys to that host (see
  [Deploy a stack to a host](#deploy-a-stack-to-a-host)). Otherwise they are
  refused, and only an emergency stop reaches the engine. Stop is allowed for
  containers Dill does not manage.
- Stop and restart are refused for the agent's own container, which would cut
  the host off. Do that on the host.
- Brine never removes containers by removing an image: on Podman, forced removal
  of an image that any container uses is refused.
- If `/proc` and the engine disagree about the host's memory, as they can inside
  LXC, CPU, memory and load are left out. Disk figures stay.
- Host CPU, memory and load come from the host's `/proc`, read only while a
  chart is open. The disk figures are for the filesystem holding the agent
  container, which is where the engine keeps its images and volumes.
- A reading that isn't available is left out, never shown as zero. A Podman
  engine that runs containers without cgroups reports no container stats.
- Podman's Docker-compatible API calls its default `podman` network `bridge`.

## What the agent deploys

An agent with deploy access opens Dill's `host` package for its engine and
offers deploying. It keeps trying while the engine doesn't answer, and stays
connected meanwhile, so Brine shows the host as read-only until it works. A
read-only agent never opens it, so it leaves no marker that would make a `dill`
run by hand on the host use the agent's folder. An agent whose access changes
from deploy to read-only keeps it open, and its marker, until it restarts; it
still refuses every deploy call.

From Dill v0.26.0, a `dill` run by hand where that marker exists takes the
agent's stack lock and waits while the agent deploys the same stack. **Run it on
the engine's host as the user who owns the agent's `--deploy-dir`**, usually
root. Otherwise it refuses and says why: for example as a non-root user in the
`docker` group, from a Mac pointed at an engine in a VM, or when the engine has
markers for several folders. A marker left by an agent that no longer runs can
be removed with `docker volume rm <name>` (the volume is labelled
`dill.state-marker`); it comes back when an agent opens the engine again. An
older `dill` ignores the marker and does not wait.

- `--deploy-dir` (default: `deploy` inside `--state-dir`) holds Dill's state,
  secret files, Pkl's cache and the uploaded projects. **Mount it at the same
  path inside the agent's container and on the host**, so a relative bind mount in
  a project means the same thing to the engine. `--pkl` names the Pkl program
  (the image has one).
- **Relative bind mounts on paired hosts.** A relative bind source such as
  `./nginx.conf` or `./data` resolves against a folder of the stack's own,
  `<deploy-dir>/stacks/<stack>/` (private to the agent's user, inside the
  deploy directory's mount, so there is nothing more to mount). On each deploy
  Dill puts the project's files that a service binds there, before it changes any
  container: a file or a folder of files is copied; a source that is not in the
  project, or an empty folder, is a folder for data, created (mode 0755, owned by
  the agent's user) if missing and never filled or removed. Absolute paths and
  named volumes are left alone. A file is replaced only when it is missing, equal
  or still as the last deploy wrote it; the services that bind a replaced file
  are restarted, and the review lists the files, folders and restarts. A file
  on the host that differs and that the deploy did not write, or was edited
  since, refuses the deploy with `bind_conflict` and changes nothing: the
  message names the paths, relative to the stack's folder; move or delete them.
  A stack that an older agent deployed has its binds in an old upload's folder:
  its first deploy is refused with `data_left_behind` (an agent before Dill
  v0.29.0 says `invalid_config`) naming both paths if data is there; move the data
  into the stack's folder first. A recipe whose secret configuration or source is
  unavailable is refused with `secret_unavailable`, with a fixed message. Needs Dill v0.28.0 or later (v0.28.1 for the checks on a bind that moves, v0.29.0 for the `data_left_behind` and `secret_unavailable` codes, which Brine bundles). Brine uploads every
  file as mode 0644, so a shipped file is 0644 (never writable by group or
  others) and a bound script loses its executable bit, as it did before: run it
  through its interpreter, or keep it outside the project.
- <a id="storage-markers"></a>**Storage that must be mounted.** An unmounted NAS
  leaves an empty folder, and a service would start on it. To prevent that, write
  a marker file once, on the storage itself, readable by all (0644):

  ```sh
  printf nas-photos > /mnt/nas/photos/.dill-storage
  ```

  and expect it on the bind, which needs an absolute source, or on the
  declaration of a volume:

  ```pkl
  new BindMount {
    source = "/mnt/nas/photos"; target = "/data"
    expect = new StorageMarker { id = "nas-photos" }
  }
  ```

  The review says **checked when deploying**. If the marker is missing, different
  or unreadable, the deploy is declined with `check_failed` and lists it: nothing
  was changed, though images may have been pulled. Git auto-deploy does not send
  that commit again; fix the mount, then deploy from the stack's page.
  What it does not check:
  - a container that is only started or restarted, or storage that goes away while
    one runs;
  - which device it is: a copy of the storage has the same marker.

  A restore that empties the folder deletes the marker, so leave it out of what
  your command deletes. For a database that wants an empty folder, mount the
  folder above it and use a subfolder. Needs `dill@0.32.0` or
  later on the recipe's first line.
- **A file a stack binds.** A workspace stack keeps plain files beside its
  Pkl files, text or not (upload a certificate or a keystore from Add file, or put the bytes with `PUT` and `application/octet-stream`; the editor shows a file that is not text by its size, with Download, Replace and Delete, and `GET ...?raw=1` downloads the bytes; the same 128 files and 4 MiB in all apply to bytes; bound files ship as 0644 in 0755 folders under a 0700 stack root, so keys and keystores belong in managed secret files, not bound files; a Git stack's tracked files are shown and downloaded, never replaced here): add `nginx.conf`, or `conf/nginx.conf`, in the editor (plain names;
  folders up to 8 levels and 255 bytes in all, made when the file is saved and
  left in place when the file is deleted; no `..`, no absolute path, no
  `meta.json` at the top level in any case, no name starting with a dot) and a
  recipe that binds `./nginx.conf` or `./conf/nginx.conf` ships it, here and on a paired host. The stack's
  metadata records the files its editor made, and only those are source: they
  are listed, sent, retained in the source history and restored. A file a
  container wrote into the folder, such as `./acme.json` from a relative bind,
  or `./conf/cache.db` beside the stack's `conf/nginx.conf`, is none of that: capture leaves it out, the editor neither reads, overwrites
  nor deletes it (creating a file of that name is refused, naming it), and a
  Restore, which replaces the folder, refuses while one is there. A name that is
  a folder, or that differs only in case from a file or folder already there at
  any level, or a path through a link or a file, is refused too. Below the top
  level a Pkl file is found, not written by the editor. The files count toward
  the same limits as the source history, 128 files and 4 MiB, bytes as well as
  text (see above). The entrypoint
  is still a `.pkl` file, Validate and Format apply to Pkl (and `PklProject`)
  only, and a Git stack's editor still writes Pkl only (its other files come
  from Git). When a plan would make an empty folder named like a file
  (`nginx.conf`) because no such file is in the project, the review says so
  before anything is applied. **Rolling back:** a Brine older than this change
  refuses a stack whose metadata records such files (it does not know the
  field), so the stack cannot be opened, captured or restored until it is
  removed from the record.
- A project is uploaded as a snapshot, unpacked into a folder only root can
  read. Links in it must be relative and stay inside it. Snapshots can hold
  credentials. After a deploy that succeeded, Brine removes the copies that no
  record it keeps uses, never the last deploy's or a running request's; one that
  cannot be removed is tried again after the next deploy.
- Planning needs deploy access, because Pkl can read files and the network on the
  host. Closing a deploy's connection never stops it: cancel it, or read its
  status by its request ID.
- On SIGTERM the agent stops taking uploads, plans and deploys, cancels the
  deploys that are running, so that Dill sees the step in flight through and
  starts no new one, and waits for them for up to `--shutdown-wait` (3 minutes by
  default) before it exits. It keeps answering status, cancel, snapshot and
  describe calls meanwhile, so Brine can read how they ended. A deploy still
  running at the bound is left as Dill records it, which is unknown. A second
  signal exits at once. **The engine's stop timeout must be longer than
  `--shutdown-wait`**: Docker sends SIGKILL after 10 seconds unless told
  otherwise. The command Brine gives you sets `--stop-timeout 200`, and editing a
  host stops the old agent with the same timeout before removing it. If you
  start the agent another way, set it yourself (`stop_grace_period: 200s` in
  Compose, `TimeoutStopSec=` under systemd).
- Dill's refusals and outcomes reach Brine unchanged. An unknown outcome is not a
  failure, and the stack stays blocked until someone has inspected the host and
  acknowledged it.

## Old HTTPS targets

Brine v0.15.0 was the last release that paired hosts over HTTPS. This release
does not load HTTPS targets or send them anything; pair each host with the
agent instead.

- **Stop Brine v0.15.0 before starting this release.** This release holds a lock
  on the data folder (`brine.lock`) and a second one refuses to start, but
  v0.15.0 takes no lock, so neither release can tell the other is running.
- **Brine does not start while an HTTPS request has no verified outcome.** It
  names each one (stack, target, request ID and kind: a manual request, a Git
  deploy or a source sync) and says to resolve it with Brine v0.15.0 first. A
  record of those requests (`manual-deployments.json` in the data directory) that
  cannot be read stops it too: it is never taken for none.
- Otherwise the old targets are listed once in the log and under **Old HTTPS
  targets** on Hosts, marked **Not used** with "Re-pair with the new agent". The
  list is read from `targets.json` in `--remote-registry-dir`, for each target's
  ID and whether it was an HTTPS target; nothing else in it is read or kept, the
  pairing credentials included. Hosts also lists targets that only a stack, a
  trigger or a recorded request names. Hosts shows the section even when
  `--agents-enabled` is off.
- If the list cannot be read, Hosts and the log say "Brine could not read the old
  HTTPS targets list" and Brine starts anyway.
- A trigger bound to an old target is shown disabled with that reason, and
  refused (`target_retired`) if it is called. Only deleting it is offered.
- A stack bound to one says "Bound to an old HTTPS target that Brine no longer
  uses" on its page. The owner can release the binding there, after typing the
  stack's name: the stack becomes an ordinary stack on this machine, and can then
  be given a paired host from its **Target** the usual way. Releasing deploys
  nothing and sends nothing. The binding is kept with the stack as it was, and
  Activity still lists its last Git auto-deploy attempt, marked released. A
  binding whose Git deploy or source sync request has no verified outcome is not
  released (Brine does not start with one). The stack's containers on the old
  target are left as they are; from then on it deploys to this machine unless
  you give it a paired host.
- **Rolling back after a release:** Brine v0.15.0 does not know the kept
  binding (`retired_remote_git` in the stack's metadata). It shows the stack as
  an ordinary stack on its own machine, with no binding, and the first change it
  saves to that stack drops the kept binding, and with it the Activity row.
- Their files stay on disk as they were, and backups still include the
  registry directory. Brine never changes or removes them.
- **The restart metadata archive** (`--restart-metadata-dir`, with its key in
  `--restart-metadata-key-file`) is also left on disk untouched. It may hold
  credentials: keep it private. Brine no longer reads it and its backups no
  longer include it or name its key. Brine v0.15.0 can still read it. When you
  no longer need it, delete the directory together with its key.
- `--remote-enabled`, `--remote-deploy-credentials`, `--remote-timeout` and the
  `--restart-metadata-*` settings are ignored, with a line in the log.
  `--init-remote-registry` and `--remote-deploy-binding` fail, as they no longer
  do anything.

## Brine's own host

Brine also runs an agent for its own engine, inside its own process, with
deploy access. It needs no pairing: running Brine is the host's approval. It is
not listed under Hosts. Local stacks deploy through it: a local stack's
**Plan**, **Start**, **Stop**, **Restart**, **Down** and **Teardown** are
reviewed and sent as a host stack's are, to the target **this machine**.
Variables and secret files are the stack's local ones. At every start Brine
looks for local stacks the agent refuses or handles differently from the `dill`
program, and lists each with its fix on the stack list, the stack's page and in
the log; see [what Brine's own agent refuses](#what-brines-own-agent-refuses).
The rest moves with them:

- When Brine stops (SIGTERM), it first stops taking deploys and lets the ones
  its own agent is running finish, for up to 150 seconds, logging which stacks
  it waits for. Pages, the API and webhooks keep answering meanwhile, so a
  deploy can be followed to its end. A deploy still running then is cancelled,
  and the step Dill is in has until 190 seconds after the stop began to end, so
  that it can be recorded as cancelled; one still running then may be recorded
  as unknown. Webhook requests and Git auto-deploys wait for their deploy within
  the same deadline and record its outcome. HTTP shutdown takes up to 10 seconds
  more, so Brine exits on its own within 200: give the container that stop
  timeout, as the commands in the README do (`--stop-timeout 200`, or
  `stop_grace_period: 200s` in Compose).
- A managed container's own **Start**, **Stop** and **Restart** plan and apply
  for its one service in a single call, as the API does. Dill finds the service
  through the project, so the project is always sent and nothing runs by
  labels; what a person would have to review first is refused and nothing is
  sent. **Emergency stop** still goes to the engine directly. The API's
  `POST /api/containers/{id}/start` and `/restart` with `?host=<id>` do the same
  for that one service; `/stop` of a managed container stays emergency-only.
- The **Containers** tab lists what the agent reports for the stack. An agent
  that cannot be reached leaves the tab unavailable, never empty.
- **Delete** of a stack on a paired host removes only Brine's record of it. It
  runs nothing on the host: no down and no teardown, and its volumes, files and
  secrets stay there. Brine deletes the record only when the host is connected,
  a fresh read of its containers shows none that belong to the stack (by the
  agent's stack and the `dill.stack` label, never by a container's name), and no
  request the stack sent is unresolved. Otherwise the answer is a refusal that
  says what is unknown or what remains, and nothing is deleted. Containers that
  remain are removed with **Teardown**, which goes through the host's own review.
- **Delete** with its containers takes the stack down through the agent first,
  and deletes it only after a successful down; a refusal, failure or unknown
  outcome leaves the stack in place. Down removes what Dill's down removes and
  keeps volumes. When the project cannot be used, the down runs by
  the stack's labels only if the request carries the stack's exact name, which
  the stack page's Delete asks for; the answer then says "stopped by labels,
  recipe unreadable". The stack list's Delete asks for no name, so it is refused
  in that case, and nothing automated ever runs by labels.

History, Activity, Attention and the deployed revision read the agent's deploy
records. The retired local attempt history is no longer read, so attempts it
recorded before this release are not shown; `--local-attempt-history-dir` is
ignored and will be removed. A local stack's containers are Brine's own whoever
started them: they need no take-over review, and the API's up
and down keep working without one. Only existing volumes of the stack's name, or
named under it, are asked about (see [Deploy a stack to a host](#deploy-a-stack-to-a-host)). A stack whose containers carry Dill's
secret-broker or secret-enabled labels is still refused. So, before a deploy,
start, restart or teardown, is one with a retired strict-secret record or
containers whose secret history is unknown, as the retired `dill` gate
refused it; stop and down are not. Then the agent opens
Dill's `host` package:

- Dill's state, Pkl's cache and the uploaded projects are kept in
  `local-agent` inside `--data-dir`, which Brine's
  [snapshots](control-plane-recovery.md) therefore include. Secret files are
  those of local operations, in `--secrets-dir`, so both mount the same files.
  As for local stacks today, mount the data directory at the same path inside
  Brine's container and on the host.
- Opening leaves a marker on the engine, a labelled empty volume that names
  Dill's state folder **as Brine sees it**. A `dill` run by hand against that
  engine then uses that folder and its lock, and waits while Brine deploys the
  same stack. When Brine runs in a container, run it there:
  `docker exec <brine> dill --engine docker --engine-socket <socket> …` uses
  the bundled `dill` as the folder's owner. Give it the engine and the
  `--engine-socket` Brine was started with: Brine's container sets no
  `DOCKER_HOST` or `CONTAINER_HOST`, so without them `dill` guesses, and on
  Podman it guesses the rootless socket (`/run/user/0/podman/podman.sock` as
  root) rather than the one Brine uses. On
  the host it works only when the data directory is mounted at the same path and
  the same user owns the folder; otherwise it refuses and says why. The marker
  stays after Brine is removed, until someone removes it with
  `docker volume rm` (the volume is labelled `dill.state-marker`).
- A relative bind source such as `./data` resolves in
  `<data-dir>/local-agent/stacks/<stack>`, as it does on a paired host, not in
  the stack's own files or the uploaded copy. Each Up puts the project's bound
  files there before it changes a container, so an edited config is shipped,
  its plan lists the update and its service restarts. A source that is not in
  the project is a folder for data, made empty, and what a container writes
  there stays out of the workspace and the Git checkout. Shipped files are mode
  0644, so a bound script loses its executable bit, as on a paired host. The
  folder must be at the same path for the engine as for Brine, as the data
  directory must be. Brine's own backup leaves `local-agent/stacks` out: what a
  container keeps there is the container's, and is neither captured nor
  restored. Deleting a stack never removes its folder there; the delete
  confirmation names it, and a stack created again under the same name finds
  the data.
- **Upgrading a stack that keeps data in its own folder.** A stack deployed
  before this change has bind mounts into its workspace or Git folder. Its
  first plan is refused with "the bind mount of service … would move from … to
  …", naming both paths and, when the new folder is filled from the project, the
  first entry in the old one that the project does not hold the same way, and
  nothing is changed. The startup inventory names each such container and gives
  the command: `mkdir -p` of the new place, then `mv` for data, or `cp -a` for a
  Git folder, which also holds tracked files. If the destination exists and is
  empty, remove it first. The commands assume the stack's containers are
  stopped first; a running container may write between the copy and the deploy. A workspace file the stack
  keeps, and a file Git tracks, are the project's own and need no move. If Dill
  refuses because a project file the container rewrote (`acme.json`) differs from
  the project's copy, copy the container's version into the editor or the
  repository, or delete it, and plan again. A stack
  with no data in its folder is unaffected. **Backups:** a workspace stack's data
  folder was in Brine's own backups when it lived in the stack's folder; once it
  is moved to `local-agent/stacks` it is not, so back it up as you back up any
  container's data.
- Deploying works only through a local Unix engine socket. With another engine
  address, the agent only reads, and Brine logs why.
- On SIGTERM Brine waits up to 150 seconds for its agent's running deploys,
  then until 190 seconds for those it cancelled (see above), so **the engine's stop timeout must be longer**: Docker
  sends SIGKILL after 10 seconds and systemd after 90 unless told otherwise. Use
  `docker run --stop-timeout 200`, `stop_grace_period: 200s` in Compose, or
  `TimeoutStopSec=200s` (which `packaging/brine.service` sets). A deploy still
  running when Brine is killed is left as Dill records it, which is unknown.
- Hosts show the version of Dill, which is that of the agent's Brine from
  v0.32.0 on. The image also has the `dill` program of that version, which is
  there for a `dill` run by hand and still takes a stack down when it is migrated off, or removed from, the
  retired secret broker.

Brine refuses to use a paired host whose agent runs on the engine Brine itself
uses. The engine would get two markers naming different folders, so every
`dill` run by hand there would be refused, and the two agents would lock it
separately. The host stays listed as **Refused** with the reason, so you can
revoke it; it is checked again on every connection.

- Docker engines are compared by their daemon ID.
- A Podman engine's ID comes from its storage path and user, which hosts set up
  alike share. When the IDs match, Brine asks the joining agent for Brine's own
  container; found means the same engine. When Brine does not run in a
  container, it compares host names instead. Until Brine can tell, the host is
  connected but not used.
- If Brine's own agent did not start, Brine logs why, stacks on this machine
  cannot deploy, and paired hosts are not compared. Nothing falls back to the
  `dill` program.

## Deploy a stack to a host

Open the stack, then **Details → Target**, and choose the host. The stack's
page then checks `config.engine` against the host's engine. Until they match,
Brine refuses Plan, and webhooks and schedules refuse with `engine_mismatch`.
A host that has not reported its engine since Brine started is not checked. A stack has a
**Source** (Workspace or Git) and, separately, a **Target** (this machine or a
host). Brine moves nothing when you change it, and refuses to change it while
the stack has containers on its current target, or while an earlier request is
unresolved. Git auto-deploy, when it is on, follows the stack to its new target. The host must have deploy access.

- **Plan** uploads the project (the workspace's files, or the files Git
  tracks in the Git folder plus `.pkl` files written in Brine's editor and not
  yet pushed) and asks the host's Dill for a plan. Anything else in the Git
  folder, such as data a container keeps there through a relative bind mount, is
  never read or sent, so a folder only the container can read does not break a
  plan, and a Git folder with no tracked files is refused. The review names the host
  and engine, lists what will change, and nothing has changed yet. Brine reads
  the Git folder through a root that cannot leave it and refuses a folder that
  goes through a link. A link inside the project is sent as a link, and the
  agent refuses one that leaves the project; Brine never reads through it.
  Each wait in a Plan has a limit, and a Plan that reaches one says which and
  stores no review, so there is nothing to apply: two minutes for the host (or
  the local engine) to answer, such as when an engine is frozen ("The host
  didn't answer in time"); ten minutes for the project's upload ("The upload to
  the host didn't finish in time"); and two minutes for another request on the
  stack to finish. Each ends with "Nothing was planned; try again."
- **Apply** sends the reviewed request once. Brine saves the request, with the
  plan and a digest of the variables but no value, before it sends it, and never
  sends it again. Output is live. If the page loses its connection, the request
  keeps running on the host and the page reads Dill's own record of it.
  **Cancel** asks Dill to cancel; it may still be running, and the page keeps
  reading its record. Variable values are read again at Apply: if they changed
  since the review, nothing is sent and you review again.
- **Unknown** means Dill cannot tell what happened on the engine. The stack is
  blocked until someone inspects the host and chooses **I inspected the host**;
  the outcome stays unknown. A request that was sent and that the host has no
  record of can be fenced (**It never arrived**), so the host refuses it forever.
- A stack that is already on the host but was not deployed by Brine is named in
  the review, with what will change, and needs a confirmation. Stacks whose
  containers use Dill's secret broker are not taken over.
- Managed secret files for the stack are written to the host before Plan and
  again before Apply, as they are locally, because Dill reads them while it
  plans. A stack that uses secrets must name itself in its source (`name`
  equal to the stack name), as Brine's own stacks do. Values go only to the
  host; a file that is there but was not written by Dill is refused by name, and
  a write refused because the stack is busy is retried briefly. A plan the host
  refuses because of a file names each file and why, such as
  `api-token (owner_mismatch)`. The stack's **Secrets** panel shows each file's
  status as the host reports it, or unknown when the host is not connected,
  is read-only or does not answer.
- On the review page, only the owner, in a browser session, can plan, apply,
  cancel, acknowledge or change the target. Members and API tokens cannot. The
  API routes below have their own roles.
- **Start**, **Stop**, **Restart**, **Down** and **Teardown** are offered on a
  host stack when the host's agent lists them (it reports the actions Dill gives
  it; an older Dill lists none and deploys only). Each is planned on the host and reviewed like a deploy before
  anything is sent, with the same rules: the request is saved before it is sent
  and never sent again, one unresolved request blocks the stack, and only the
  owner in a browser session can do it. They use the stack's project when it can
  be read and the host can evaluate it. When it cannot, the host finds the
  stack's containers by their labels, without hooks or dependency order, and the
  review says so before you confirm. A stop or down needs no take-over
  confirmation: the review lists exactly the containers it acts on. Down keeps
  volumes and images, and the host never removes the stack's network, because
  the engine cannot guarantee identity-safe removal. The review marks the
  network **kept** before you confirm, and the record shows it as kept on
  purpose, not as a failure. A review with nothing to change (no change, no
  hook and nothing to take over) offers no apply, only Discard. The exception is
  a deploy or update after a deploy that did not succeed: applying it starts
  what is stopped and waits until every service is ready.
- **Deleting a stack** keeps its deploy records, and History still lists them
  for a later stack of the same name. That new stack gets nothing from them: it
  asks for take-over as any stack Brine has not deployed, and a review saved
  for the deleted one cannot be applied.
- **Existing volumes.** Deleting or tearing down a stack keeps its named
  volumes, and other tools leave theirs. When a stack Brine has not deployed
  finds volumes that Dill's labels mark as this stack name's, or volumes Dill
  did not make that are named `<stack>_<volume>`, the first deploy, update or
  job asks for take-over and names them: the new stack uses them, with their
  data, where its project names them. The review says which come from an
  earlier stack, and for the others the Compose project that made them, or "not
  made by Dill" (also where the host's agent is too old to say). Because it goes
  by name, it can ask about a volume the project turns out not to use. Remove or
  rename the volumes on the host first to start empty. Volumes the project
  declares as external do not ask, and neither do those this stack's own
  containers already mount. When the volumes cannot be read, or the host's agent
  is too old to report their owners, the review says so and asks too. A stack
  Brine has deployed and not deleted since is not asked again, after a Teardown
  or an upgrade either; a deploy the host declined does not count. Webhooks,
  schedules, Git auto-deploy and the API refuse instead.

  On this machine the same question is asked, in fewer cases, because stacks
  here may come from an older Brine or the `dill` program, which left no deploy
  record of Brine's agent. A stack is **not** asked when it has a container
  (running or not), when the agent has deployed it successfully, or when the
  agent ever sent a request for it while it had containers, such as a Teardown.
  A stack with only volumes and none of those is asked, so one an older Brine
  deployed and tore down is asked once. Deleting the stack forgets all of it.
- **Start**, **Restart** and **Teardown** always send the project, as a deploy
  does, so they have no labels fallback: when the files cannot be read or the
  host cannot evaluate them, they are refused and nothing is sent. They are held
  back by an engine mismatch and refused for a broker stack, as a deploy is.
- **Start** and **Restart** write the stack's secret files first and take the
  timeout, but do not count as a deploy: the grants a later remote start or
  restart reuses still come from the last successful deploy. Like stop, they run
  unattended (API and webhooks) on a stack Brine did not deploy: they act only
  on containers that exist and do not change the stack's definition, though the
  secret files are written under the stack's name first.
- **Teardown** removes the stack's containers and images; Dill keeps existing
  networks and named volumes and reports an error if it cannot remove a
  resource. Its review asks for the stack's exact name, and Brine checks that
  name on the server before anything is sent, whatever sent the request; a wrong
  name leaves the review as it was. After a successful teardown the stack shows
  as not deployed, as after a down.
- Remove is not offered, and nothing is ever run on this machine instead.
- **Run job** runs one of the stack's jobs, on this machine or a paired host,
  when the host lists the job action. It is planned, reviewed and applied like
  the requests above. The review lists the job and the jobs Dill runs before it
  (`afterJobs`), and names manual jobs that must already have succeeded and are
  not run. The result shows Dill's state for each job. A job that succeeded has
  finished; an exit that is not known stays **unknown** and blocks the stack
  until someone inspects the host and acknowledges it. It is sent without
  services, timeout, pull or recreate options: a job has its own settings.
  From Dill v0.30.0 a job may declare `mounts` and `secrets` as a service does,
  and a job's relative binds are shipped with the project like a service's.
- **Job names.** Dill lists no jobs, so Brine offers the names it has seen in the
  stack's plans and job runs, and a field for any other name. Because the list is
  never complete, the action is shown for every stack whose host runs jobs.
- **Retrying a job.** When the last attempt has no known exit, Dill refuses to
  start the job again. Only then does the page offer **Plan a retry**, and its
  review warns that the job may already have run. Brine never sets the retry
  itself. If the refusal names a job that runs before the one you asked for, run
  that job first.
- A job run is in the stack's History and on Activity under its name. It is not
  a deploy: it does not change the deployed revision, the drift baseline or
  whether the stack is stopped, and does not clear a failed deploy from
  Attention. On a paired host that already has containers of a stack Brine never
  deployed there, a job asks for the same take-over confirmation as a first
  deploy: the page shows the checkbox, and the API refuses the job until you
  [confirm it](#confirm-a-take-over-over-the-api).
- **API for jobs.** `POST /api/stacks/{name}/job` with `{"job":"name"}`, and
  `"retry_job": true` to retry, needs the same role as `/up`. The response has a
  `[brine] job <name>: <state>` line per job. A retry that is needed is refused
  as `job_retry_required`, and a name the stack does not have as `unknown_job`.
- **API.** `POST /api/stacks/{name}/up`, `/start`, `/stop`, `/restart`, `/down`
  and `/teardown` work on a host stack as they do on a local one, as one call
  that plans and applies on the host and
  waits for its answer. The same checks apply as for a webhook: a request left
  unresolved, a stack another run is driving, a stack Brine did not deploy (for
  up, and for down and teardown since they remove whatever carries the stack's
  name; stop, start and restart are allowed), a stop by labels without the project, a missing action, an
  unreadable source or secret and a host that is not connected are each refused
  with a fixed reason, and nothing is sent. The response ends with `[brine:done]`,
  `[brine:error]` or, when the host's answer is not final, `[brine:unknown]`. The
  roles and grants are the local ones for each action. Teardown needs
  `{"confirm":"exact-stack-name"}`, as locally, and the name is checked again
  before the host is asked. A plan tag is refused, since it cannot be checked on
  a host.
- `GET /api/stacks/{name}/plan` on a host stack returns the host's own plan as
  `{"target":"host","host":…,"action":"up","plan":{…}}`, with the host's resource
  verbs and raw field changes rather than Dill's local service-shaped plan. It
  saves nothing, so a review a person has open stays, and it has the same
  refusals as an action. `GET /api/stacks/{name}/containers` on a host stack
  lists that host's containers for the stack, never this machine's, under the
  same role and grant checks as a local stack. `DELETE /api/stacks/{name}` on a
  host stack deletes Brine's record only under the rules in **Delete** above, and
  otherwise answers 409 with the reason; `remove_containers` makes no difference
  there.
- **History, Activity and Attention.** The History tab lists the stack's deploy
  records. Brine keeps the 20 newest resolved ones of a stack, every unresolved
  one, those that say what runs on each host now, and those whose saved data the
  host still has. **Go back to this version** is offered only where the host
  still has the files and images. A record that cannot be read is named, and the
  stack cannot be deployed until it can be read or is removed. Dill keeps every
  request ID and outcome in its journal, and drops what became of each resource
  once a stack has 20 newer requests. Activity has a **Host deploys** source with every request that was
  sent, Dill's outcome and reason as reported, and whether it came from the
  browser, the API or a webhook. Attention raises a stack whose newest request
  failed, was declined or cancelled, has an unknown outcome (acknowledged or
  not), or has had no answer for longer than the deploy timeout; a fenced
  request ran nothing and raises none. The dashboard's recent list includes
  them. If the records cannot be read, Activity and Attention say so instead of
  showing none. A workspace stack shows the retained revision it was last
  deployed from, read from these records, on a paired host and on this machine
  alike.

### Rollback and recovery

Both are Dill's, work the same on this machine and on a paired host, and need an
agent that lists the `recover` action (Dill v0.30.0). An older agent ignores the
new fields, so Brine never offers or sends it either: its reviews say that the
old containers are not put back.

- **Rollback** is a choice on a deploy or update review, on by default. Changing
  it plans again; an update keeps to the images already pulled. The replaced
  containers are kept until every selected service is ready and put back if one
  fails, the timeout passes or the run is cancelled. Dill refuses it for some
  projects (lifecycle jobs or a shared network, for example) as `unsupported`:
  Brine shows the reason and offers a separate review without rollback. If that
  one fails, the new containers stay as they are and services not reached yet
  keep their old ones. An agent with Dill v0.32.0 or older removes the new
  containers instead.
- **Ready** means what Dill waits for. It waits on a health check written in the
  recipe, not on one that only the image declares: such an update succeeds once
  its container runs, and is not rolled back if it turns unhealthy later.
- **The result** of a failed run whose containers are back reads "previous
  containers restored". It is not a success and does not advance the deployed
  revision. **Data is not restored**: what the new version wrote stays. When Dill
  cannot tell whether the containers are all back, the outcome is **unknown** and
  blocks the stack until someone inspects and acknowledges it. On rootless
  Podman, an AppArmor policy that keeps Podman from ending its network process
  causes this although the containers are back.
- **Recover** settles an update that was killed before it finished. The stack is
  refused as `update_interrupted`, and containers named `*.dill-previous` are set
  aside. Choose **previous** or **current**; there is no default. The review
  lists each container's image, ID and creation time, and an empty review means
  nothing to settle. It needs no project, so it works when the files are missing
  or broken. An interrupted request with an unknown outcome is acknowledged
  first.
- **After previous**, the deployed revision goes back only when Brine's own
  update is the request just before the recovery; otherwise it is unknown. After
  **current** it counts the update only if every container it was to replace had
  been.
- Brine does not remove set-aside containers or force-remove their images.
- **API.** `/up` and `/update/pull` take `"rollback": true`; without it there is
  no rollback. `POST /api/stacks/{name}/recover` takes `{"choice":"previous"}`
  or `{"choice":"current"}` and needs the same role as a deploy. Like stop and
  down, `/up` refuses a body it does not know.

#### Automatic deploys

Git auto-deploy, incoming triggers and schedules have no one to choose, so each
stack has a setting: **Put the old containers back if an automatic deploy
fails**, under **Git settings** (a Git stack) or **Automatic deploys** (a
workspace stack). Only the owner can change it, on the page or with
`PUT /api/stacks/{name}/auto-rollback` and `{"auto_rollback":true}` or `false`.
`GET /api/stacks/{name}` reports `auto_rollback` when it is on.

- It is **on** for a new stack, as a review's choice is. A stack made before the
  setting existed keeps deploying without rollback until it is turned on.
- When it is on and the host's agent does not support rollback, or Dill refuses
  it for this recipe, nothing is deployed and the reason is
  `rollback_unsupported`. Brine never deploys without it instead: update the
  agent, or turn the setting off. A review on the page shows Dill's own words.
  A new stack on an older agent therefore does not deploy automatically until
  one of those is done.
- A rolled-back deploy is a failure with reason `rolled_back`. It does not
  advance the deployed revision, and Git auto-deploy does not send that commit
  again.

### Automation for host stacks

Webhooks and schedules work on a stack whose target is a host. In Settings,
choose the host as the trigger's target; it offers **Plan**, **Deploy** and,
for a Git stack, **Git sync**. A trigger made for this machine never deploys,
starts, stops or restarts a stack that now deploys to a host (it only syncs the
Git checkout, which lives in Brine), and one made for a host never acts on a
stack that moved. The request is answered as it is for a local stack: accepted at once
and run in the background, with the outcome in Activity.

- **Deploy** plans, applies that plan and waits for Dill's answer, through the
  same path as the review page. The request is saved before it is sent and is
  never sent again. Nothing is queued or retried. It can replace a review you
  have open; your confirmation then fails as "The review changed" and sends
  nothing.
- **Stop** runs like Deploy when the host lists it. **Plan** asks the host for a plan and records the result in Activity. It
  saves nothing, so a review you have open stays as it is, and it changes no
  container. Like a plan from the page, it uploads the project and writes the
  stack's secret files to the host.
- A run is refused, and says why in Activity and the log, when an earlier request
  on the stack is still being driven by this Brine (`stack_busy`), when one is unresolved
  (an unknown outcome blocks until someone chooses **I inspected the host**),
  when the review was replaced by someone planning in between (`review_replaced`,
  nothing was sent), when the plan needs the take-over confirmation for a
  stack Brine did not deploy, when the stack uses the secret broker or
  secret-enabled labels, when the host is not connected, or when Dill refuses.
- Variables, secret files and Git folder rules are the same as for a person
  deploying.
- **Git sync** pulls the checkout, as it does for a local stack. An uncommitted
  edit to a tracked file blocks the pull; an untracked file, such as data a
  container keeps in the folder through a relative bind mount, does not. The
  pull is refused, naming the file, if it would add a file that is already
  there untracked or ignored, which Git itself would replace. The page's
  **Uncommitted changes** state still counts untracked files. Git
  auto-deploy (below) pulls the same way.

- **This machine.** Stacks on this machine deploy through Brine's own agent, so
  a trigger for this machine runs **Plan**, **Deploy**, **Start**, **Stop** and
  **Restart** the same way, with every refusal above, except that only
  [existing volumes](#deploy-a-stack-to-a-host) are ever a take-over here
  (containers on this machine are Brine's own). **Git sync** pulls
  and deploys nothing. The trigger's target does
  not change when that happens, in either direction, so existing triggers and
  schedules keep firing and go where this machine's stacks deploy. A stack with
  the broker's or secret-enabled labels is still refused.

## Saved data

[Snapshots and restore](snapshots.md) is the short guide. This section has the
detail.

A service with a `snapshot` block in its recipe has its data saved before an
update replaces it. This works on Brine's own machine and on paired hosts whose
agent reports it; with an older agent, nothing about it is offered or sent. A
container snapshot needs nothing else. A host command needs the
[host helper](host-helper.md).

- **The review** lists each save: the service, whether it stops and for how long
  at most, the host command's name if there is one, and why a save is skipped or
  not needed. Ticking "without saving it" plans again, and applies to that
  request only.
- **Results** in History, Activity, the API and events say saved, skipped, not
  needed or failed. A failed save stops the update. Brine says the service is
  running again only when the host confirmed it, and warns that the save command
  may still be running unless the host proved that it stopped. An agent older
  than these reports confirms neither.
- **The stack page** lists what the host has stored (History tab): service,
  time, image, state, and which entries are safety copies. Dill reports no
  retention date and not the recipe's keep numbers, so "kept by" names the keep
  rule in the recipe, and says when an entry is past it and still stored. An
  entry whose image is gone from the host offers no restore and says why. An
  expired one may not be restorable, and is offered only while its image is read
  as there.
- **Expired snapshots** are deleted after a deploy or update that succeeded, only
  where the recipe has a remove command. Automatic deploys do it too. See
  [deleting expired snapshots](snapshots.md#deleting-expired-snapshots). Over the
  API, `POST /api/stacks/{name}/up` and `/update/pull` take
  `"remove_snapshots": true` (off when omitted), refused with
  `snapshot_removal_unsupported` by an older agent.

**Restore data** puts one snapshot back. It runs the files of the last
successful deploy, with that service on the snapshot's image, and saves a safety
copy of the current data first. Everything written after the snapshot's time is
lost. You type the stack's name to confirm. "Go back to this version" offers the
matching snapshot, unticked. No trigger, Git deploy, retry or failed update
restores. The review names the deploy it runs again and says when the current
source differs; deploy triggers are not paused.

The host keeps snapshots by stack name, so it also lists those of a deleted
stack of the same name, and those Brine no longer has a record of. The list
says **saved by an earlier stack of this name** or **no record in Brine**. They
can be restored, with one more confirmation on the review for each, naming the
snapshot's time, image and service; over the API, `"restore_unrecorded":true`.
"Go back" never offers them. A restore that cannot run says what is missing: the
image, or the service the snapshot belongs to.

With no successful deploy of this stack recorded, as after it was deleted and
created again, a restore deploys the current source instead, on the images the
host has for it now and the snapshot's image for the restored service. The
review says so.

After a restore that worked, whether or not the service came up, Brine says that
the data is the snapshot's: the next plain deploy or update runs the current
recipe's image on it, and only "Go back" stays on the older image.

If a restore fails or is interrupted, the data is **unknown** and the service
stays down. The stack page and Attention offer these ways on, each reviewed:

- **Retry the restore.**
- **Restore the safety copy.**
- **Use the data as it is.** This runs the service on whatever is there, which
  may be partly restored. It is not the same as acknowledging a request.
- **The old data was deleted, start fresh.** For data you deleted yourself, such
  as its volume: the service starts on what the volume holds now, and nothing is
  saved first. Not offered once a container of the service may have written.

A request with an unknown outcome is acknowledged first, after you check the
host. Unless the host proved that the restore command stopped, the stack page,
Attention and the review say that it may still be writing.

The host keeps this under the stack's name, so a stack that replaced a deleted
one can be told that data is unknown though Brine has no record of the restore.
Once a plan or deploy hears it from the host, the stack page, the review and
Attention name the service and the host's restore request, with the same ways
on. Restoring a snapshot then takes the extra confirmation above. When two
services are unknown, choose a way on for each; the host goes on only when every
one has one. The banner is cleared when a plan of the whole stack no longer
names the service.

Over the API, `POST /api/stacks/{name}/accept-data` with
`{"services":["db"],"confirm":"<stack name>"}` uses the data as it is, and needs
`"may_be_writing":true` where the command is not known to have stopped;
`"start_fresh":true` also skips the save, for deleted data. A
`data_unknown` refusal or decline names the services and snapshots.

It can be the first call for a stack made again: where Brine has no record that
a named service's data is unknown, it first asks the host by planning the
current files, which deploys nothing. Data only the host names counts as
possibly still being written, so send `"may_be_writing":true` after checking the
host, or the answer is `restore_may_still_be_writing`. A stack Brine has not
deployed there may then be refused as below until you name its volumes.

Over the API (the same role as a teardown): `GET /api/stacks/{name}/snapshots`,
where `image_missing` says a snapshot's image is gone (absent when the host's
images were not read), and `POST /api/stacks/{name}/restore-data` with
`{"service":"db","snapshot":"<id>","confirm":"<stack name>"}`. A restore pauses
Git auto-deploy unless you untick that on the review or send
`"pause_auto_deploy":false`.

### Confirm a take-over over the API

A stack Brine has not deployed that finds [existing volumes](#deploy-a-stack-to-a-host)
it would use is refused with
409 `take_over_needs_review: existing volumes app_data, app_logs`. To go ahead,
send the request again with exactly those names:
`"take_over_volumes":["app_data","app_logs"]`. `/up`, `/update/pull`,
`/update`, `/job`, `/goback`, `/restore-data` and `/accept-data` take it. It is
refused if the host now has other volumes or they cannot be read, and as
`take_over_not_needed` when nothing is left to take over. Send it to
`/update/pull` and again to `/update`.

If the refusal also says the host has containers of this stack, confirming takes
those over too. A take-over with no volumes, only containers, is confirmed on the
page. Triggers, schedules and Git auto-deploy never confirm one.

## Removing a stack that uses the secret broker's labels

Dill refuses to stop, take down or tear down a stack whose containers carry
`dill.secret-enabled` or a `dill.broker*` label. When the host (or this machine's
agent) lists such containers for a stack, its page offers **Review stop**,
**Review down** and **Review teardown**. Each is an ordinary review with one
addition: it asks Dill to go ahead despite the labels, and the review says so.

- It needs the owner's browser session and the CSRF token, as every host action
  does, and the stack's exact name typed before anything is sent, for a stop and
  a down as well as a teardown. The API, webhooks, schedules and Git auto-deploy
  never set it: a trigger that asks for it is refused, and nothing is saved.
- It is offered only when a container of the stack carries one of those labels.
  Brine asks the host again when planning and refuses the request otherwise.
- It applies to the whole stack and to stop, down and teardown only. Dill refuses
  it on any other action, and Brine never sends it with a request for some
  services. The acknowledgement is part of the reviewed request, so the plan's
  digest binds it, and a request that changed after the review is not sent.
- It lets nothing else through. Start and restart stay refused while labelled
  containers remain. After a down or teardown, a deploy makes them without the
  labels (on this machine, not while Brine's strict-secret record remains). On
  this machine the legacy secret gate still runs for a teardown, and the
  acknowledgement overrides only its two causes the removal can safely ignore:
  the labels, and the strict-secret record, which only grows and which a removal
  does not read secret files for. A record that cannot be read, containers that
  cannot be listed, a recipe Brine cannot match to one stack, or a container
  that is not labelled as one of the stack's services still refuse.
- Brine does not clean up the broker's registrations or any secret store. They
  stay as they are. Dill also refuses a down whose project has down hooks; a teardown does not run down hooks, so such a stack can still be torn down.
- A stack that Brine still records as registered with the retired broker is not
  offered it: migrate or remove it from its Variables tab. That review's down
  carries the same acknowledgement, confirmed by the stack's exact name typed in
  it, and is the only request that may carry it for such a stack (see
  [broker-migration.md](broker-migration.md)). The retired strict-secret record
  is not cleared either.

## Git auto-deploy

A Git stack with **Auto-deploy** on, in **Details → Git source**, is pulled on
its poll interval (`5m` when it is empty or not a duration, and never more often
than every minute). When the checkout is then at a commit no deploy was sent for,
Brine deploys it as a webhook's **Deploy** does: unattended, through the same
path, with every refusal above, for a stack on a host and for a stack on this
machine, which deploys through Brine's own agent. If Brine's own agent did not
start, local auto-deploy stays paused: the setting is saved and nothing is
pulled or deployed.

- A commit is sent once. Whether it succeeded or failed, the next deploy waits
  for a new commit, or for someone to deploy from the stack's page. A deploy a
  person already sent for that commit counts too.
- The exception: the host declined auto-deploy's own request, so changed
  nothing, for a reason that passes by itself (`stack_busy`,
  `engine_unavailable`, `state_unavailable`, `interrupted`, `review_changed`, or
  `image_unavailable` when the pull only timed out). The same commit is then
  sent again on a later interval, three times in all, and the page shows the
  reason. Never after an unknown outcome, a failed check or snapshot, a refused
  login, a take-over, unknown data or a restore.
- A refusal sends nothing, so the same commit is tried again on the next
  interval. The log says why once, in a fixed word (`take_over_needs_review`,
  `source_unavailable`, `git_pull_failed` and so on), until the commit or the
  reason changes.
- The stack's page shows the last pass under **Git source → Last auto-deploy**:
  Succeeded, Failed, Refused (nothing was sent) or Unknown, with the commit, the
  reason word and when. The stack list's badge says **auto-deploy refused**,
  **failed** or **unknown** until a pass succeeds. Brine keeps this in memory,
  since a refusal leaves no request behind; after a restart it says "None since
  Brine started" until the first pass, which reads an earlier deploy of the same
  commit from its request.
- A pull blocked by an uncommitted edit, or one that would replace an untracked
  file, deploys nothing; the stack's Git status shows the pull's error.
- Each deploy is a request on the stack, with `git: <commit>` as who asked. It
  shows in the stack's History, and in Activity as **Git auto-deploy**.
- A stack whose Git policy belongs to the remote HTTPS path keeps that path's
  own auto-deploy.
- Where Brine runs with `--staging-socket`, every local deploy waits for a
  person's review, so a local stack is not auto-deployed
  (`interactive_review_required`, as a webhook's deploy is). Host stacks still
  are.

Requests are kept in `<data-dir>/host-deploys/<stack>/`, which Brine's
snapshots include and the restore drill reads. Unresolved requests stay
unresolved after a restore: inspect the host, never resend.

## Behind a proxy

The agent and Brine check each other's keys inside the connection, so a
self-signed certificate works and a proxy can't read or change the traffic.
The proxy must:

- pass WebSocket upgrades for `/agent/connect`, without a login of its own
- allow idle connections for more than 20 seconds
- limit how often one address can connect. Brine sees every agent as coming from
  the proxy, and allows 64 unfinished connections per address.

## Containers across hosts

Once a host is paired, **Containers** shows one group for each host, this host
first. Each group has the host's name, a state badge, its container count and
when Brine read it. Use the host select to show one host only; Brine then reads
only that host. The filter and chips work inside each group. A group with no
match is hidden, except one Brine could not read (disconnected, still loading,
not answering, engine unavailable), because nobody knows whether it would match.
With no paired host the page is the one it has always been.

A group says what is true: **Disconnected** (last seen, or "Not seen since Brine
started"; the count is "—", never 0), **Engine unavailable**, **Read timed out**
("didn't answer in 5 s", with Retry), **Stale** (a later read failed, so the last
rows stay dimmed with "Not updated since HH:MM", by Brine's clock), **Engine
changed** (the old rows are dropped and the host is read again) and **Read-only**.
Reads end after 5 seconds. Brine never reads one host twice at once, and a page
polls only the groups on screen, following the Live updates preference.

Open a container to see its details and logs (tail 1 to 1000, never "all") and,
when the host reports them and its engine is Docker, its live usage.
Start, Stop and Restart work on containers Dill does not manage, where the host
allows deploy; they use the lifecycle timeout, and if the connection drops or
the time runs out the page says the result is unknown, reads the container again,
and never retries. On a read-only host the buttons stay visible but off, with the
reason, and Brine refuses the request before sending it. The agent's own answer
decides when Brine's picture of the access is out of date. A container Dill
manages and whose stack Brine deploys to that host has its own **Start**,
**Stop** (on the stack's Containers tab) and **Restart**, which plan and apply
for its one service through the host's agent in a single call, as the API does
and as for a local stack: Dill finds the service through the project, so the
project is always sent and nothing runs by labels. What a person would have to
review first, an action the host does not list, an unresolved earlier request
or a refused plan is said as such and nothing is sent; an outcome that is not
final is unknown, never success. The container's labels must be whole and agree
with each other, and one that carries a secret-enabled label stays with Dill. Any
other Dill-managed container (its stack is not Brine's, or deploys to another
host or to this machine, or host deploys are off) offers only the emergency stop,
which goes to the engine directly. The agent's own container can't be stopped or
restarted from here. Changing a container
needs the owner's browser session and CSRF; API tokens and members are refused,
and every change is audited as `container.start`, `container.stop` or
`container.restart` with the host and container as its object.

### Console on a host

A console on a host is **off by default** in two places, and both must be on.
Brine needs its own console switch (`--local-console-origin`, see
[the container console](local-container-console.md)) and sign-in enabled, which
also turns the feature off everywhere. Brine's own engine does not have to be
Docker: a Brine on Podman offers consoles on its paired Docker hosts, but none
for its own containers. The host's operator must also allow it by running its
agent with `--allow-console`: tick **Allow consoles** in Add host or Edit host
and run the new command. The box is available for Docker with deploy access; a
Podman agent refuses by engine kind.

It opens the same `/bin/sh` as the local console, and only in a container the
operator labelled `io.brine.console=allowed` that is running, not managed by
Dill, and has no mounts, privileged mode, added capabilities, devices, security
overrides or shared namespaces. The agent decides this from its own inspect,
before and after it creates the shell; Brine's button is only a hint. The agent
offers one console at a time. Each ends after ten minutes, 1 MiB of input or
4 MiB of output, when the browser closes, when Brine disconnects or the host is
removed, or when the agent stops. Closing a console does not promise that a
command it started stops. Nothing typed or printed is kept or logged: Brine and
the agent log only who, which host and which container. It needs the owner's
browser session, CSRF, the exact origin and a one-time ticket, like the local
console; API tokens are refused. It is audited as `container.console` with the
host and container.

## Images, networks and volumes across hosts

**Images** and **Networks & volumes** are grouped by host like Containers: this
host first, `?host=` for one, one read at a time for each host, and the same
states (disconnected, engine unavailable, timed out, stale, read-only). The same
image on several hosts is a row in each group with that host's size. A list the
host could not give is "unavailable", which is not the same as empty; "may be
incomplete" marks container attachments the engine did not fully report. Unused
candidates are hints only, and nothing here deletes a network or volume.

**Pull** has a Host select. Hosts that are read-only, not connected or of unknown
access are disabled with the reason, and the server refuses a forced request the
same way. Private-registry credentials (a registry host written as in the image reference, a username and a password or token) are for that one pull on the selected host: they go to that host's agent in the pull request only, are checked against the image's registry first by Brine and again by the agent, and are never stored or logged by either, or sent to another host. The API's `POST /api/images/pull?host=<id>` takes the same three fields as JSON (`registry`, `registry_user`, `registry_password`), all or none, and refuses them when the registry is not the reference's or is Docker Hub; a browser session also needs the CSRF header. Without `?host=` the API takes no credentials, so this machine's pull refuses them. A pull whose stream breaks has an unknown result: Brine reads the
images again and never retries. **Remove** on a host's image works the same way: it needs a confirmation, is
refused early on read-only or unknown access, and an unknown result is read again
and never retried. The pull and the remove need the owner's browser session and
CSRF and are audited as `image.pull` and `image.remove` with the host.

A host's page shows links with counts (containers running, stopped and unhealthy;
images; networks and volumes), read once when the page opens. A dash means the
host could not be read, not zero. The Dashboard counts include paired hosts (a
read from the last minute is reused, unless a read since failed), shows hosts that
did not answer as "N hosts not answering". The command palette lists
Containers, Images and Networks & volumes for each host.

Attention (the Dashboard, the Attention page and the header count) lists, for
the owner:

- each host that is refused, disconnected or has an unavailable engine, as its
  own item;
- the container problems on each other host (stopped with an error, unhealthy,
  restarting, a stack's exited container), grouped by stack for a stack that
  deploys to that host, with the host's name and when Brine read it;
- "Containers not read" for a host whose newest read failed or timed out.

These come from Brine's newest read of each host: one made for a page (the
Containers, Images and host pages, the Dashboard's counts) or by the background
reader below. A read is used for 10 minutes, and only while the host's engine is
known and the same as when it was read; revoking a host drops its reads. The
header count, refreshed under Live Updates on every page, never asks a host.
Opening the Dashboard or the Attention page reads each connected host's
containers again if the last read is a minute old or more, and those pages are
not refreshed by Live Updates. A host with no current read is named under the
list ("The containers on … were not read in the last 10 minutes") and never
counted as fine.

### Background reading

While paired hosts are enabled (`--agents-enabled`), Brine lists each connected
host's containers about once a minute, whether or not anyone is looking, so that
Attention and [outgoing webhook events](webhooks.md#runtime-observations) cover
paired hosts as they cover this machine. Each read ends after 5 seconds. Up to 8
hosts are read at once, a host is never read twice at once, and a slow or dead
host does not delay a page. A host that is disconnected or refused is not asked
anything. The reader stops with Brine, and a revoked host is not read again. The
Live updates preference belongs to the browser and does not change it.

The API (`/api/...`) still covers this host only.

## Remove a host

Removing a host in Brine ends its connection and its key stops working. It
doesn't stop the agent or any container on the host, and commands you already
handed out still work until they expire.

## Back up

`<data-dir>/hosts` holds the paired hosts and the key that agents know Brine by.
Brine's own [snapshots](control-plane-recovery.md) include it. If that key is
lost, Brine won't start with `--agents-enabled` until you restore the folder, or
remove it and pair every host again.

`<data-dir>/host-deploys` holds the deploy records of host stacks and of local
stacks deployed through Brine's own agent, and `<data-dir>/local-agent` holds
that agent's Dill journal and identity key. Snapshots include both; see
[recovering from a snapshot](control-plane-recovery.md#recovering-from-a-snapshot)
before restoring them.

## What Brine's own agent refuses

At every start, once its own agent is running, Brine looks at the stacks on this
machine for what the agent refuses or handles differently from the `dill`
program, which ran local stacks before. It takes a few seconds a stack, in the
background. Each finding is logged with its fix, and shown with it on the stack
list and on the stack's page, with when Brine looked; a check that could not
run is listed too. A clean look logs `nothing is refused or handled
differently` and shows nothing. Nothing is refused because of the list itself:
it says what the agent will do. It is found again at the next start, so a fixed
stack stays listed until then.

`brine --local-agent-inventory` prints the same list and exits, for a look
before upgrading. It reads only; run it beside a running Brine, for example with
`docker exec`, with the same `--data-dir` and engine flags. Each line names a
stack, a reason and the fix:

- **refused, retired secret broker:** the stack is still registered with the
  broker, so the agent refuses to plan or deploy it. Fix: migrate it off the
  broker, or remove it, from its Variables tab.
- **refused, labelled containers:** a container of the stack carries
  `dill.secret-enabled` or a `dill.broker*` label, so the agent refuses to
  plan, deploy, stop, take down or tear down the stack. The line names the
  container and the label, never a value. Fix: take it down from the stack
  page, as described under
  [Removing a stack that uses the secret broker's labels](#removing-a-stack-that-uses-the-secret-brokers-labels),
  then plan and deploy it again so its containers are made without the label.
- **differs, recipe reads outside its folder:** the agent evaluates a recipe
  inside its own folder only, so a recipe that imports a file beside or above it
  fails to validate, plan and deploy there although a `dill` run by hand allows it.
  Fix: move the file into the stack's folder (a Git stack's subfolder) and
  import it from there.
  Brine finds these by evaluating each recipe with Pkl inside its folder on
  disk, as validation does, with its variables; the command uses a Pkl cache
  that is removed afterwards, and Brine at startup uses its agent's. A recipe that is invalid for another reason is not listed. The
  agent is also sent fewer files than the folder holds (a workspace stack's
  top-level files; a Git stack's tracked files plus the editor's `.pkl`
  files), so a recipe that reads another file in its own folder passes this
  check and can still fail through the agent.

It prints names and reasons only: no variable value, secret path or file
content. The command creates nothing in the data directory, takes none of Brine's locks,
and never opens the agent's state folder or Dill's host package. The retired
broker's state is opened read-only, so a journal that would need rolling back
makes that check incomplete instead of being recovered. A stack whose metadata
cannot be read is named and makes the run incomplete. The exit status
tells a script where it stands: 0 means `nothing would change`, 2 means there
are findings, and 1 means a check could not run (the engine does not answer,
state is unreadable, `pkl` is missing). The report then says which check, and
prints no all-clear. Incomplete wins over findings: a run that lists findings
but also could not run a check exits 1.
