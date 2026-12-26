# Stack files and variables

## Variables

Set values shared by all stacks under **Variables** (in Settings), and a stack's
own on its **Variables** tab; the stack's win. Read them in Pkl with Dill's helpers:

```pkl
import "dill:helpers" as dill

local port = dill.variable("PORT", 8080)
local domain = dill.required("APP_DOMAIN")
local level = dill.optional("LOG_LEVEL") ?? "info"
```

`variable` has a default, `required` fails when the variable is not set, and
`optional` is then null. Names are upper-case letters, digits and `_`, starting
with a letter. The **Variables** tab offers those a stack reads and nobody has
set.

**Variables are not secrets.** They are stored in plain files and can appear in
plans, output and container inspection. Use [secrets](secrets.md). Saving a
variable deploys nothing. Shared variables are visible to every stack, and their
values are [sent to every host](security.md#hosts) that runs one.

A value can be 16 KiB, and the variables of all stacks together 8 MiB. Past that
a save is refused and says so: remove or shorten some. Brine 0.39 and older read
only 1 MiB, so with more than that [go back](upgrading.md#go-back) with a copy.

## Files a stack binds

A workspace stack can hold plain files beside its Pkl files, such as
`nginx.conf`, and bind them with `./nginx.conf`. Add or upload them in the editor
(**+** beside the files); non-text files can be downloaded and replaced. A Git
stack takes them from the repository.

- Names: up to 8 folder levels, 255 bytes; no `..`, absolute paths or leading
  dots; no `meta.json` at the top. 128 files and 4 MiB per stack, including
  Pkl.
- Only files made in the editor are source. What a container writes beside them
  is never uploaded, edited or restored, and a [restore](source-history.md#restore)
  is refused where it would write over such a file.
- **Uploaded files are mode 0644 in 0755 folders**, so scripts lose the
  executable bit (run them through their interpreter), and keys belong in
  [secrets](secrets.md), not here. Links must be relative and stay inside the
  project.

## Relative bind mounts

A relative source such as `./data` resolves to a folder of the stack's own on the
target:

- Brine's own host: `<data-dir>/local-agent/stacks/<stack>/`
- a paired host: `<deploy-dir>/stacks/<stack>/`

On each deploy, before changing containers, Dill:

- copies the bound project files there, and restarts services that bind a changed
  one; a file you gave to another owner there keeps that owner;
- creates a missing **data folder** (a source not in the project, or an empty
  folder), mode 0755, and never fills or removes it;
- removes a file it put there that left the project, if unchanged since;
  otherwise keeps it and says why;
- refuses with `bind_conflict`, changing nothing, if a file there differs and the
  deploy did not write it. Move or delete the named files.

Absolute paths and named volumes are untouched. The review lists files, folders
and restarts, and warns when a missing file (say `nginx.conf`) would become an
empty folder.

**This data is not in Brine's backups** ([recovery](control-plane-recovery.md)).
Back it up like any container data. Deleting a stack leaves the folder.

A first deploy refused with `data_left_behind`, or "the bind mount … would move
from … to …", means data is in an old folder. Stop the containers, then move it
(`mv` for data, `cp -a` for a Git folder) to the new path named. The startup log
gives the command.

## Storage markers

An unmounted NAS leaves an empty folder, and a service would happily start on it.
Write a marker on the storage, readable by all:

```sh
printf nas-photos > /mnt/nas/photos/.dill-storage
```

and require it, on an absolute bind or a volume declaration:

```pkl
["/data"] = new BindMount {
  source = "/mnt/nas/photos"
  expect = new StorageMarker { id = "nas-photos" }
}
```

The review says **checked when deploying**. A missing or wrong marker declines
the deploy with `check_failed` before any container changes (images may be
pulled), and Git auto-deploy does not retry that commit. Start and restart check it
too, and after a reboot the app
[waits for its storage](reliability.md#storage-that-is-late-after-a-reboot). A copy
of the storage passes. A restore that empties the folder deletes the marker, so
exclude it.

On Podman, `expect` on a volume with a `device`, such as an NFS export, fails: Podman
reads one only while a running container has it mounted. Mount the storage on the
host and use a folder on it.
