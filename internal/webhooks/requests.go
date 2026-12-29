package webhooks

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// busyRequests counts what holds a stack on a target. A scheduled job that is
// queued or running holds nothing back: what comes is queued behind it.
const busyRequests = `SELECT COUNT(*) FROM incoming_requests WHERE (status='unknown' OR status IN ('running','accepted') AND json_extract(CAST(binding AS TEXT),'$.action')<>'job') AND json_extract(CAST(binding AS TEXT),'$.stack_id')=? AND json_extract(CAST(binding AS TEXT),'$.target_id')=?`

// unresolvedRequests counts the ones of them whose outcome nobody knows.
const unresolvedRequests = busyRequests + " AND status='unknown'"

// requestsSince counts what a trigger was asked for since a time.
const requestsSince = `SELECT COUNT(*) FROM incoming_requests WHERE trigger_id=? AND created>=?`

// maxRequests is the most requests kept, and maxQueued the most that wait or
// run.
const (
	maxRequests = 100000
	maxQueued   = 1000
)

func queueSize(ctx context.Context, tx *sql.Tx) (total, queued int, e error) {
	e = one(ctx, tx, `SELECT COUNT(*),count(CASE WHEN status IN ('accepted','running') THEN 1 END) FROM incoming_requests`).into(&total, &queued)
	return total, queued, e
}

// queueRoom is ErrCapacity when no other request can be queued.
func queueRoom(ctx context.Context, tx *sql.Tx) error {
	total, queued, e := queueSize(ctx, tx)
	if e == nil && (total >= maxRequests || queued >= maxQueued) {
		e = ErrCapacity
	}
	return e
}

// saveRequest is the only writer of a request's status, which is in a column and
// in the record beside it. was is the status that the caller read, "" for a new
// request; a request that has another by now is left alone.
func saveRequest(ctx context.Context, tx *sql.Tx, r IncomingRequest, was RequestStatus) error {
	var e error
	if was == "" {
		e = write(ctx, tx, `INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,?,?,?)`, r.ID, r.TriggerID, r.IdempotencyKey, requestDigest([]byte(r.IdempotencyKey)), marshal(r.Binding), marshal(r), r.Status, encodeTime(r.CreatedAt), encodeTime(r.UpdatedAt))
	} else {
		e = write(ctx, tx, "UPDATE incoming_requests SET status=?,record=?,updated=? WHERE id=? AND status=?", r.Status, marshal(r), encodeTime(r.UpdatedAt), r.ID, was)
	}
	if e != nil || r.Binding.Action != ActionJob {
		return e
	}
	return thinJobRuns(ctx, tx, r)
}

// requests is the queue. A known-stopped worker cannot promise processing for new
// work. Initial offline/component services remain usable; authenticated
// duplicates are reads.
type requests struct {
	*database
	journal  *journal
	incoming worker
}

