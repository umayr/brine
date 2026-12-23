# Known limits for a homelab

Each entry says what you see, why, and what to do. These were checked against the code. Entries marked **may** depend on how Docker or Podman behaves on your host and are not confirmed on a real engine.

See also: [hosts](hosts.md), [snapshots](snapshots.md), [stack backups](stack-backups.md) and [Brine's own backup](control-plane-recovery.md).

## Another tool prunes what Dill keeps

- **You see:** a snapshot restore is refused with "the image of this data is no longer on the engine". Going back to an earlier version shows Dill's refusal. A state marker volume may vanish (**may**).
- **Why:** Dill keeps old images, snapshot images, set-aside containers and a state marker volume on the engine, and a prune can remove them (**may**).
- **Do:** do not run `docker system prune -a`, `docker container prune` or `docker volume prune` on a Dill host. A pruned image does not come back. A marker volume comes back the next time the agent opens its state folder or a deploy starts.

## A clock far ahead expires snapshots

- **You see:** after a deploy, snapshots that are still stored are listed as expired. A removal review lists them under **Expired snapshots** with "Deletes saved data".
- **Why:** a snapshot counts as expired when its age, by the host clock, is past its keep age. A clock weeks ahead makes new snapshots look old.
- **Do:** fix the host clock before the next deploy. Automatic deploys delete expired snapshots [without a review](snapshots.md#deleting-expired-snapshots), after they succeed; a reviewed deploy deletes them unless you untick it. A deploy deletes at most ten and it cannot be undone. The newest snapshot of each kind is never removed. Read the list before you confirm.

## SELinux blocks bind mounts (**may**)

- **You see:** on Fedora or RHEL with SELinux enforcing, a container gets "permission denied" on a bind-mounted folder.
- **Why:** a recipe's bind mount has no relabel option, and Compose's `:z` and `:Z` labels are rejected.
- **Do:** label the host folder yourself before deploying, for example `sudo chcon -R -t container_file_t /srv/app`. To keep the label across relabels, run `sudo semanage fcontext -a -t container_file_t '/srv/app(/.*)?'`, then `sudo restorecon -R /srv/app`.

## Moving the engine socket breaks triggers and backups

- **You see:** a backup schedule shows "Backup schedule is for another target". Saved triggers stop matching.
- **Why:** a local target's identity is built from the engine name and the socket path.
- **Do:** start Brine with the old socket path. Otherwise, save each backup schedule and trigger again.

## A full disk stops a deploy

- **You see:** the run reports "request journal unavailable; inspection required". Acknowledging it fails too.
- **Why:** Dill cannot write its request journal, so the outcome may be unknown.
- **Do:** free space first. Then check on the engine what is running before you acknowledge the run.

## A stack created with the clock ahead cannot be applied

- **You see:** Plan works, but Apply says "the request was already sent or no longer exists".
- **Why:** a review made before the stack's creation time counts as a review of a deleted stack with the same name.
- **Do:** wait until the clock passes the time the stack was created, then plan again. Or create the stack again now that the clock is right.

## A reinstalled engine or restored Brine data forgets snapshots (**may**)

- **You see:** the stack's snapshot list is empty and earlier "data unknown" warnings are gone, though the archive files are still on disk.
- **Why:** snapshot records belong to the engine's ID, and a new engine has a new ID.
- **Do:** keep the old state folder. Check by hand what runs and what data exists before you deploy. Restore a Brine snapshot on one machine only; see [control-plane recovery](control-plane-recovery.md).

## Docker's live-restore can cut the agent off (**may**)

- **You see:** after Docker restarts, the host shows "Engine unavailable" although Docker is running.
- **Why:** the Docker join command mounts the socket file, not its folder. A restarted daemon makes a new socket, and the agent may still hold the old one.
- **Do:** run `docker restart brine-agent`. The Podman join command mounts the folder instead, which avoids this.
