package webhooks

// A step of a run is one queued request that no schedule of its own queued: it
// is claimed, admitted, dispatched and settled like any scheduled one, so the
// same waiting, holding and unknown rules apply.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// QueueStep queues t as one step of a scheduled run. A backup step's t is the
// stack's backup schedule. Any other names the run, stack, target and action,
// and stands for no stored trigger. It refuses with ErrBusy while the stack has
// an outcome nobody knows; other work is waited for.
func (s *Service) QueueStep(ctx context.Context, t Trigger) (IncomingRequest, error) {
	t.Step = true
	return s.queueNow(ctx, t, "run_step", busyRequests+" AND status='unknown'")
}

// queueNow queues one request for t unless busy counts anything.
func (s *Service) queueNow(ctx context.Context, t Trigger, reason, busy string) (IncomingRequest, error) {
	var none IncomingRequest
	if !s.incomingAdmissionAvailable() {
		return none, errStorage
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return none, errStorage
	}
	defer tx.Rollback()
	var total, queued, held int
	if tx.QueryRowContext(ctx, `SELECT COUNT(*),count(CASE WHEN status IN ('accepted','running') THEN 1 END) FROM incoming_requests`).Scan(&total, &queued) != nil {
		return none, errStorage
	}
	if total >= 100000 || queued >= 1000 {
		return none, ErrCapacity
	}
	if tx.QueryRowContext(ctx, busy, t.StackID, t.TargetID).Scan(&held) != nil {
		return none, errStorage
	}
	if held > 0 {
		return none, ErrBusy
	}
	now := s.now()
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, Status: "accepted", Reason: reason, Binding: t, CreatedAt: now, UpdatedAt: now}
	r.IdempotencyKey = backupNowPrefix + r.ID
	if t.Action == ActionBackup {
		r.BackupID = backupID(now, r.ID)
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,?,?,?)`, r.ID, t.ID, r.IdempotencyKey, requestDigest([]byte(r.IdempotencyKey)), marshal(t), marshal(r), r.Status, encodeTime(now), encodeTime(now)); e != nil {
		return none, errStorage
	}
	if tx.Commit() != nil {
		return none, errStorage
	}
	return r, nil
}

// Request is one queued request by its ID.
func (s *Service) Request(ctx context.Context, id string) (IncomingRequest, error) {
	var r IncomingRequest
	var b []byte
	e := s.db.QueryRowContext(ctx, "SELECT record FROM incoming_requests WHERE id=?", id).Scan(&b)
	if errors.Is(e, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	if e != nil || json.Unmarshal(b, &r) != nil {
		return r, errStorage
	}
	return r, nil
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
	var current []byte
	e := tx.QueryRowContext(ctx, "SELECT config FROM triggers WHERE id=?", t.ID).Scan(&current)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, errStorage
	}
	return string(current) == string(marshal(t)), nil
}
