# Stack source archive storage

The encrypted storage behind Brine's [stack source archive](../../docs/source-history.md), which also describes capacity limits and behavior. Opening or initializing it enables no route and runs, restores or sends nothing. Linux only; other platforms return `ErrUnavailable`.

## Provisioning

The operator creates, as absolute paths without symlinks:

- an empty archive folder, owned by Brine's user, mode `0700`;
- a `0700` key folder holding one `0600` single-link key file of exactly 32 raw bytes, outside both archive and workspace;
- the workspace folder (given only so archive and key can be refused inside it).

Initialization is explicit and writes only the archive's identity into an empty folder. Brine never creates, generates, repairs, rotates or backs up the key. Opening never initializes, and a missing, wrong, damaged or unknown identity, key or object fails closed.

## Guarantees and limits

- Paths are walked from `/` with `O_NOFOLLOW`; ancestors must not be writable by others; owner, mode, type, link count and POSIX ACLs are checked; the archive is locked with `flock`.
- Not a sandbox against root, a hostile filesystem, rollback, mount replacement or a same-UID process that bypasses the API.
- Needs one trusted local filesystem with working `flock`, `renameat2(RENAME_NOREPLACE)` and file and directory `fsync`. NFS and filesystems that fake sync are unsupported.

## Format

AES-256-GCM with a random nonce per value; per-object keys derived from the key file with HKDF-SHA-256 over version, kind, store and object identity, which are also the associated data. A record is `BSH1`, a version byte, the nonce and ciphertext. No plaintext side files, and errors carry no sensitive bytes.

A write goes to a private temporary file, is synced, then published with `renameat2(RENAME_NOREPLACE)`, with no fallback; then the folder is synced. An error after publication is `ErrIndeterminate`: inspect, do not retry or assume the outcome.
