package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

const operationSchema = `CREATE TABLE IF NOT EXISTS lifecycle_records(id TEXT PRIMARY KEY,base BLOB NOT NULL,started INTEGER NOT NULL DEFAULT 0,terminal BLOB,accepted_sent INTEGER NOT NULL DEFAULT 0,started_sent INTEGER NOT NULL DEFAULT 0,terminal_sent INTEGER NOT NULL DEFAULT 0,updated INTEGER NOT NULL);`

func NewOperationID() string { return newID("op_") }

func (o *Operation) ID() string { return o.id }

type Operation struct {
	s         *Service
	id        string
	version   string
	snapshots []EventSnapshot
}

// Report adds what the operation deployed, and what it saved or restored, to
// the event Finish writes.
func (o *Operation) Report(version string, snapshots []EventSnapshot) {
	o.version = version
	o.snapshots = snapshots[:min(len(snapshots), maxEventSnapshots)]
}

// BeginOperation durably records intent before admission or any operation child.
// Stable request IDs prevent accidental replay by an adapter. Fanout is retried
// independently from execution; a receiver outage cannot change the outcome.
func (s *Service) BeginOperation(ctx context.Context, event Event) (*Operation, error) {
	return s.begin(ctx, event, false)
}

// BeginSentOperation records an operation as started in the same write, for a
// request that is about to be sent whether or not the journal can be written.
// One that restarts unfinished then recovers as unknown, never as rejected.
func (s *Service) BeginSentOperation(ctx context.Context, event Event) (*Operation, error) {
	return s.begin(ctx, event, true)
}

func (s *Service) begin(ctx context.Context, event Event, sent bool) (*Operation, error) {
	event.Type = "operation.accepted"
	event.SchemaVersion = 1
	event.OperationID = event.ID
	event.OccurredAt = s.now().Truncate(time.Millisecond)
	if !validEvent(event) {
		return nil, ErrInvalid
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, storage(e)
	}
	defer tx.Rollback()
	var count int
	if e := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM lifecycle_records WHERE id=?", event.ID).Scan(&count); e != nil {
		return nil, storage(e)
	}
	if count > 0 {
		return nil, ErrConflict
	}
	if e := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM lifecycle_records").Scan(&count); e != nil {
		return nil, storage(e)
	}
	if count >= 100000 {
		return nil, ErrCapacity
	}
	started := int64(0)
	if sent {
		started = encodeTime(s.now())
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO lifecycle_records(id,base,started,updated) VALUES(?,?,?,?)", event.ID, marshal(event), started, encodeTime(s.now())); e != nil {
		return nil, storage(e)
	}
	if e := tx.Commit(); e != nil {
		return nil, storage(e)
	}
	return &Operation{s: s, id: event.ID}, nil
}
func (o *Operation) Started(ctx context.Context) error {
	res, e := o.s.db.ExecContext(ctx, "UPDATE lifecycle_records SET started=?,updated=? WHERE id=? AND started=0 AND terminal IS NULL", encodeTime(o.s.now()), encodeTime(o.s.now()), o.id)
	if e != nil {
		return storage(e)
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return ErrConflict
	}
	return nil
}
func (o *Operation) Finish(ctx context.Context, kind, outcome, effects, reason string) error {
	return o.finish(ctx, kind, outcome, effects, reason, nil)
}
func (o *Operation) FinishWithChanges(ctx context.Context, kind, outcome, effects, reason string, changed bool) error {
	return o.finish(ctx, kind, outcome, effects, reason, &changed)
}
func (o *Operation) finish(ctx context.Context, kind, outcome, effects, reason string, changed *bool) error {
	if !contains([]string{"operation.completed", "operation.outcome_unknown", "operation.rejected"}, kind) {
		return ErrInvalid
	}
	var event Event
	e := o.s.db.QueryRowContext(ctx, "SELECT base FROM lifecycle_records WHERE id=?", o.id).Scan(jsonColumn{&event})
	if errors.Is(e, sql.ErrNoRows) {
		return ErrNotFound
	}
	if e != nil {
		return storage(e)
	}
	event.ID = o.id + ":terminal"
	event.Type = kind
	event.Outcome = outcome
	event.Effects = effects
	event.ChangesDetected = changed
	event.Reason = reason
	event.Version, event.Snapshots = o.version, o.snapshots
	event.OccurredAt = o.s.now()
	// Many long service names could outgrow the limit; the outcome stays.
	for len(event.Snapshots) > 0 && !validEvent(event) {
		event.Snapshots = event.Snapshots[:len(event.Snapshots)-1]
	}
	if !validEvent(event) {
		return ErrInvalid
	}
	res, e := o.s.db.ExecContext(ctx, "UPDATE lifecycle_records SET terminal=?,updated=? WHERE id=? AND terminal IS NULL", marshal(event), encodeTime(o.s.now()), o.id)
	if e != nil {
		return storage(e)
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return ErrConflict
	}
	return nil
}

