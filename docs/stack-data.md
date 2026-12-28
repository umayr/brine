# Look into a stack's data

See what a stack's containers have stored, and download a file or a folder of it.
Nothing can be changed there.

## Turn it on

It is off at first. **Settings → Files** has:

- the switch, which adds the **Files** tab to stacks;
- the **largest download**, 1024 MiB at first;
- the **hosts** it is allowed on, none of them at first. A host needs
  [deploy access](security.md#hosts) and an agent that can do it.

Turning it on, adding a host or raising the limit takes your password. Only an owner
signed in with a browser sees the tab: never a token, an agent, a deployer or a
viewer. The settings are in `<data-dir>/files.json`, which backups leave out. If the
file cannot be read, everything is closed.

## What you can open

The tab lists the volumes and data folders that the stack's containers have mounted,
stopped containers included, and says which service has each one where. You cannot
type a path. Left out or closed:

- what is mounted from outside the stack's own data folder, such as the engine's
  socket, and secret files;
- volumes with another driver or with options, which can be any folder or another
  machine;
- a single mounted file: it is one of the [stack's files](stack-files.md).

**Files can hold secrets**, and one that an app writes to at that moment can be part
old and part new. To copy a database, use a [snapshot command](snapshots.md) or a
[scheduled backup](stack-backups.md).

## Listing, View and Download

- A folder shows its first 1,000 names. Names with characters that do not show are
  in quotes, with escapes.
- A link is shown with where it points and is never followed.
- **View** shows a text of up to 256 KiB. **Download** sends a file as it is, and a
  folder as a `.tar` with links as links and without sockets and devices.
- A file over the limit is refused. A folder is only known to be too large once that
  much was sent: the download then fails in your browser, as does any that ends
  early. Delete what it left.
- A host does one listing or download at a time. Another waits ten seconds and is
  then refused, and one where nothing moves for a minute is ended.

Each view and download is in the [audit log](audit-log.md) with its path. How it is
read is under [Security](security.md#files-of-a-stack).
