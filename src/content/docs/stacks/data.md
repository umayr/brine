---
title: Browse stored files
description: Look into a stack's volumes and data folders and download files from them.
---

See what an app has stored, and download it. You cannot change anything.

## Turn it on

It is off by default.

:::caution
Stored files can hold passwords and keys. Only an owner signed in with a browser can open them, never an API token or an agent.
:::

1. Open **Settings → Files** and switch on **Open stacks' files**.
2. Tick the **Hosts**. A host needs [deploy access](/hosts/add/) and a current agent.
3. Enter your password and save.

## Download files

Open the stack's **Files** tab. It lists the volumes and data folders that its containers mount.

| Press | You get |
|---|---|
| A folder's name | The first 1,000 entries |
| **View** | A text file up to 256 KiB |
| **Download** | A file as it is, or a folder as a `.tar` |

A file written during the download can be part old and part new. To copy a database, use a [saved copy before updates](/backups/data/) or a [daily backup](/backups/daily/).

Every view and download is in the [audit log](/access/audit/).

<details>
<summary>Something is missing from the list or the download</summary>

These are not shown:

- Anything mounted from outside the stack's own data folder, such as the engine's socket, and secret files.
- Volumes with another driver or with options, such as NFS.
- A single mounted file. It is one of the [stack's files](/stacks/variables/).

A link is shown with where it points and is never followed. In a `.tar`, links stay links, and sockets and device files are left out.

</details>

<details>
<summary>A download fails or is refused</summary>

A file over the limit is refused. Change **Largest download** in **Settings → Files** if 1024 MiB is too small.

A folder is only known to be too large after that much was sent, so the download fails in your browser. The same happens if it ends early. Delete what is left of it.

A host does one listing or download at a time. Another waits ten seconds and is then refused. One that stalls for a minute is ended.

</details>

<details>
<summary>You restored Brine from a backup</summary>

[Brine's backup](/backups/brine/) leaves out these settings. Turn file browsing on again.

</details>