func (s *Service) recoverOperations(ctx context.Context) error {
	rows, e := s.db.QueryContext(ctx, `SELECT id,base,started FROM lifecycle_records WHERE terminal IS NULL AND id NOT IN
 (SELECT id FROM incoming_requests WHERE status='running' AND json_extract(CAST(record AS TEXT),'$.deploy') IS NOT NULL)`)
	if e != nil {
		return storage(e)
	}
	type row struct {
		id      string
		base    []byte
		started int64
	}
	pending := []row{}
	for rows.Next() {
		var r row
		if e := rows.Scan(&r.id, &r.base, &r.started); e != nil {
			rows.Close()
			return storage(e)
		}
		pending = append(pending, r)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return storage(e)
	}
	for _, r := range pending {
		op := &Operation{s: s, id: r.id}
		kind, outcome, effects, reason := "operation.rejected", "unavailable", "none", "restart_before_execution"
		if r.started != 0 {
			kind, outcome, effects, reason = "operation.outcome_unknown", "unknown", "unknown", "restart_requires_inspection"
			var base Event
			if e := json.Unmarshal(r.base, &base); e != nil {
				return storage(e)
			}
			if base.Action == "plan" {
				effects = "none"
			}
		}
		if e = op.Finish(ctx, kind, outcome, effects, reason); e != nil {
			return e
		}
	}
	return nil
}

// reconcileOperations closes the commit-to-fanout crash window without replaying
// the underlying action. Each transition has an immutable deterministic ID.
func (s *Service) reconcileOperations(ctx context.Context) error {
	if e := s.reconcileRejectedRequests(ctx); e != nil {
		return e
	}
	rows, e := s.db.QueryContext(ctx, "SELECT id,base,started,terminal,accepted_sent,started_sent,terminal_sent FROM lifecycle_records WHERE accepted_sent=0 OR (started>0 AND started_sent=0) OR (terminal IS NOT NULL AND terminal_sent=0) ORDER BY updated LIMIT 100")
	if e != nil {
		return storage(e)
	}
	type row struct {
		id                                      string
		base, terminal                          []byte
		started                                 int64
		acceptedSent, startedSent, terminalSent bool
	}
	batch := []row{}
	for rows.Next() {
		var r row
		if e := rows.Scan(&r.id, &r.base, &r.started, &r.terminal, &r.acceptedSent, &r.startedSent, &r.terminalSent); e != nil {
			rows.Close()
			return storage(e)
		}
		batch = append(batch, r)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return storage(e)
	}
	for _, r := range batch {
		var base Event
		if e := json.Unmarshal(r.base, &base); e != nil {
			return storage(e)
		}
		events := []struct {
			event  Event
			column string
		}{}
		if !r.acceptedSent {
			accepted := base
			accepted.ID = r.id + ":accepted"
			events = append(events, struct {
				event  Event
				column string
			}{accepted, "accepted_sent"})
		}
		if r.started > 0 && !r.startedSent {
			started := base
			started.ID = r.id + ":started"
			started.Type = "operation.started"
			started.OccurredAt = time.UnixMilli(r.started).UTC()
			events = append(events, struct {
				event  Event
				column string
			}{started, "started_sent"})
		}
		if len(r.terminal) > 0 && !r.terminalSent {
			var terminal Event
			if e := json.Unmarshal(r.terminal, &terminal); e != nil {
				return storage(e)
			}
			events = append(events, struct {
				event  Event
				column string
			}{terminal, "terminal_sent"})
		}
		for _, item := range events {
			if e = s.Publish(ctx, item.event); e != nil {
				return e
			}
			if item.event.Action == "git-sync" && item.event.Type != "operation.accepted" {
				derived := item.event
				switch item.event.Type {
				case "operation.started":
					derived.Type = "git.sync.started"
				case "operation.completed":
					derived.Type = "git.sync.completed"
				case "operation.outcome_unknown":
					derived.Type = "git.sync.outcome_unknown"
				case "operation.rejected":
					derived.Type = "git.sync.failed"
				}
				derived.ID = item.event.ID + ":git"
				if e = s.Publish(ctx, derived); e != nil {
					return e
				}
			}
			if _, e = s.db.ExecContext(ctx, "UPDATE lifecycle_records SET "+item.column+"=1 WHERE id=?", r.id); e != nil {
				return storage(e)
			}
		}
	}
	return nil
}
