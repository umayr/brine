package webhooks

import (
	"cmp"
	"context"
	"database/sql"
	"time"
)

// A step of a run is one queued request that no schedule of its own queued: it
// is claimed, admitted, dispatched and settled like any scheduled one, so the
// same waiting, holding and unknown rules apply.

// QueueStep queues t as one step of a scheduled run. A backup step's t is the
// stack's backup schedule. Any other names the run, stack, target and action,
// and stands for no stored trigger. It refuses with ErrBusy while the stack has
// an outcome nobody knows; other work is waited for.
func (s *Service) QueueStep(ctx context.Context, t Trigger) (IncomingRequest, error) {
	t.Step = true
	return s.queueNow(ctx, t, "run_step", unresolvedRequests)
}

// queueNow queues one request for t unless busy counts anything.
func (s *Service) queueNow(ctx context.Context, t Trigger, reason, busy string) (IncomingRequest, error) {
	var none IncomingRequest
	if !s.incomingAdmissionAvailable() {
		return none, errStorage
	}
	now := s.now()
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, Status: "accepted", Reason: reason, Binding: t, CreatedAt: now, UpdatedAt: now}
	r.IdempotencyKey = backupNowPrefix + r.ID
	if t.Action == ActionBackup {
		r.BackupID = backupID(now, r.ID)
	}
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		if e := queueRoom(ctx, tx); e != nil {
			return e
		}
		if n, e := count(ctx, tx, busy, t.StackID, t.TargetID); e != nil || n > 0 {
			return cmp.Or(e, ErrBusy)
		}
		return saveRequest(ctx, tx, r, "")
	})
	if e != nil {
		return none, e
	}
	return r, nil
}

// Request is one queued request by its ID.
func (s *Service) Request(ctx context.Context, id string) (IncomingRequest, error) {
	return request(ctx, s.db, id)
}

func request(ctx context.Context, q querier, id string) (r IncomingRequest, e error) {
	e = one(ctx, q, "SELECT record FROM incoming_requests WHERE id=?", id).into(jsonColumn{&r})
	return r, e
}

// grantStands reports whether what t was queued under is still as it was. A run
// step other than a backup has nothing stored to compare with.
func grantStands(ctx context.Context, tx *sql.Tx, t Trigger, now time.Time) (bool, error) {
	if !t.Enabled || t.Expired(now) {
		return false, nil
	}
	if t.Step && t.Action != ActionBackup {
		return true, nil
	}
	t.Step = false
	return admission{trigger: t, config: marshal(t)}.stands(ctx, tx)
}
