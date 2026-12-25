package webhooks

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// perTarget is how many requests run side by side on one target, backups not
// counted. An agent takes only two uploads at once.
const perTarget = 2

// busyQuery counts what keeps a stack and target from taking t's next request. A
// push may queue behind a running one, whose pull may be older than it; the
// worker still runs a stack's requests one at a time.
func busyQuery(t Trigger) string {
	if t.Action == ActionGitPush {
		return strings.Replace(busyRequests, "'running',", "", 1)
	}
	return busyRequests
}

func (s *ingress) reserveValidation(ctx context.Context, t Trigger) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if n, e := count(ctx, tx, busyQuery(t), t.StackID, t.TargetID); e != nil || n > 0 {
			return cmp.Or(e, ErrBusy)
		}
		var window int64
		var used int
		nowWindow := s.now().Unix() / 60
		e := one(ctx, tx, "SELECT window,used FROM trigger_validation WHERE trigger_id=?", t.ID).into(&window, &used)
		if e != nil && !errors.Is(e, ErrNotFound) {
			return e
		}
		if window != nowWindow {
			used = 0
		}
		if used >= t.RequestsPerMinute {
			return ErrRateLimited
		}
		return write(ctx, tx, "INSERT INTO trigger_validation(trigger_id,window,used) VALUES(?,?,?) ON CONFLICT(trigger_id) DO UPDATE SET window=excluded.window,used=excluded.used", t.ID, nowWindow, used+1)
	})
}

// admitIncoming is the dispatch linearization point, AFTER external validation.
// Revocation/expiry before this transaction prevents execution. Once durably
// admitted, an in-flight action may finish, but it is never replayed.
func (s *requests) admitIncoming(ctx context.Context, r *IncomingRequest) (bool, error) {
	var allowed bool
	e := s.inTx(ctx, func(tx *sql.Tx) (e error) {
		if allowed, e = grantStands(ctx, tx, r.Binding, s.now()); e != nil {
			return e
		}
		r.UpdatedAt = s.now()
		reason, late := r.Binding.late(r.CreatedAt, r.UpdatedAt)
		switch {
		case !allowed:
			r.Status, r.Reason = "cancelled", "trigger_revoked"
		case late:
			allowed = false
			r.Status, r.Reason = "cancelled", reason
		default:
			r.Reason = "dispatch_admitted"
		}
		return saveRequest(ctx, tx, *r, "running")
	})
	return allowed && e == nil, e
}

// ResolveRequest releases an uncertain binding only after an authenticated
// operator has independently inspected the target. It does not change the
// reported outcome or cause an execution. The caller must require review/CSRF.
func (s *requests) ResolveRequest(ctx context.Context, id string, expectedUpdated time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		r, e := request(ctx, tx, id)
		if e != nil {
			return e
		}
		if r.Status != "unknown" || !r.UpdatedAt.Equal(expectedUpdated) {
			return ErrConflict
		}
		r.Status, r.Reason, r.UpdatedAt = "resolved", "operator_inspected", s.now()
		return saveRequest(ctx, tx, r, "unknown")
	})
}
