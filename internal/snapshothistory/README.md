# Stack source archive storage

This package holds Brine's [stack source archive](../../docs/source-history.md)
and the private filesystem and encryption helpers it is built on. Opening or
initializing the archive neither enables a route nor sends, approves, restores
or executes anything. Capacity limits and the archive's behavior are described
in the source history doc.

## Provisioning

An operator separately provisions all three absolute, symlink-free paths:

* an empty owner-only `0700` archive directory;
* an owner-only `0700` key parent containing one existing, owner-owned,
  single-link regular `0600` key file of exactly 32 raw bytes; and
* the editable workspace directory, only so the archive and key can be refused
  when nested in, or equal to, it.

The key must be outside both archive and workspace. Initialization is explicit
and only writes the authenticated identity to an otherwise empty archive. It
never creates, generates, chmods, repairs, replaces, backs up or rotates the key.
Opening never initializes; a missing, wrong, substituted, damaged, unknown or
noncanonical identity or object fails closed.

The implementation is Linux-only. It traverses archive, key and workspace paths
from `/` with descriptor-relative `O_NOFOLLOW`, requires trusted non-writable
root and owner ancestors and private final archive and key directories, checks
Linux POSIX access and default ACL xattrs and owner, mode, type and single-link
properties, and holds a nonblocking exclusive `flock` on the archive directory.
Other platforms return `ErrUnavailable`; they do not approximate directory sync
or ACL behavior.

This is not a sandbox against root, a hostile filesystem, rollback, mount
replacement, or a same-UID process that ignores the API. The operator must use
one trusted local filesystem with functioning `flock`, Linux `renameat2` with
`RENAME_NOREPLACE`, same-directory atomic publication, regular-file sync and
directory `fsync`. NFS, sync-emulating filesystems, backup and restore rollback
and untrusted mount namespaces are out of scope. ACL inspection can only prove
that Linux POSIX ACL xattrs are absent; trusted path ownership remains an
operator requirement.

## Cryptography

Sealed values use Go's standard AES-256-GCM with a fresh 96-bit random nonce
each. Per-object keys are derived from the externally provisioned 32-byte key
with HKDF-SHA-256, domain-separated by version, record kind, store identity and
object identity. The associated data binds format, version, kind, store ID and
object ID. Nothing is hand-rolled, and a failed open never generates or replaces
a key.

The on-disk record is a small binary header (`BSH1`, version byte, nonce) and the
AES-GCM ciphertext and tag only. There are no plaintext side files. Error values
contain no sensitive bytes.

## Publication

A write puts only ciphertext in a private no-follow temporary file, syncs it,
and publishes it with Linux `renameat2(RENAME_NOREPLACE)`. There is no link and
unlink fallback: an unavailable syscall or unsupported filesystem fails closed,
and the temporary file remains. The directory is synced before success is
reported. Any error after publication, including a failed directory sync, is
`ErrIndeterminate`: do not retry or infer the outcome.
