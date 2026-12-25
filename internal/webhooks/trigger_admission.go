package webhooks

import (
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

func (s *Service) reserveValidation(ctx context.Context, t Trigger) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return storage(e)
	}
	defer tx.Rollback()
	var busy int
	if e := tx.QueryRowContext(ctx, busyQuery(t), t.StackID, t.TargetID).Scan(&busy); e != nil {
		return storage(e)
	}
	if busy != 0 {
		return ErrBusy
	}
	var window int64
	var used int
	nowWindow := s.now().Unix() / 60
	e = tx.QueryRowContext(ctx, "SELECT window,used FROM trigger_validation WHERE trigger_id=?", t.ID).Scan(&window, &used)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return storage(e)
	}
	if window != nowWindow {
		used = 0
	}
	if used >= t.RequestsPerMinute {
		return ErrRateLimited
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO trigger_validation(trigger_id,window,used) VALUES(?,?,?) ON CONFLICT(trigger_id) DO UPDATE SET window=excluded.window,used=excluded.used", t.ID, nowWindow, used+1); e != nil {
		return storage(e)
	}
	return storage(tx.Commit())
}

// admitIncoming is the dispatch linearization point, AFTER external validation.
// Revocation/expiry before this transaction prevents execution. Once durably
// admitted, an in-flight action may finish, but it is never replayed.
func (s *Service) admitIncoming(ctx context.Context, r *IncomingRequest, t Trigger) (bool, error) {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return false, storage(e)
	}
	defer tx.Rollback()
	allowed, e := grantStands(ctx, tx, t, s.now())
	if e != nil {
		return false, e
	}
	r.UpdatedAt = s.now()
	if reason, late := t.late(r.CreatedAt, r.UpdatedAt); allowed && late {
		allowed = false
		r.Status = "cancelled"
		r.Reason = reason
	} else if allowed {
		r.Reason = "dispatch_admitted"
	} else {
		r.Status = "cancelled"
		r.Reason = "trigger_revoked"
	}
	if e = saveRequest(ctx, tx, *r, "running"); e != nil {
		return false, e
	}
	if e := tx.Commit(); e != nil {
		return false, storage(e)
	}
	return allowed, nil
}

// ResolveRequest releases an uncertain binding only after an authenticated
// operator has independently inspected the target. It does not change the
// reported outcome or cause an execution. The caller must require review/CSRF.
func (s *Service) ResolveRequest(ctx context.Context, id string, expectedUpdated time.Time) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return storage(e)
	}
	defer tx.Rollback()
	var r IncomingRequest
	e = tx.QueryRowContext(ctx, "SELECT record FROM incoming_requests WHERE id=?", id).Scan(jsonColumn{&r})
	if errors.Is(e, sql.ErrNoRows) {
		return ErrNotFound
	}
	if e != nil {
		return storage(e)
	}
	if r.Status != "unknown" || !r.UpdatedAt.Equal(expectedUpdated) {
		return ErrConflict
	}
	r.Status = "resolved"
	r.Reason = "operator_inspected"
	r.UpdatedAt = s.now()
	if e = saveRequest(ctx, tx, r, ""); e != nil {
		return e
	}
	return storage(tx.Commit())
}
