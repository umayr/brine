# Audit log

Brine records every state-changing request (POST, PUT, PATCH, DELETE), refused
ones included. The one exception is the editor's
[check while typing](editor.md#checks): an accepted one is not recorded. It is always on. Read and export it under **Settings → Audit log**
(owner session or API token; `GET /settings/audit/export` gives JSON lines).
For the owner, **Activity** links it as **Changes to Brine**.
Filter by actor, action, object, host, stack or revision; an entry opens to all
that was recorded. For a host, type its whole name or its ID; a removed host has
only its ID.

The page says each action in the words of its button and names what it was for,
such as **Deploy** and the stack. That is what was asked: an accepted deploy can
still fail, and **Activity** says how it ended. A host is shown by what it is
called now, and by its ID once it is removed. The opened entry has the recorded
`action`, which the filter finds; the export and the API have only the recorded
values.

## Fields

`time`, `actor` (user or `anonymous`), `via` (cookie, bearer, key, none),
`action` (such as `stack.deploy`), `object`, `host` (`local` for Brine's own host),
`stack`, `stack_id`, `revision`, `options`, `volumes`, `result`, `status`,
`request_id`, `remote` and `op`.

- `stack` is the name at that time, and `stack_id` the ID of the stack that had
  it, which tells it from a later stack of the name.
- `revision` is the Git commit, or `sha256:` of the uploaded archive.
- `options` holds only fixed words, such as `emergency`, `force`, `kept`,
  `private-network` (an [alert destination](alerts.md)) and `delete data`;
  `volumes` names what a data-deleting teardown was sent to delete (not whether
  it did; see History).
- `remote` is the direct peer, or behind a
  [trusted proxy](security.md#sign-in) the address it gives.
<<<<<<< HEAD
- A deploy is `stack.deploy`. So is sending any reviewed plan: when it is not a
  deploy, `options` of its result says what it is, such as `stop`.
=======
- A deploy is `stack.deploy`. So is sending any reviewed plan: when it is not a deploy, `options` of its result says what it
  is, such as `stop`.
>>>>>>> origin/main
- Creating a stack names it in `stack`, and creating a group its ID in `object`.
- Removing [unused images](containers.md#disk-usage) is `image.remove_unused`;
  `object` is how many were removed and their size. The names are on the disk
  usage view (and in `<data-dir>/host-deploys/.image-removals/`, the last 50).
- [Shared networks](containers.md#shared-networks) are `network.create` and
  `network.remove`; `object` is the name.
- A [move](moving-a-stack.md#with-brine) has an entry for each request of a person
  (`stack.move.start`, `.cancel`, `.continue`, `.return`, `.unmark`) and one for how
  each step ended, such as `stack.move.copy`, in the name of whoever started it.
  `op` is the move, and `options` the reason's word if it stopped.
- A person's token is `token:<name> (sso:<handle>)`.
- Looking into a [stack's data](stack-data.md) is `stack.data.list`,
  `stack.data.view` or `stack.data.download`. A view and a download have an entry
  each, with the path in `object`. Of listings of one stack, the first has one at
  once, and those of the next hour share one whose `count` is how many they were.
- An agent's call, by API or MCP, is `agent.call`, reads included, with the
  token, the tool and the stack. What it sent and was answered is not recorded.
  Reads, checks and plans that are alike leave one entry an hour: the first at
  once, then one whose `count` is how many followed. Saving and discarding a
  draft, refusals and failures have an entry each.
- A sign-in with a [second factor](sign-in.md#a-second-factor) leaves two entries:
  `auth.login` for the password and `auth.factor`, whose `object` is the kind of
  factor used, or what was wrong. Someone who fails there **knows the password**:
  change it if it was not you. Changes are `second-factor.update`, and
  `second-factor.reset` for the command on the host. A code is never recorded.
- A sign-out that ended no session is not recorded.
- `result` is the **HTTP** outcome, not the operation's: `accepted` (2xx/3xx),
  `refused` (401, 403, 429), `invalid` (other 4xx), `error` (5xx). An accepted
  deploy can still fail.

Operations that start work also write a `started` entry, with the same `op`,
before running, so a crash leaves a record. The page leaves it out once the
result of that `op` is recorded, so **Started** there is one with no result; the
export has both. Webhook deliveries are
`webhook.ingress`; only verified ones are attributed to `webhook`.

**Never recorded:** bodies, form fields, variables, secrets, codes, tokens, cookies,
query strings (beyond the host and options above) or file contents.

## Storage

`<data-dir>/audit/`, mode 0600 files in a 0700 folder (`--audit-dir`), with
four journals of two files each:

| Files | Holds |
|---|---|
| `audit.jsonl`, `audit.jsonl.1` | The owner, webhooks, sign-ins and refusals of strangers |
| `audit-deployer.jsonl`, `.1` | Deployers and their tokens |
| `audit-viewer.jsonl`, `.1` | Viewers and their tokens |
| `audit-agent.jsonl`, `.1` | [Agents'](security.md#agents) tokens |

The page and the export show them as one list by time. Each journal keeps up to
4 MiB (`--audit-max-bytes`, 64 KiB to 32 MiB), so up to 16 MiB in all. Every
entry is flushed to disk before the request is answered.

- At half its limit a journal's current file replaces the older one, **dropping
  its oldest entries**. A flood by one role pushes out nothing of another.
- An action that was allowed and did not fail is always recorded. Below owner,
  one account's refusals and failed requests are rate limited together (20, then
  one every 3 seconds) and those left out are counted. A request that starts an
  operation and was let run keeps its entries; past the limit the account is
  answered 429 and starts nothing until it may be recorded again. Requests that
  succeed are not limited.
- Anonymous refusals and webhook deliveries are rate limited and use at most half
  of each file.
- A torn last line after a crash or full disk is skipped, noted with
  `audit.recovered`, and recording continues.
- A failed write shows **Cannot record** and Needs attention, and is retried.
- A missing log is empty. An unreadable, non-private or damaged one is
  **unavailable**: export is refused and nothing is appended; operations
  continue.

Backups include both files of a journal as one.
