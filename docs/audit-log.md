# Audit log

Brine records every state-changing request (POST, PUT, PATCH, DELETE) in a bounded, append-only log. It is always on.

## What is recorded

One JSON line per request: `time`, `actor` (account name, or `anonymous`), `via` (cookie, bearer, scoped, member, none), `action` (a stable name such as `stack.deploy`), `object` (stack, container, snippet or webhook id from the route), `result`, `status`, `request_id` (only a short `X-Request-Id` token) and `remote` and, for operations that start work, `op`.

`remote` is the direct TCP peer, never a forwarded header. Behind a reverse proxy it is the proxy's address.

`result` describes the HTTP outcome, not the operation: `accepted` (2xx/3xx), `refused` (401, 403, 429: sign-in, CSRF, role), `invalid` (other 4xx), `error` (5xx). An accepted deploy can still have failed; read the stack's own result. Entries are written when the request finishes. Requests that start an operation (stack deploy, down, stop, start, restart, teardown, delete, restore, Git pull and push, container start/stop/restart, backup run, remote deployment, fence and Git settings, webhook redelivery) also write a `started` entry, with the same `op`, as soon as the request is authenticated and before the handler runs, so a crash mid-operation still leaves a record. Refused requests write only the result entry.

Host changes are recorded as `host.join.create` (object: the host name the owner typed; never the command, its code or the address given) and `host.revoke` (object: the host id). Their routes are listed in `internal/audit/routes_hosts.go`. A handler can name an object that no route parameter carries with `audit.NoteObject`; it is for values safe to keep in the log.

Also recorded: webhook trigger deliveries as `webhook.ingress` (trigger id, result and peer only; never the payload, headers or signature). Only a delivery that was verified and accepted (202) is attributed to `webhook` and never throttled; a failed one is anonymous, refused and rate limited, and exports of the log as `audit.export`.

Never recorded: request bodies, form fields, variable values, secrets, tokens, cookies, query strings or file contents. A failed sign-in is recorded as `anonymous` without the submitted name.

Paths are canonicalised (`//`, `.`, `..` and a trailing slash are resolved, as the router does) before the route is looked up, so every spelling of a route is audited as that route. Actions come from an explicit route table (`internal/audit/routes.go`). A test fails when a registered state-changing route has no entry. Requests to unknown paths are recorded as `request.unmatched`.

## Storage and limits

`<data-dir>/audit/audit.jsonl`, mode 0600 in a 0700 directory (`--audit-dir` moves it). The default limit is 4 MiB (`--audit-max-bytes`, 64 KiB to 32 MiB). Each append is fsynced, so every state-changing request pays one disk flush; that is the price of not losing a record in a crash. The flush happens under the append lock, so concurrent state-changing requests record one at a time; there is no asynchronous queue, by design, so an entry is on disk before the request is answered.

- At 90% the Settings page and the Needs attention queue warn.
- At the limit new entries are **not recorded**; requests are never blocked and nothing is deleted. Export the file, then archive or move it on the host.
- Entries with no authenticated actor (anonymous refusals, webhook deliveries) are rate limited and may use at most half the limit, so they cannot fill the log.
- A final line cut off by a crash or a full disk is a torn tail. It does not stop recording: the next append terminates it, writes an `audit.recovered` entry and continues. The fragment stays in the file and is skipped when reading; nothing is deleted.
- The dropped and rate-limited counts shown on the page are kept in memory and reset when Brine restarts.
- A failed write (full disk, permissions) is reported on its own as "Cannot record" on the page and in Needs attention; it does not make the log unavailable, and recording is retried with the next request.
- A missing log is empty. An unreadable, non-private, damaged or half-written log is **unavailable**: the page says so, export is refused, the attention queue raises it, and Brine does not append to it. Operations continue.

Reading, exporting and backing up read a snapshot of the append-only file and never block recording. The log is copied into backups as of one append boundary.

## Reading it

Settings, Audit log (owner browser session or owner API token; members and scoped keys are refused). Newest first, 100 rows per page, filter by actor, action or object (Enter searches the whole log), exact times on hover. `GET /settings/audit/export` downloads the JSON lines.