func (s *requests) Requests(ctx context.Context, triggerID string) ([]IncomingRequest, error) {
	const newest = " ORDER BY created DESC,id LIMIT 200"
	if triggerID == "" {
		return records[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests"+newest)
	}
	return records[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE trigger_id=?"+newest, triggerID)
}

// UnresolvedRequests pages every blocking record, including retired triggers.
// Stable identity ordering avoids offset skips when a prior page is inspected.
// New records behind the cursor appear on refresh; this is not a frozen snapshot.
func (s *requests) UnresolvedRequests(ctx context.Context, cursor string) ([]IncomingRequest, string, error) {
	if cursor != "" && !validID(cursor) {
		return nil, "", ErrInvalid
	}
	out, err := records[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE status IN ('accepted','running','unknown') AND id>? ORDER BY id LIMIT 201", cursor)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > 200 {
		out = out[:200]
		next = out[len(out)-1].ID
	}
	return out, next, nil
}

// Request is one queued request by its ID.
func (s *requests) Request(ctx context.Context, id string) (IncomingRequest, error) {
	return request(ctx, s.db, id)
}

func request(ctx context.Context, q querier, id string) (r IncomingRequest, e error) {
	e = one(ctx, q, "SELECT record FROM incoming_requests WHERE id=?", id).into(jsonColumn{&r})
	return r, e
}

// requestsWhere are the requests where is true of, each with its trigger as it
// was.
func requestsWhere(ctx context.Context, q querier, where string) ([]IncomingRequest, error) {
	return all(ctx, q, func(r *IncomingRequest) []any { return []any{jsonColumn{r}, jsonColumn{&r.Binding}} }, "SELECT record,binding FROM incoming_requests WHERE "+where)
}

// succeededRun is the SQL test for a request that reported success, and
// newestFirst their order.
const (
	succeededRun = "status='completed' AND json_extract(CAST(record AS TEXT),'$.outcome')='success'"
	newestFirst  = " ORDER BY created DESC,rowid DESC LIMIT 1"
)

// LastBackup is the newest recorded run of a backup schedule, run or not, or
// nil when none is recorded.
func (s *requests) LastBackup(ctx context.Context, triggerID string) (*IncomingRequest, error) {
	return firstRecord[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE trigger_id=?"+newestFirst, triggerID)
}

// LastBackupSuccess is the newest run that reported success, or nil.
func (s *requests) LastBackupSuccess(ctx context.Context, triggerID string) (*IncomingRequest, error) {
	return firstRecord[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE trigger_id=? AND "+succeededRun+newestFirst, triggerID)
}

// QueueStep queues t as one step of a scheduled run: one request that no
// schedule of its own queued, and that is claimed, admitted, dispatched and
// settled like any other, so the same waiting, holding and unknown rules apply.
// For a backup, t is the stack's backup schedule. Any other t names the run,
// stack, target and action, and stands for no stored trigger. It refuses with
// ErrBusy while the stack has an outcome nobody knows; other work is waited for.
func (s *requests) QueueStep(ctx context.Context, t Trigger) (IncomingRequest, error) {
	t.Step = true
	return s.queueNow(ctx, t, ReasonRunStep, unresolvedRequests)
}

// BackUpNow queues one run of a backup schedule. It refuses with ErrBusy while
// anything for the stack is queued, running or unresolved; nothing is queued
// for later.
func (s *requests) BackUpNow(ctx context.Context, triggerID string) (IncomingRequest, error) {
	var t Trigger
	if e := one(ctx, s.db, "SELECT config FROM triggers WHERE id=?", triggerID).into(jsonColumn{&t}); e != nil {
		return IncomingRequest{}, e
	}
	if t.Action != ActionBackup || !t.Enabled {
		return IncomingRequest{}, ErrConflict
	}
	// A schedule that changes meanwhile cancels this at its claim.
	return s.queueNow(ctx, t, ReasonBackupRequested, busyRequests)
}

// queueNow queues one request for t unless busy counts anything. busy takes the
// stack, the target and then more.
func (s *requests) queueNow(ctx context.Context, t Trigger, reason, busy string, more ...any) (IncomingRequest, error) {
	var none IncomingRequest
	if s.incoming.stopped() {
		return none, errStorage
	}
	now := s.now()
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, Status: StatusAccepted, Reason: reason, Binding: t, CreatedAt: now, UpdatedAt: now}
	r.IdempotencyKey = backupNowPrefix + r.ID
	if t.Action == ActionBackup {
		r.BackupID = backupID(now, r.ID)
	}
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		if e := queueRoom(ctx, tx); e != nil {
			return e
		}
		if n, e := count(ctx, tx, busy, append([]any{t.StackID, t.TargetID}, more...)...); e != nil || n > 0 {
			return cmp.Or(e, ErrBusy)
		}
		return saveRequest(ctx, tx, r, "")
	})
	if e != nil {
		return none, e
	}
	return r, nil
}

// NoteDeploy saves which deploy a running request sent, before it is sent, so
// that a restart settles the request from the deploy's record.
func (s *requests) NoteDeploy(ctx context.Context, requestID string, ref DeployRef) error {
	return write(ctx, s.db, "UPDATE incoming_requests SET record=CAST(json_set(CAST(record AS TEXT),'$.deploy',json(?)) AS BLOB) WHERE id=? AND status='running'", string(marshal(ref)), requestID)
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
		if r.Status != StatusUnknown || !r.UpdatedAt.Equal(expectedUpdated) {
			return ErrConflict
		}
		r.Status, r.Reason, r.UpdatedAt = StatusResolved, ReasonInspected, s.now()
		return saveRequest(ctx, tx, r, StatusUnknown)
	})
}

// recoverIncoming ends what an earlier Brine was running: as its operation says,
// or as unknown.
func (s *requests) recoverIncoming(ctx context.Context) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		running, e := records[IncomingRequest](ctx, tx, "SELECT record FROM incoming_requests WHERE status='running'")
		if e != nil {
			return e
		}
		for _, r := range running {
			var stored []byte
			e := one(ctx, tx, "SELECT terminal FROM lifecycle_records WHERE id=?", r.ID).into(&stored)
			if e != nil && !errors.Is(e, ErrNotFound) {
				return e
			}
			r.UpdatedAt = s.now()
			if len(stored) > 0 {
				var terminal Event
				if json.Unmarshal(stored, &terminal) != nil || !validEvent(terminal) || terminal.OperationID != r.ID || endedAs[terminal.Type] == "" {
					return storage(errDamaged)
				}
				r.Status, r.OperationID, r.Outcome, r.Reason = endedAs[terminal.Type], terminal.OperationID, terminal.Outcome, terminal.Reason
			} else if r.Deploy != nil {
				continue // settled from the deploy's record
			} else {
				r.Status, r.Outcome, r.Reason = StatusUnknown, OutcomeUnknown, ReasonInterrupted
			}
			if e := saveRequest(ctx, tx, r, StatusRunning); e != nil {
				return e
			}
		}
		return nil
	})
}

// endedAs is the status of a request whose operation ended so.
var endedAs = map[string]RequestStatus{
	OperationCompleted: StatusCompleted,
	OperationRejected:  StatusRejected,
	OperationUnknown:   StatusUnknown,
}
