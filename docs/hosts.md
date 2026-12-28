# Other hosts

A host runs `brine agent` from the Brine image. The agent connects out to Brine,
so the host needs no open port. It answers reads about its host. Only with deploy
access it also starts, stops and restarts containers, pulls and removes images
and [deploys stacks](deploying.md).

## Before you pair

- Sign-in must be on. With `--no-auth` there are no paired hosts.
- The host must be able to pull the image. Brine uses its own version's
  published image; for your own build set `--agent-image`.
- The host must reach Brine's HTTP port. Brine listens on `127.0.0.1` unless
  `--bind` says otherwise, so use `--bind`, a proxy or a tunnel.

## Add a host

Open **Hosts → Add host**, choose the access and engine, then
run the command in a root shell on the host. Do not just prefix `sudo`: the
Podman command has two parts.

- The command works once, for 15 minutes, and not after Brine restarts.
- It contains a secret. Don't save or share it. Other users of the host can see
  a `sudo` command line while it starts.
- **Access** is **Read-only** or **Deploy**. The host keeps and enforces it;
  Brine cannot raise it. Deploy access is close to root on that host. A new
  command with less access takes effect on the host at once, even if Brine cannot
  be reached; more access takes effect once Brine accepts the command.
- **Allow consoles** (needs deploy access) lets the owner open a
  [console](containers.md#console) there.
- **Name** it with up to 64 letters, digits, dots, hyphens or underscores; the
  name stands for the host in addresses. No two hosts share one, compared without
  case, and `local` is Brine's own host.
- On Podman the API socket must run, and the service that starts the agent after
  a reboot: `systemctl enable --now podman.socket podman-restart.service`.

### Rootless Podman

Choose **Podman, rootless**.

- Run the command **without `sudo`**, in the login shell of the user whose
  Podman runs the stacks. The agent uses
  `/run/user/<uid>/podman/podman.sock` and keeps its folder in `~/brine-agent`.
- Run `systemctl --user enable --now podman.socket podman-restart.service` and
  `loginctl enable-linger <user>`, so the agent survives logout and reboot.
- **No secret files.** A deploy of a stack with managed secrets is refused.
  Everything else works as on rootful Podman.
- Rootless Docker is not offered. An agent you start on it yourself shows as
  rootless.

## Change, upgrade, move, remove

Each host's page has **Settings**, for an owner:

- **Name**, Brine's own host included. Renaming changes names and addresses only:
  nothing is redeployed and no agent is paired again. Past deploys, moves, runs
  and sent events keep the name of their time.
- **Access** and **Console** of a paired host. **Change** there changes the
  access, console or engine.
- **Console** of Brine's own host: the [switch](containers.md#console). Its agent
  always has deploy access.
- **Limits** a host with deploy access holds its apps to. They are one set for all
  hosts, so **Change** leads to [Settings → Reliability](reliability.md#limits-for-apps-without-their-own).
- **Agent** of a paired host: its version, and **Upgrade** where it can
  [upgrade itself](#upgrade), or the command that does it.

The range for [new networks](containers.md#shared-networks) is one for all hosts,
under **Settings → General**.

**Change** gives a command to run on the host. It stops and
removes the running `brine-agent` container and starts a new one; the host keeps
its key and identity. If Brine refuses the new command, the old pairing stays;
access that the command lowered stays lowered.
**Add host** never removes a container, so it cannot take over a host paired with
another Brine.

**Changing engine** (say Docker to rootless Podman): the new command cannot
remove the old agent, so first run the command the dialog shows, such as
`sudo podman stop -t 200 brine-agent && sudo podman rm brine-agent`. Rootful and
rootless agents keep their key in different folders, so switching between them
pairs a **new** host of the same name: change your stacks' target to it, then
remove the old one, which gives the new one the name alone.

### Upgrade

Brine and its agents must run the **same version**. After an upgrade of Brine,
it has each agent replace itself, one host at a time, each only after the one
before is back. Until then a host shows **Refused** with both versions: it stays
paired and its apps keep running, but Brine reads, deploys and checks nothing
there. A request that was running stays unknown and is settled when the agent is
back.

**Agents of v0.45.0 and older do not know how.** Run the command under **Agent**
on the host's page one last time. It holds no code or secret.

- The host decides: `--self-upgrade`, which the join command has for deploy
  access, and for read-only access only if you tick **Upgrade by itself**.
- **Settings → Updates → Upgrade agents by themselves** is on at first. Off, use
  **Upgrade** under **Agent**.
- A failure is shown on the host's page, and in the alert for a host that is
  gone. Brine tries again after 1, 5 and 15 minutes, then leaves it to you, and
  meanwhile upgrades no other host by itself. Every attempt is in the audit log.
  What the engine answered is only in the agent's own log.

What the agent does: it pulls the new tag from the repository its own image came
from, waits until nothing is being deployed or copied, and starts a helper
`brine-agent-upgrade` from the new image. The helper renames and stops the old
container, creates one with the same settings and the new image, and waits for
it to tell Brine about itself and its engine. After 2 minutes without that, it
removes the new one and starts the old one again. A helper that does not run is
removed by the old agent after a minute. A power cut in between ends the same way: the helper
starts with the engine and finishes. If you removed the helper, start either
agent container and it makes one.

**Not upgraded by itself**, the page says why: an agent outside a container, one
that Compose, systemd or Quadlet manages (put the new image there), a container
with `--rm`, and one whose folders are not on a mount. By hand, keep the same
folders: `/var/lib/brine-agent` (`~/brine-agent` rootless) holds the key.

A Brine you built yourself without a release version uses an agent of any
version and upgrades none, so keep them alike yourself.

**Names.** A stack's name is unique on its host only, so two hosts can each have a
stack `dns`, at `/stacks/<host>/dns`. A new stack is made on the host you choose,
and a change of target is refused when that host has a stack of the name.

**Move a stack to another target.** Press the stack's name, then **Change**
beside **Target**, and **Set target**. It moves and removes nothing; to take the
data along, use **Move with its data** there ([how](moving-a-stack.md)). Git
auto-deploy, if on, follows the stack to the new target. The change is refused
while the stack has containers on its current target or a request with no final
answer. The new host needs deploy access, and `engine` must match its
engine.

**When the host cannot be reached** (not connected, refused or removed), the
stack page offers, after you type the stack's name:

- **Move to another host**: keeps the recipe and files.
- **Forget this stack**: deletes only Brine's record.

Neither sends anything to the old host, so **containers, volumes and files stay
there and may still be running**; ports, names or data may then be in use twice.
Moving turns Git auto-deploy off; save triggers and backups again. While the host
is still paired, an unanswered request blocks both: remove the host if it is
gone for good.

**Remove host** (on the host's page, type its name) ends the connection and the key.
It does **not** stop the agent or any container. Join commands already made work
until they expire. Stacks bound to it can only be moved or forgotten.

## Agent flags

| Flag | Default | Meaning |
|---|---|---|
| `--state-dir` | `/var/lib/brine-agent` | The agent's key and pairing. Absolute |
| `--engine` | `docker` | `docker` or `podman` |
| `--engine-socket` | `/var/run/docker.sock` or `/run/podman/podman.sock` | Absolute socket path |
| `--deploy-dir` | `<state-dir>/deploy` | Dill's state, secret files, uploaded projects |
| `--pkl` | `DILL_PKL_PATH`, else the one inside `brine` | Pkl program |
| `--allow-console` | off | Allow consoles |
| `--self-upgrade` | off | Let Brine [upgrade the agent](#upgrade) |
| `--keep-images` | `2` | Replaced images kept per service |
| `--network-range` | `10.213.0.0/16` | Addresses for a new network [when the engine has none left](../dill/docs/networks.md#when-the-engine-has-no-address-range-left). Join and upgrade commands carry Brine's own `--network-range` |
| `--shutdown-wait` | `3m` | Wait for running deploys on SIGTERM |

- **Mount `--deploy-dir` at the same path inside the agent's container and on the
  host**, so relative bind mounts mean the same to the engine.
- **The engine's stop timeout must be longer than `--shutdown-wait`.** The join
  command sets `--stop-timeout 200`. If you start the agent yourself, set it
  (Compose `stop_grace_period: 200s`, systemd `TimeoutStopSec=`); Docker's
  default kills after 10 seconds. On SIGTERM the agent takes no new work,
  cancels running deploys, lets the service being replaced finish and answers
  status. One still running at the limit is **unknown**. A second signal exits at
  once.

To run the agent without a container, use the released
[`brine`](../README.md#systemd) with the join command's `BRINE_JOIN=…`
and `brine agent`, `--engine` and, rootless, `--engine-socket` and
`--state-dir`, which also gets its Pkl. Moving data between hosts still pulls the Brine image there.

## What leaves the host

- Environment **values** leave the host only when the owner
  [brings a running app in](deploying.md#bring-in-a-running-app), which needs
  deploy access. Otherwise only names do. Container logs are sent as they are.
- Host CPU, memory and load come from `/proc` while a chart is open; disk figures
  are for the filesystem holding the agent's container. If `/proc` and the
  engine disagree about memory (as in some LXC setups), CPU, memory and load are
  left out. Missing values are never shown as zero.
- When a stack moves with its data, its volumes and data folders go through Brine
  to the other host. Brine does not store them.
- Files of a [stack's volumes and data folders](stack-data.md) leave it when an owner
  opens or downloads them, once that is allowed for the host. It needs deploy access.
- An agent cannot stop or restart its own container. Do that on the host.
- Planning needs deploy access, because Pkl can read files and the network.

## Behind a proxy

The agent and Brine check each other's keys inside the connection, so a
self-signed certificate works and a proxy cannot read or change the traffic. The
proxy must:

- pass WebSocket upgrades for `/agent/connect`, with no login of its own;
- allow idle connections longer than 20 seconds;
- rate-limit per address itself: Brine sees every agent as the proxy and allows
  64 unfinished connections per address.

## One engine, one agent

Brine also runs an agent for its own machine, inside its process. It needs no
pairing and always has deploy access. A paired agent on the **same engine** is
**Refused**: the two would lock stacks separately and `dill` run by hand would
be refused. Remove it. Docker engines are compared by daemon ID. Podman engines
whose IDs match are checked for Brine's own container, or by host name when
Brine is not in a container; until then the host is connected but not used.

Two Brines on one engine are not supported either. When their state folders
have the same path, as in two containers, each deploy replaces the other's
marker; neither is declined for it.

### Running `dill` by hand

A deploying agent leaves a marker on its engine (an empty volume labelled
`dill.state-marker`) naming its state folder. A `dill` run by hand against that
engine uses the folder and lock, and waits while the agent deploys the same
stack. Run it on the engine's host as the user who owns the folder (usually
root); otherwise it refuses and says why.

- When Brine runs in a container, run it there, with the engine and socket Brine
  was started with (without them `dill` guesses):

  ```sh
  docker exec <brine> dill --engine docker --engine-socket unix:///var/run/docker.sock …
  ```

- A read-only agent leaves no marker. One changed from deploy to read-only keeps
  it until it restarts.
- A marker left by an agent that is gone can be removed with
  `docker volume rm <name>` (`podman volume rm`).

### A stack that moves with its data

While a stack's data is copied to another host, both hosts carry a mark: an empty
volume labelled `dill.move-mark` and a note in the agent's state folder. Nothing
starts a marked stack: deploys, start, restart, recover, jobs, snapshots and `dill`
are refused, naming the other host and the move. Stopping and removing containers
works; deleting its volumes does not. The new host's mark goes when the move ends.
**The old host's stays**, so that the app never runs twice, until the move is
cancelled there. A move never deletes a volume of the old host.

Data is read and written by short-lived containers, named
`dill-move-…-helper`, from the image the agent itself runs in. An agent that runs
as a plain program uses `ghcr.io/umayr/brine` of its own version, which has to be
on that host's engine; a development build cannot move data. The same containers
read [a stack's files](stack-data.md), so only one of the two runs for a stack at a
time. A helper left by an agent that was killed is removed when the agent starts
again.

## Hosts and their pages

**Hosts** lists the machine Brine runs on first, then paired hosts, with CPU, memory
and engine data disk. A host that is silent, refused or whose disk is 90 % full says so
beside its name. The line opens with the reason, the engine, access, agent version and
stacks. A full disk is known from live figures or the
[metrics history](metrics.md#metrics-history), and also counts on the Dashboard. Each host goes by name: a paired
host by the one you gave it, Brine's own by the machine name its engine reports,
made to fit (`local` until it has). That name is saved the first time and stays
when the machine is renamed. A stack's addresses, `/stacks/<host>/<name>`, use
this name, so renaming a host changes them and nothing else: links and scripts
with the old name stop working. `local` in an address always means Brine's own
host. A stack's page does nothing once its address is another stack's, as after
two hosts swapped names or a new stack took the address of one that moved: it says
so and has to be reloaded.
Where there are several hosts, it is marked **here**. Two hosts that already share a name both say so and the later one is
shown with a number; give one another name. With more than one host, the dashboard,
**Stacks**, **Containers** and **Hosts** can show just one. A host page has live charts for
the last 15 minutes, which follow your Live updates setting and begin with what
metrics history recorded of them. A host's first reading has no CPU figure; until
the second, the last recorded one stands for it, with its time on hover, or "…". See
[containers across hosts](containers.md#other-hosts) for containers, images and
consoles, and [metrics history](metrics.md#metrics-history) for longer charts.
