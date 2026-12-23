# Audit log

Brine records every state-changing request (POST, PUT, PATCH, DELETE), refused
ones included. It is always on. Read and export it under **Settings → Audit log**
(owner session or API token; `GET /settings/audit/export` gives JSON lines).
Filter by actor, action, object, host, stack or revision.

## Fields

`time`, `actor` (user or `anonymous`), `via` (cookie, bearer, key, none),
`action` (such as `stack.deploy`), `object`, `host` (`local` for this machine),
`stack`, `revision`, `options`, `volumes`, `result`, `status`, `request_id`,
`remote` and `op`.

- `revision` is the Git commit, or `sha256:` of the uploaded archive.
- `options` holds only fixed words, such as `emergency`, `force`, `kept` and
  `delete data`;
  `volumes` names what a data-deleting teardown was sent to delete (not whether
  it did; see History).
- `remote` is the direct peer, or behind a
  [trusted proxy](security.md#sign-in) the address it gives.
- A person's token is `token:<name> (sso:<handle>)`. Entries of deployers and
  viewers have `as deployer` or `as viewer` among their `options`.
- A sign-out that ended no session is not recorded.
- `result` is the **HTTP** outcome, not the operation's: `accepted` (2xx/3xx),
  `refused` (401, 403, 429), `invalid` (other 4xx), `error` (5xx). An accepted
  deploy can still fail.

Operations that start work also write a `started` entry, with the same `op`,
before running, so a crash leaves a record. Webhook deliveries are
`webhook.ingress`; only verified ones are attributed to `webhook`.

**Never recorded:** bodies, form fields, variables, secrets, tokens, cookies,
query strings (beyond the host and options above) or file contents.

## Storage

`<data-dir>/audit/audit.jsonl` plus one older `audit.jsonl.1`, mode 0600 in a
0700 folder (`--audit-dir`). Together 4 MiB (`--audit-max-bytes`, 64 KiB to
32 MiB). Every entry is flushed to disk before the request is answered.

- At half the limit the current file replaces the older one, **dropping the
  oldest entries**.
- Anonymous refusals and webhook deliveries are rate limited and use at most half
  of each file. Deployers' entries use at most a quarter and viewers' a tenth;
  what is over is not recorded. Refusals of a deployer or viewer are rate limited
  for each account.
- A torn last line after a crash or full disk is skipped, noted with
  `audit.recovered`, and recording continues.
- A failed write shows **Cannot record** and Needs attention, and is retried.
- A missing log is empty. An unreadable, non-private or damaged one is
  **unavailable**: export is refused and nothing is appended; operations
  continue.

Backups include both files as one `audit.jsonl`.
