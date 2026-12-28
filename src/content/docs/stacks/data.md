---
title: Browse stored files
description: Look into a stack's volumes and data folders and download files from them.
---

See what an app has stored, and download a file or a folder. You cannot change anything there.

## Turn it on

It is off by default. Under **Settings → Files**:

1. Switch on **Open stacks' files**.
2. Tick the **Hosts** it works on. A host needs [deploy access](/hosts/add/) and a current agent.
3. Change **Largest download** if 1024 MiB is too small.
4. Enter your password and save.

:::caution
Stored files can hold passwords and keys. Only an owner signed in with a browser can open them, never an API token or an agent.
:::

## Open and download

Open the stack's **Files** tab. It lists the volumes and data folders that its containers mount, stopped ones too, and which service has each one. You cannot type a path.

| Action | What you get |
|---|---|
| Folder name | The first 1,000 entries |
| **View** | A text file up to 256 KiB |
| **Download** | A file as it is, or a folder as a `.tar` |

A link is shown with where it points and is never followed. In a `.tar`, links stay links, and sockets and device files are left out.

Every view and download is in the [audit log](/access/audit/) with its path.

## What is not shown

- Anything mounted from outside the stack's own data folder, such as the engine's socket, and secret files.
- Volumes with another driver or with options, such as NFS.
- A single mounted file. It is one of the [stack's files](/stacks/variables/).

## When a download fails

A file over the limit is refused. A folder is only known to be too large after that much was sent, so the download fails in your browser. The same happens if it ends early. Delete what is left of it.

A host does one listing or download at a time. Another waits ten seconds and is then refused. One that stalls for a minute is ended.

A file that an app writes while you download it can be part old and part new. To copy a database, use a [saved copy before updates](/backups/data/) or a [daily backup](/backups/daily/) instead.

The settings are in a file that [Brine's backup](/backups/brine/) leaves out, so turn this on again after you restore Brine.
