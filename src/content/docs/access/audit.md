---
title: Audit log
description: See who changed what in Brine, and export the record.
---

The audit log records every request that changes something, refused ones too. It
is always on. Owners read it under **Settings → Audit log**.

![Audit log with one entry open](shot:audit)

**Filter log** finds by person, action, object, stack, revision or host (type the
host's whole name). Open an entry to see all that was recorded, including the
address it came from. **Export** saves the log as JSON lines. A script can read
`GET /settings/audit/export` with the API token.

## Read it

An entry says what was asked, not how it ended. A deploy that was **Accepted** can
still fail. **Activity** shows the result.

| You see | It means |
|---|---|
| **Accepted** | Brine took the request |
| **Refused**, **Invalid** or **Error** | Brine did not allow it, could not use it or failed |
| **Started**, with no other result | It may have been cut off, such as by a crash |
| **Sign in**, then a **Confirm second factor** that did not succeed | Someone **knows the password**. If it was not you, change it |
| **Agent call** | A [coding agent](/automation/coding-agents/) called Brine. Alike reads are counted once an hour |

It never records request contents, variables, secrets, codes, tokens, cookies or
files.

## How much is kept

The log is in `audit/` in the data folder, or where `--audit-dir` says. Owners,
deployers, viewers and agents each have their own journal, so one cannot push out
another's entries.

:::caution
Each journal holds up to 4 MiB, and **the oldest entries are dropped** when it is
full. Export regularly if you must keep them.
:::

Change the size with `--audit-max-bytes`, from 64 KiB to 32 MiB. Brine's
[own backups](/backups/brine/) include the log.

Refused and failed requests of anyone below owner are limited in rate. An account
that sends too many gets an error until Brine can record it again.

## If something is wrong

| You see | Do |
|---|---|
| **Cannot record** | Free disk space and check the folder's permissions. Operations continue |
| **Audit log not readable** | Look at the audit folder. Nothing was deleted. Operations continue, and may not be recorded |
| **An entry was set aside** | Nothing. A crash or full disk left one entry half written |
| **not recorded** or **over the limit** | Some entries are missing since Brine started |
