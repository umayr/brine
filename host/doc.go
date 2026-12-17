// Package host runs ordinary Dill deployments on the machine it runs on, for
// long-lived programs such as an agent. It evaluates a project, returns what
// would change, applies exactly that, and keeps a journal that answers what
// happened after the caller, or this process, has gone away.
//
// This version declares the API only. Every operation returns
// [ErrNotImplemented].
//
// # Review, then apply
//
// [Host.Plan] changes nothing. It returns field-level changes and a digest of
// what was reviewed. [Host.Apply] takes the same [Request], that digest and a
// request ID chosen by the caller. It takes the stack's lock, plans again, and
// refuses with [ReasonReviewChanged] unless the digest still matches. The request
// is in the journal before any of that, and so before the first change to the
// engine.
//
// The digest is keyed with a key kept in the state folder, so it cannot be used
// to guess a value from outside the host. It covers the request, the evaluated
// configuration including variable values, the content of every secret file the
// request mounts, and the live state of the resources it would touch. It is
// opaque and only comparable on the state folder that produced it.
//
// It does not cover what a pull brings in. Plan never pulls; when Apply pulls
// an image whose tag has moved, it deploys the new image.
//
// # Request IDs and the journal
//
// Apply records its request ID before it does anything else, so one that was
// declined has used up its ID. The same ID never runs twice: repeating it
// returns what is recorded, and using it for a different request is refused
// with [ReasonRequestIDReused]. IDs are kept for the life of the state folder.
//
// If a caller cannot tell whether a request arrived, [Host.Status] looks it up,
// and [Host.Fence] makes sure an ID Dill has not seen can never run.
//
// # Locks
//
// Apply holds one lock per stack, so different stacks can deploy at once. It
// does not wait: a held lock is declined with [ReasonStackBusy]. The lock and
// the journal live in [Options.StateDir]. A Dill CLI on the same machine shares
// them only if it uses the same folder.
//
// # Outcomes
//
// An operation ends as succeeded, declined, cancelled, failed or unknown, see
// [Outcome]. An unknown outcome blocks its stack with [ReasonStackBlocked]
// until someone inspects the target and calls [Host.Acknowledge]. Dill never
// retries or replays an operation by itself. An operation found still recorded
// as running, with its lock free, was interrupted and is reported as unknown.
//
// # Cancelling
//
// Cancelling the context of Apply stops the operation, not just the wait for
// it. A server must not pass a context that ends with the caller's connection.
//
// Before the first change, nothing is changed and the outcome is cancelled.
// After it, Dill starts no further step, gives the steps in flight and their
// cleanup a bounded time to finish, and does not roll back what already
// happened. The outcome is cancelled if the result of every started step is
// known, and unknown otherwise.
//
// # Panics
//
// A panic in a goroutine Dill starts is recovered and returned as an error with
// [ReasonInternal]. If any change had started, the outcome is unknown. A panic
// in a goroutine started by a dependency cannot be recovered.
//
// # Environment, variables and secrets
//
// This package and everything it runs read nothing from the process
// environment: every path is a field of [Options], and Pkl receives only the
// variables of the request.
//
// Variable values and secret values never appear in logs, events, errors or the
// journal. A [Plan] is the exception for variables only: it shows configuration
// values as the dill plan command does, with environment values redacted, so a
// variable used elsewhere, such as in an image tag, is visible there to the
// reviewer. No API returns the content of a secret file or a hash of it.
package host
