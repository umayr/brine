---
title: Audit log
description: See who changed what in Brine, and export the record.
---

The audit log records every request that changes something, refused ones too. It
is always on. Owners read it under **Settings → Audit log**.

![Audit log with one entry open](shot:audit)

**Filter log** finds by person, action, object, stack, revision or host (type the
host's whole name). Open an entry for
all that was recorded, including the address it came from. **Export** saves JSON
lines; a script can read `GET /settings/audit/export` with the API token.

## Read it

An entry says what was asked, not how it ended. A deploy that was **Accepted** can
still fail. **Activity** shows the result.

| You see | It means |
|---|---|
| **Accepted** | Brine took the request |
| **Started**, with no other result | It may have been cut off, such as by a crash |
| `auth.login`, then `auth.factor` that failed | Someone **knows the password**. If it was not you, change it |
| `agent.call` | A [coding agent](/automation/coding-agents/) called Brine. Alike reads are counted once an hour |

It never records request contents, variables, secrets, codes, tokens, cookies or
files.

## How much is kept

The log is in `audit/` in the data folder, or `--audit-dir`. Owners, deployers,
viewers and agents each have their own journal, so one cannot push out another's
entries.

Each journal holds up to 4 MiB (`--audit-max-bytes`, 64 KiB to 32 MiB). When it
is full, **the oldest entries are dropped**. Export regularly if you must keep
them. Brine's [own backups](/backups/brine/) include the log.

Refused requests and failures are limited in rate. An account that sends too many
is answered with an error until it can be recorded again.

## If something is wrong

| You see | Do |
|---|---|
| **Cannot record** | Free disk space and check the folder's permissions. Operations continue |
| **Audit log not readable** | Look at the audit folder. Nothing was deleted, and nothing is added until you fix it |
| **An entry was set aside** | Nothing. A crash or full disk left one entry half written |
| **not recorded** or **over the limit** | Some entries are missing since Brine started |
