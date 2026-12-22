# Host helper

**Nothing uses the helper yet.** Deploys and the UI never call it, and Brine's
agent does not connect to it. It exists so that a later release can run a
service's save, restore and remove commands on the host, for owners who need the
host itself (ZFS or LVM snapshots, an existing backup script) rather than a
container.

The helper is a small program that runs on the host, outside Brine's container.
It runs only the scripts you list in its configuration file. It can't be sent a
command, a path, an argument or an environment variable.

> **A listed script runs with the helper's privileges, usually root, for anyone
> who can deploy a stack that is allowed to use it.** List only scripts that are
> safe for those people to run, limit each one with `stacks`, and treat every
> value the script receives as input from them.

The stack name is what the caller says it is. The helper can't verify it, so
`stacks` limits what Brine will ask for, not what a compromised agent can.

## Who can use the socket

The helper listens on a Unix socket only; it has no network port. Anyone who can
use the socket can run every listed name, with any stack, service and snapshot
ID, and can cancel runs. That includes every process in a container that the
socket's folder is mounted into.

The socket belongs to the helper's user with mode `0600`. On Linux (and macOS)
the helper also checks the connecting user: only root, the helper's own user and
the ids in `allow_uids` are served.

## Set up

Linux, with systemd:

```sh
go build ./cmd/brine-host-helper
sudo install -m 0755 brine-host-helper /usr/local/bin/brine-host-helper
sudo install -d -m 0755 /etc/brine /usr/local/libexec/brine
sudo install -m 0755 zfs-data.sh /usr/local/libexec/brine/zfs-data.sh
sudo install -m 0600 host-helper.json /etc/brine/host-helper.json
sudo install -m 0644 packaging/brine-host-helper.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now brine-host-helper
```

`/etc/brine/host-helper.json`:

```json
{
  "socket": "/run/brine-host-helper/helper.sock",
  "state_dir": "/var/lib/brine-host-helper",
  "commands": {
    "zfs-data": {
      "path": "/usr/local/libexec/brine/zfs-data.sh",
      "args": ["tank/apps/immich"],
      "timeout": "5m",
      "stacks": ["immich"]
    }
  }
}
```

