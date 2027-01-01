package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// WaitWords is what is said of work that waits for job, or to ask again for the
// reason not_now.
func WaitWords(job, reason string) string {
	switch {
	case reason == ReasonNotNow:
		return "Waits: not now"
	case job == "":
		return "Waits for a job"
	}
	return "Waits for job " + job
}

// RequestWaits reports whether a request still waits for a job, or is on its way
// to say so.
func (s *requests) RequestWaits(ctx context.Context, id string) (bool, error) {
	r, e := firstRecord[IncomingRequest](ctx, s.db, "SELECT record FROM incoming_requests WHERE id=?", id)
	if e != nil || r == nil {
		return false, e
	}
	return r.Status == StatusWaiting || r.Status == StatusRunning, nil
}

// ResumeWaiting queues a waiting request again, to be claimed, admitted and run
// as it was the first time, reason being what it waited for. It is ErrConflict
// for one that is not waiting.
func (s *requests) ResumeWaiting(ctx context.Context, id, reason string) error {
	e := s.changeWaiting(ctx, id, func(tx *sql.Tx, r *IncomingRequest) error {
		// Asking again every few minutes gives a "not now" no new time to be
		// late in.
		if reason != ReasonNotNow || r.Resumed.IsZero() {
			r.Resumed = r.UpdatedAt
		}
		r.Status, r.Reason, r.Job = StatusAccepted, reason, ""
		return nil
	})
	return e
}

// DropWaiting ends a waiting request that is not to be run, with the reason why.
// One that no longer waits is left as it is.
func (s *requests) DropWaiting(ctx context.Context, id, reason string) error {
	e := s.changeWaiting(ctx, id, func(tx *sql.Tx, r *IncomingRequest) error {
		r.Status, r.Reason, r.Job = StatusCancelled, reason, ""
		return closeWaited(ctx, tx, r.ID, reason, r.UpdatedAt)
	})
	if errors.Is(e, ErrConflict) || errors.Is(e, ErrNotFound) {
		return nil
	}
	return e
}

func (s *requests) changeWaiting(ctx context.Context, id string, change func(*sql.Tx, *IncomingRequest) error) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		r, e := firstRecord[IncomingRequest](ctx, tx, "SELECT record FROM incoming_requests WHERE id=?", id)
		switch {
		case e != nil:
			return e
		case r == nil:
			return ErrNotFound
		case r.Status != StatusWaiting:
			return ErrConflict
		}
		var binding []byte
		if e := one(ctx, tx, "SELECT binding FROM incoming_requests WHERE id=?", id).into(&binding); e != nil {
			return e
		}
		if e := json.Unmarshal(binding, &r.Binding); e != nil {
			return storage(e)
		}
		r.UpdatedAt = s.now()
		if e := change(tx, r); e != nil {
			return e
		}
		return saveRequest(ctx, tx, *r, StatusWaiting)
	})
}

// closeWaited journals the end of a held request that will not run, whose
// operation was left open. One already ended, or never begun, is left alone.
func closeWaited(ctx context.Context, tx *sql.Tx, id, reason string, now time.Time) error {
	var event Event
	e := one(ctx, tx, "SELECT base FROM lifecycle_records WHERE id=? AND terminal IS NULL", id).into(jsonColumn{&event})
	if errors.Is(e, ErrNotFound) {
		return nil
	}
	if e != nil {
		return e
	}
	event.ID, event.Type = id+":terminal", OperationRejected
	event.Outcome, event.Effects, event.Reason, event.OccurredAt = OutcomeUnavailable, "none", reason, now
	if !validEvent(event) {
		return ErrInvalid
	}
	return write(ctx, tx, "UPDATE lifecycle_records SET terminal=?,updated=? WHERE id=? AND terminal IS NULL", marshal(event), encodeTime(now), id)
}
