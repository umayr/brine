---
title: Read the audit log
description: See who changed what in Brine, and export the record.
---

See who changed what in Brine, and export the record.

## Find an entry

1. As an owner, open **Settings → Audit log**.
2. Use **Filter log**: person, action, object, stack, revision or the host's whole name.
3. Open an entry to see all of it, including the address it came from.
4. Press **Export** to save the log as JSON lines.

![Audit log with one entry open](shot:audit)

## Read the result

An entry says what was asked, not how it ended. A deploy that was **Accepted** can still fail; **Activity** shows the result.

| You see | It means |
|---|---|
| **Accepted** | Brine took the request |
| **Refused**, **Invalid** or **Error** | Brine did not allow it, could not use it or failed |
| **Started**, with no other result | It may have been cut off, such as by a crash |
| **Sign in**, then a **Confirm second factor** that did not succeed | Someone **knows the password**. If it was not you, change it |
| **Agent call** | A [coding agent](/automation/coding-agents/) called Brine. Alike reads are counted once an hour |

## Keep enough of it

:::caution
The log holds 4 MiB each for owners, deployers, viewers and agents, then **drops the oldest entries**. Export regularly if you must keep them.
:::

To keep more, set `--audit-max-bytes`, from 64 KiB to 32 MiB.

<details>
<summary>What is recorded, and where</summary>

Every request that changes something is recorded, refused ones too. It is always on. Request contents, variables, secrets, codes, tokens, cookies and files never are.

The log is in `audit/` in the data folder, or where `--audit-dir` says. Owners, deployers, viewers and agents each have their own journal, so one cannot push out another's entries. Brine's [own backups](/backups/brine/) include the log.

</details>

<details>
<summary>A script exports the log, or an account is refused</summary>

A script reads `GET /settings/audit/export` with the API token.

Refused and failed requests of anyone below owner are limited in rate. An account that sends too many gets an error until Brine can record it again.

</details>

<details>
<summary>The page warns about the log</summary>

| You see | Do |
|---|---|
| **Cannot record** | Free disk space and check the folder's permissions. Operations continue |
| **Audit log not readable** | Look at the audit folder. Nothing was deleted. Operations continue, and may not be recorded |
| **An entry was set aside** | Nothing. A crash or full disk left one entry half written |
| **not recorded** or **over the limit** | Some entries are missing since Brine started |

</details>
