# Audit log

Brine records every state-changing request (POST, PUT, PATCH, DELETE) in a bounded, append-only log. It is always on.

## What is recorded

One JSON line per request: `time`, `actor` (account name, or `anonymous`), `via` (cookie, bearer, scoped, member, none), `action` (a stable name such as `stack.deploy`), `object` (stack, container, snippet or webhook id from the route), `result`, `status`, `request_id` (only a short `X-Request-Id` token) and `remote` (peer address, not forwarded headers).

`result` describes the HTTP outcome, not the operation: `accepted` (2xx/3xx), `refused` (401, 403, 429: sign-in, CSRF, role), `invalid` (other 4xx), `error` (5xx). An accepted deploy can still have failed; read the stack's own result. The entry is written when the request finishes.

Never recorded: request bodies, form fields, variable values, secrets, tokens, cookies, query strings or file contents. A failed sign-in is recorded as `anonymous` without the submitted name.

Actions come from an explicit route table (`internal/audit/routes.go`). A test fails when a registered state-changing route has no entry. Requests to unknown paths are recorded as `request.unmatched`.

## Storage and limits

`<data-dir>/audit/audit.jsonl`, mode 0600 in a 0700 directory (`--audit-dir` moves it). The default limit is 4 MiB (`--audit-max-bytes`, 64 KiB to 256 MiB). Each append is fsynced.

- At 90% the Settings page and the Needs attention queue warn.
- At the limit new entries are **not recorded**; requests are never blocked and nothing is deleted. Export the file, then archive or move it on the host.
- Unauthenticated entries are rate limited and may use at most half the limit, so they cannot fill the log.
- A missing log is empty. An unreadable, non-private, damaged or half-written log is **unavailable**: the page says so, export is refused, the attention queue raises it, and Brine does not append to it. Operations continue.

The log is copied into backups under its own lock.

## Reading it

Settings, Audit log (owner browser session or owner API token; members and scoped keys are refused). Newest first, 100 rows per page, filter by actor, action or object (Enter searches the whole log), exact times on hover. `GET /settings/audit/export` downloads the JSON lines.
