# Host helper

The helper runs a service's save, restore and remove commands on the host, for
owners who need the host itself (ZFS or LVM snapshots, an existing backup script)
rather than a container.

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

- A name is up to 63 lower-case letters, digits, `.`, `_` and `-`, starting with
  a letter or digit.
- `path` is absolute. `args` are fixed. `timeout` is required, at most `24h`.
- Leave `stacks` out to allow every stack.
- Set `starts_services` for a script that leaves a service running; see
  [Scripts that start services](#scripts-that-start-services).
- Set `allow_remove` for a script that can delete what it saved; see
  [Removing saved data](#removing-saved-data).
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

### Connecting Brine to the helper

It is off unless you set it, on each host that should run scripts:

- **A paired host:** add `-v /run/brine-host-helper:/run/brine-host-helper:ro`
  to the agent's `docker run` or `podman run` command, before `--entrypoint`,
  and `--host-helper-socket /run/brine-host-helper/helper.sock` at its end. The
  command that Brine creates includes neither, so add both again after **Edit**.
- **The machine Brine runs on:** start Brine with
  `--host-helper-socket /run/brine-host-helper/helper.sock`, with the same mount
  if Brine runs in a container.

Mount the folder, not the socket, so that a restarted helper is still reachable.
Mount it read-only: the socket still works, and the container can't replace or
change anything in it.

Then name a listed command in a service:

```pkl
snapshot = new HostSnapshot { host = "zfs-data"; keep { count = 5 } }
```

`keep` needs a `count` or an `age`. It marks older saves as expired, and deletes
nothing by itself.

When an update changes that service's image, Dill stops the service, runs
`save`, and only then replaces the container. `saveWhile = "running"` leaves it
running instead. An update is refused before anything changes if the helper is
missing, cannot be asked, or does not allow the name for the stack. A save that
fails or times out stops the update with the old container started again. If it
cannot be shown that the script has stopped, for example because the helper is
gone, the service stays down, the outcome is unknown and the stack is blocked
until you check the host and acknowledge the request. The agent's log says why a
name was not allowed.

The review lists each save before you approve it, and lets you leave one out for
that request only. See [saved data](hosts.md#saved-data) for that and for
restoring.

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
| `BRINE_STACK` | letters, digits, `-`, `_`, `.`; starts with a letter or digit; up to 255 |
| `BRINE_SERVICE` | the same as `BRINE_STACK` |
| `BRINE_NAME` | the configured name |
| `BRINE_RUN_ID` | lower-case letters, digits, `-` |

Exit 0 means success. Make each operation safe to reason about after a failure:
a script can be stopped at any point. The umask is `022`, so set `umask 077`
before writing a backup that others must not read.

Everything the script prints goes to the helper's own log
(`journalctl -u brine-host-helper`), up to 64 KiB per run, and never to Brine.
It may contain secrets.

Don't leave processes running: whatever is left in the script's process group is
killed, and the run has no result. The helper can't see a process that both
leaves the group (`setsid`, a daemon) and closes the descriptors it inherited, or
work handed to another service (`systemctl start --no-block`, `docker exec -d`).
Wait for such work in the script, or a run is reported as succeeded or stopped
before it is done.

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

**A marked script can't restore or remove.** The helper turns both down for it: a
service left running on restored data would be a second writer, and one left
running after a remove could still use what was deleted. Give a restore or
remove that starts nothing its own unmarked name.

When such a script exits by itself, the helper takes what it left **outside its
process group** for a service: the exit code decides succeeded or failed, and the
stack and service are free for the next run. Only mark a script that waits for
all of its own work, because the helper can no longer tell a background worker
that left the group (`setsid`) from a service. A later run doesn't wait for the
services either, so start them in a way that can't make a second copy, such as
`systemctl start` or a named container.

The rest stays as for any script:

- A process still in the script's process group (a plain `command &`) is killed,
  and the run has no result. A service must leave the group, as containers do.
- A service must not keep the script's output: redirect it, or the run has no
  result.
- A script that times out, is cancelled or is ended by a signal is unknown, and
  the stack and service stay busy, while anything it started holds the
  descriptors. Stop that service to free them; the run is then stopped. The same
  holds if the helper is killed during the run.

Start services that aren't containers with `systemctl`: anything else left in
the helper's unit is killed when the helper stops.

### Removing saved data

A script is asked to delete [expired
snapshots](snapshots.md#deleting-expired-snapshots) only when **both** agree:

- the recipe has `remove = true` in its `HostSnapshot`;
- the helper's configuration has `"allow_remove": true` for that name. It is off
  by default.

```pkl
snapshot = new HostSnapshot { host = "zfs-data"; remove = true; keep { count = 5 } }
```

```json
"zfs-data": {
  "path": "/usr/local/libexec/brine/zfs-data.sh",
  "args": ["tank/apps/immich"],
  "timeout": "5m",
  "allow_remove": true
}
```

Without `allow_remove` the helper turns the request down before the script
starts. Before you set it, check that the script reads `BRINE_OPERATION`: one
that ignores it would run its save again. A script should refuse an operation it
doesn't know, as the example below does.

For `remove`, exit 0 only when nothing of `BRINE_SNAPSHOT_ID` is left, also when
it was already gone, and touch nothing else. Restart the helper after changing
the configuration.

A helper of v0.20.0 or older can't remove: it turns the request down, nothing is
deleted, and saves and restores go on as before. Install the new helper and
restart it before you add `allow_remove`: an older one doesn't start with it.

## Example: ZFS

```sh
#!/bin/sh
set -eu
dataset=$1 # fixed in the configuration
# ":" can't occur in the values, so two services never share a name.
snapshot="$dataset@brine:$BRINE_STACK:$BRINE_SERVICE:${BRINE_SNAPSHOT_ID:?}"

case "$BRINE_OPERATION" in
  save)    zfs snapshot "$snapshot" ;;
  # Copy the files back. A restore takes a safety copy first, which is a newer
  # snapshot, so "zfs rollback" would refuse, or with -r destroy it.
  restore)
    dir=$(zfs get -H -o value mountpoint "$dataset")
    from="$dir/.zfs/snapshot/${snapshot#*@}"
    test -d "$from"
    rsync -aHAX --delete "$from/" "$dir/"
    ;;
  remove)
    # Fails if the pool can't be read, so that it never passes for "gone".
    all=$(zfs list -H -o name -t snapshot -d 1 "$dataset")
    if printf '%s\n' "$all" | grep -Fqx -- "$snapshot"; then zfs destroy "$snapshot"; fi
    ;;
  *)       exit 64 ;;
esac
```

The restore needs `rsync` and a dataset with a mount point, and covers that
dataset only, not the ones below it. A snapshot of a running database is only crash-consistent. ZFS limits a snapshot
name to 255 bytes, so very long stack and service names make the run fail.

## Results

A run is in one of these states. All but the last two may have changed data.

- **succeeded**: the script exited 0 and left nothing running, other than the
  services of a script marked `starts_services`.
- **failed**: it exited with another code.
- **stopped**: there is no result (it timed out, was cancelled, was ended by a
  signal, left processes that were killed, or the helper stopped), but every
  process of the run has ended. Check the data.
- **unknown**: anything that isn't certain. Processes may be left, or the answer
  was lost. Check the host.
- **running**: still running.
- **not_started**: the script never ran, and this run ID never will. The helper
  turned it down and recorded that, or a cancel arrived before the script
  started. The log says why.

A run is turned down for an unlisted name, a stack or operation that isn't
allowed, an unsafe script, four runs already in progress, or another run for the
same stack and service. When that can't be recorded (a full record folder or
disk), for a malformed request and for a run ID used with different fields, the
request is **refused** instead: an error, with nothing recorded.

- A run ID runs at most once, also after a restart. Repeating the same request
  returns where it stands.
- Looking up a run ID with no record is an error.
- Closing the connection does not stop a run; look its result up by run ID.
  Cancelling does: the helper kills the process group. Cancelling again, also
  long afterwards, is safe. A cancel that can't be recorded is an error.
- An unknown run becomes stopped when it is looked up or cancelled and the helper
  can prove that its processes are gone: nothing holds the lock of its stack and
  service, and its process group is empty. It stays unknown when a process left
  the group and kept the script's output but not the descriptors.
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
10000 records it refuses every new run and cancel. Each operation is one run,
runs that were turned down (`not_started`) count too, so a nightly save and
remove for 20 services fills this in about eight months or sooner.

To make room, prune old records. It is safe while the helper runs, which uses
the room without a restart. The helper never prunes by itself.

```sh
sudo brine-host-helper prune --older-than 90d
```

Run it as the helper's user; for a rootless helper, without `sudo` and with
`--config ~/.config/brine/host-helper.json`. The age is in days (`90d`) or hours
(`36h`), counted from when the record was last written.

It removes only settled runs: `succeeded`, `failed`, `stopped` and
`not_started`. A `running` or `unknown` record is always kept; an unknown one
can be removed after a lookup or cancel has turned it into `stopped`. A record
that can't be read is kept and reported, and the command then exits with 1.

A removed run ID is forgotten: looking it up finds nothing, it can run again,
and cancelling it answers `not_started` although it may have run. That answer is
then imprecise but not unsafe, because every process of the run had ended. Brine
asks again only about a run it never got a settled answer for, so keep records
long enough for that answer to arrive. Don't delete record files by hand, and
don't remove the `locks` folder.
