// Package recoverymail is the transport boundary for recovery mail, not an
// account recovery service. The caller owns rate limiting, mailbox enrollment,
// hashed single-use codes, expiry, and invalidation of existing sessions. The
// submitter must use the stored account mailbox, never a request-supplied
// destination, and must not reveal to the requester whether a mailbox exists.
//
// Config is trusted deployment configuration, separate from stack inputs. Its
// Address is an implicit-TLS endpoint (commonly port 465), not a STARTTLS or
// cleartext listener. Production uses the system root store and verifies the
// configured host name. A successful Send confirms the relay's final response
// to DATA, not inbox delivery. ErrUnknown cannot be used as evidence that no
// mail was sent. Neither message contents nor relay responses belong in logs.
package recoverymail