- A name is lower-case letters, digits, `-` and `_`.
- `path` is absolute. `args` are fixed. `timeout` is required, at most `24h`.
- Leave `stacks` out to allow every stack.
- Set `starts_services` for a script that leaves a service running; see
  [Scripts that start services](#scripts-that-start-services).
- Optional: `allow_uids` (more user ids to serve, for example when the engine
  remaps the container's root) and `socket_gid` (give this group the socket,
  mode `0660`). Another user needs both: `socket_gid` lets it connect, and
  `allow_uids` lets it be served. With Docker's `userns-remap`, the container's
  root is the first id of the `dockremap` range in `/etc/subuid` and
  `/etc/subgid`, often `100000`: set both to it.

The configuration file, every script, the state folder, the socket's folder and
**every folder above them** must belong to root or to the helper's user, must not
be writable by group or others, and must not be a symlink. The helper refuses to
start otherwise, and checks the script and its folders again before each run.
The checks don't follow what a script itself calls: keep interpreters, sourced
files and tools just as protected. Restart the helper after changing the
configuration.

The checks read owners and permission bits. Linux POSIX ACLs show up in the group
bits, but NFSv4 ACLs (as some ZFS systems use) and macOS ACLs don't: make sure
none lets another user write these files.

Later, the agent's container will need the socket's folder, for example
`-v /run/brine-host-helper:/run/brine-host-helper:ro`. Mount the folder, not the
socket, so that a restarted helper is still reachable. Mount it read-only: the
socket still works, and the container can't replace or change anything in it.

### Rootless

For rootless Docker or Podman, run the helper as that user with a user unit.
Scripts then have only that user's privileges. A container's root is that user,
so it needs no `allow_uids`.

In `host-helper.json`, write out the user's own paths (nothing is expanded):
the socket `/run/user/<uid>/brine-host-helper/helper.sock`, the state folder
`/home/<user>/.local/state/brine-host-helper` and the scripts under
`/home/<user>/.local/libexec/brine`. Build and install the binary as above, then,
as that user:

```sh
umask 022 # the helper refuses folders that the group can write
mkdir -p ~/.config/brine ~/.config/systemd/user ~/.local/libexec/brine
install -m 0755 zfs-data.sh ~/.local/libexec/brine/zfs-data.sh
install -m 0600 host-helper.json ~/.config/brine/host-helper.json
sed -e 's|/etc/brine/|%h/.config/brine/|' -e 's|^WantedBy=.*|WantedBy=default.target|' \
  packaging/brine-host-helper.service > ~/.config/systemd/user/brine-host-helper.service
systemctl --user daemon-reload
systemctl --user enable --now brine-host-helper
sudo loginctl enable-linger "$USER" # run without a login, also after a reboot
```

If a folder already existed, it may need `chmod g-w`. The log is in
`journalctl --user -u brine-host-helper`. Mount
`/run/user/<uid>/brine-host-helper` into the container.

## What a script gets

No standard input, the working directory `/`, and only these variables. There is
no `HOME` or `XDG_RUNTIME_DIR`; set what your tools need in the script
(`systemctl --user` needs `export XDG_RUNTIME_DIR=/run/user/$(id -u)`).

| Variable | Value |
| --- | --- |
| `PATH` | `/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin` |
| `BRINE_OPERATION` | `save`, `restore` or `remove` |
| `BRINE_SNAPSHOT_ID` | letters, digits, `-`, `_`; never starts with `-` |
| `BRINE_STACK` | the stack name |
| `BRINE_SERVICE` | letters, digits, `-`, `_`, `.` |
| `BRINE_NAME` | the configured name |
| `BRINE_RUN_ID` | lower-case letters, digits, `-` |

Exit 0 means success. Make each operation safe to reason about after a failure:
a script can be stopped at any point. The umask is `022`, so set `umask 077`
before writing a backup that others must not read.

Everything the script prints goes to the helper's own log
(`journalctl -u brine-host-helper`), up to 64 KiB per run, and never to Brine.
It may contain secrets.

Don't leave processes running: whatever is left in the script's process group is
killed, and the run is unknown. The helper can't see a process that both leaves
the group (`setsid`, a daemon) and closes the descriptors it inherited, or work
handed to another service (`systemctl start --no-block`, `docker exec -d`).
Wait for such work in the script, or a run is reported as succeeded before it is
done.

### Scripts that start services

A service that a script starts inherits descriptors 10 and 11, by which the
helper finds leftovers. `podman start` and `podman run -d` leave such a process
(conmon) behind: the run is unknown, and the stack and service stay busy while
the container runs. Mark a script that starts services:

```json
"app-data": {
  "path": "/usr/local/libexec/brine/app-data.sh",
  "timeout": "5m",
  "starts_services": true
}
```

When such a script exits by itself, the helper takes what it left **outside its
process group** for a service: the exit code decides success or failed, and the
stack and service are free for the next run. Only mark a script that waits for
all of its own work, because the helper can no longer tell a background worker
that left the group (`setsid`) from a service. A later run doesn't wait for the
services either, so start them in a way that can't make a second copy, such as
`systemctl start` or a named container.

The rest stays as for any script:

- A process still in the script's process group (a plain `command &`) is killed,
  and the run is unknown. A service must leave the group, as containers do.
- A service must not keep the script's output: redirect it, or the run is
  unknown.
- A script that times out, is cancelled or is ended by a signal is unknown, and
  the stack and service stay busy while anything it started holds the
  descriptors. Stop that service to free them. The same holds if the helper is
  killed during the run.

Start services that aren't containers with `systemctl`: anything else left in
the helper's unit is killed when the helper stops.

## Example: ZFS

```sh
#!/bin/sh
set -eu
dataset=$1 # fixed in the configuration
# ":" can't occur in the values, so two services never share a name.
snapshot="$dataset@brine:$BRINE_STACK:$BRINE_SERVICE:$BRINE_SNAPSHOT_ID"

case "$BRINE_OPERATION" in
  save)    zfs snapshot "$snapshot" ;;
  # Without -r this refuses when newer snapshots exist, instead of destroying them.
  restore) zfs rollback "$snapshot" ;;
  remove)  zfs destroy "$snapshot" ;;
  *)       exit 64 ;;
esac
```

A snapshot of a running database is only crash-consistent. ZFS limits a snapshot
name to 255 bytes, so a very long service name makes the run fail.

## Results

- **success**: the script exited 0 and left nothing running, other than the
  services of a script marked `starts_services`.
- **failed**: it exited with another code.
- **unknown**: it timed out, was cancelled, was ended by a signal, left processes
  running, or the helper stopped or the answer was lost. It may have changed
  data. Check the host.

A **refused** request did not run: an unlisted name, a stack that isn't allowed,
a malformed field, an unsafe script, a run ID used with different fields, four
runs already in progress, or another run for the same stack and service.

- A run ID runs at most once, also after a restart. Repeating the same request
  returns the recorded result.
- Closing the connection does not stop a run; look its result up by run ID.
  Cancelling does: the helper kills the process group and reports whether every
  process ended. A cancelled run is unknown.
- A timeout kills the process group.
- When the host runs out of file descriptors or memory, the helper keeps its
  running scripts and tries to accept connections again, at most a second apart.
  A request may get no answer in that time; look its run ID up.
- Stopping or restarting the helper waits for running scripts, up to 15 minutes
  with the shipped unit. The socket is gone meanwhile, so nothing can be looked
  up or cancelled. To end the scripts instead of waiting, run
  `sudo systemctl kill --kill-whom=main brine-host-helper` while it is stopping.
- If the helper is killed outright, systemd with the shipped unit kills its
  script too and restarts the helper. Without that, the script may keep running,
  and the stack and service stay busy until it exits.

## Records

The helper keeps one small record per run ID in `state_dir/runs`, without script
output. It never deletes them, because a forgotten run ID could run again. After
10000 records it refuses every new run. Each operation is one run, so a nightly
save and remove for 20 services fills this in about eight months.

To make room, remove only old records. The helper's client never resends a
request by itself, so a run ID from months ago should not come back:

```sh
sudo systemctl stop brine-host-helper
sudo find /var/lib/brine-host-helper/runs -name '*.json' -mtime +90 -delete
sudo systemctl start brine-host-helper
```

A removed run ID is forgotten: looking it up finds nothing, and it can run
again. Don't remove the `locks` folder.
