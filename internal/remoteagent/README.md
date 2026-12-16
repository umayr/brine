# Remote agent composition

`Open` validates the whole record, requires a pinned HTTPS address and pairing, and opens a fresh authenticated agent session over it. Success verifies the pinned TLS identity and the signed agent/engine binding in the pairing. It is not discovery, trust on first use or a user session. No reconnect or fallback is attempted, and a record without an HTTPS address is refused. Close every session; its parent context owns its lifetime. Operations use individual caller contexts. Errors retire the session; inventory requires an explicit page bound and returns no partial results on overflow or cursor loops.

The caller must retrieve and recheck the current registry record before opening and before delivering results, and must cancel the session and any active stream when the target changes, is removed or authorization expires. These checks need synchronization with registry changes at the integration boundary; this package cannot make them atomic. Enforce timeouts, resource limits and access control there.

The SSH transport and environment reveal were removed. Reveal returns only if Dill adds it over HTTPS.
