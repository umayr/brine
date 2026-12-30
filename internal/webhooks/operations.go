package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

const operationSchema = `CREATE TABLE IF NOT EXISTS lifecycle_records(id TEXT PRIMARY KEY,base BLOB NOT NULL,started INTEGER NOT NULL DEFAULT 0,terminal BLOB,accepted_sent INTEGER NOT NULL DEFAULT 0,started_sent INTEGER NOT NULL DEFAULT 0,terminal_sent INTEGER NOT NULL DEFAULT 0,updated INTEGER NOT NULL);`

// journal is what Brine and its operations did, kept until it is published.
type journal struct {
	*database
	outbox *outbox
}

func NewOperationID() string { return newID("op_") }

func (o *Operation) ID() string { return o.id }

type Operation struct {
	journal   *journal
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
func (s *journal) BeginOperation(ctx context.Context, event Event) (*Operation, error) {
	return s.begin(ctx, event, false)
}

// BeginSentOperation records an operation as started in the same write, for a
// request that is about to be sent whether or not the journal can be written.
// One that restarts unfinished then recovers as unknown, never as rejected.
func (s *journal) BeginSentOperation(ctx context.Context, event Event) (*Operation, error) {
	return s.begin(ctx, event, true)
}

func (s *journal) begin(ctx context.Context, event Event, sent bool) (*Operation, error) {
	event.Type = OperationAccepted
	event.SchemaVersion = 1
	event.OperationID = event.ID
	event.OccurredAt = s.now().Truncate(time.Millisecond)
	if !validEvent(event) {
		return nil, ErrInvalid
	}
	now := encodeTime(s.now())
	started := int64(0)
	if sent {
		started = now
	}
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		var same, kept int
		if e := one(ctx, tx, "SELECT (SELECT COUNT(*) FROM lifecycle_records WHERE id=?),(SELECT COUNT(*) FROM lifecycle_records)", event.ID).into(&same, &kept); e != nil {
			return e
		}
		if same > 0 {
			return ErrConflict
		}
		if kept >= 100000 {
			return ErrCapacity
		}
		return write(ctx, tx, "INSERT INTO lifecycle_records(id,base,started,updated) VALUES(?,?,?,?)", event.ID, marshal(event), started, now)
	})
	if e != nil {
		return nil, e
	}
	return s.ResumeOperation(event.ID), nil
}

// ResumeOperation is an operation begun earlier and not yet finished.
func (s *journal) ResumeOperation(id string) *Operation { return &Operation{journal: s, id: id} }

// onlyOnce is ErrConflict for a step of an operation that was already made.
func onlyOnce(changed int64, e error) error {
	if e == nil && changed != 1 {
		e = ErrConflict
	}
	return e
}

func (o *Operation) Started(ctx context.Context) error {
	now := encodeTime(o.journal.now())
	return onlyOnce(changed(ctx, o.journal.db, "UPDATE lifecycle_records SET started=?,updated=? WHERE id=? AND started=0 AND terminal IS NULL", now, now, o.id))
}
func (o *Operation) Finish(ctx context.Context, kind string, outcome Outcome, effects, reason string) error {
	return o.finish(ctx, kind, outcome, effects, reason, nil)
}
func (o *Operation) FinishWithChanges(ctx context.Context, kind string, outcome Outcome, effects, reason string, changed bool) error {
	return o.finish(ctx, kind, outcome, effects, reason, &changed)
}
func (o *Operation) finish(ctx context.Context, kind string, outcome Outcome, effects, reason string, detected *bool) error {
	if !slices.Contains([]string{OperationCompleted, OperationUnknown, OperationRejected}, kind) {
		return ErrInvalid
	}
	var event Event
	if e := one(ctx, o.journal.db, "SELECT base FROM lifecycle_records WHERE id=?", o.id).into(jsonColumn{&event}); e != nil {
		return e
	}
	event.ID = o.id + ":terminal"
	event.Type = kind
	event.Outcome = outcome
	event.Effects = effects
	event.ChangesDetected = detected
	event.Reason = reason
	event.Version, event.Snapshots = o.version, o.snapshots
	event.OccurredAt = o.journal.now()
	// Many long service names could outgrow the limit; the outcome stays.
	for len(event.Snapshots) > 0 && !validEvent(event) {
		event.Snapshots = event.Snapshots[:len(event.Snapshots)-1]
	}
	if !validEvent(event) {
		return ErrInvalid
	}
	return onlyOnce(changed(ctx, o.journal.db, "UPDATE lifecycle_records SET terminal=?,updated=? WHERE id=? AND terminal IS NULL", marshal(event), encodeTime(o.journal.now()), o.id))
}

// lifecycleRecord is what the journal has of an operation.
type lifecycleRecord struct {
	id             string
	base, terminal []byte
	started        int64
	// what was published of it
	acceptedSent, startedSent, terminalSent bool
}

func (s *journal) lifecycleRecords(ctx context.Context, where string) ([]lifecycleRecord, error) {
	return all(ctx, s.db, func(r *lifecycleRecord) []any {
		return []any{&r.id, &r.base, &r.started, &r.terminal, &r.acceptedSent, &r.startedSent, &r.terminalSent}
	}, "SELECT id,base,started,terminal,accepted_sent,started_sent,terminal_sent FROM lifecycle_records WHERE "+where)
}

func (s *journal) recoverOperations(ctx context.Context) error {
	pending, e := s.lifecycleRecords(ctx, `terminal IS NULL AND id NOT IN
 (SELECT id FROM incoming_requests WHERE status='running' AND json_extract(CAST(record AS TEXT),'$.deploy') IS NOT NULL
 OR status='waiting' OR status='accepted' AND json_extract(CAST(record AS TEXT),'$.resumed') IS NOT NULL)`)
	if e != nil {
		return e
	}
	for _, r := range pending {
		kind, outcome, effects, reason := OperationRejected, OutcomeUnavailable, "none", ReasonNeverStarted
		if r.started != 0 {
			kind, outcome, effects, reason = OperationUnknown, OutcomeUnknown, "unknown", ReasonInterrupted
			var base Event
			if e := json.Unmarshal(r.base, &base); e != nil {
				return storage(e)
			}
			if base.Action == "plan" {
				effects = "none"
			}
		}
		if e := s.ResumeOperation(r.id).Finish(ctx, kind, outcome, effects, reason); e != nil {
			return e
		}
	}
	return nil
}

// gitEvents are the events a Git pull is told as besides an operation's.
var gitEvents = map[string]string{
	OperationStarted:   "git.sync.started",
	OperationCompleted: "git.sync.completed",
	OperationUnknown:   "git.sync.outcome_unknown",
	OperationRejected:  "git.sync.failed",
}

// reconcileOperations closes the commit-to-fanout crash window without replaying
// the underlying action. Each transition has an immutable deterministic ID.
func (s *journal) reconcileOperations(ctx context.Context) error {
	if e := s.reconcileRejectedRequests(ctx); e != nil {
		return e
	}
	batch, e := s.lifecycleRecords(ctx, "accepted_sent=0 OR (started>0 AND started_sent=0) OR (terminal IS NOT NULL AND terminal_sent=0) ORDER BY updated LIMIT 100")
	if e != nil {
		return e
	}
	for _, r := range batch {
		var base, terminal Event
		if json.Unmarshal(r.base, &base) != nil || len(r.terminal) > 0 && json.Unmarshal(r.terminal, &terminal) != nil {
			return storage(errDamaged)
		}
		tell := func(event Event, column string) error {
			if e := s.outbox.Publish(ctx, event); e != nil {
				return e
			}
			if git := gitEvents[event.Type]; git != "" && event.Action == "git-sync" {
				event.ID, event.Type = event.ID+":git", git
				if e := s.outbox.Publish(ctx, event); e != nil {
					return e
				}
			}
			return write(ctx, s.db, "UPDATE lifecycle_records SET "+column+"=1 WHERE id=?", r.id)
		}
		if !r.acceptedSent {
			accepted := base
			accepted.ID = r.id + ":accepted"
			if e := tell(accepted, "accepted_sent"); e != nil {
				return e
			}
		}
		if r.started > 0 && !r.startedSent {
			started := base
			started.ID, started.Type, started.OccurredAt = r.id+":started", OperationStarted, time.UnixMilli(r.started).UTC()
			if e := tell(started, "started_sent"); e != nil {
				return e
			}
		}
		if len(r.terminal) > 0 && !r.terminalSent {
			if e := tell(terminal, "terminal_sent"); e != nil {
				return e
			}
		}
	}
	return nil
}

func (s *journal) recordRejectedRequest(ctx context.Context, r IncomingRequest) error {
	t := r.Binding
	op, e := s.BeginOperation(ctx, Event{ID: r.ID, Stack: Resource{ID: t.StackID, Kind: "stack"}, Source: Resource{Kind: "unknown"}, Target: Resource{ID: t.TargetID, Kind: "unknown"}, Action: t.EventAction()})
	if errors.Is(e, ErrConflict) {
		return nil
	}
	if e != nil {
		return e
	}
	return op.Finish(ctx, OperationRejected, OutcomeUnavailable, "none", r.Reason)
}

func (s *journal) reconcileRejectedRequests(ctx context.Context) error {
	batch, e := requestsWhere(ctx, s.db, "status='rejected' AND NOT EXISTS(SELECT 1 FROM lifecycle_records o WHERE o.id=incoming_requests.id) ORDER BY created LIMIT 100")
	if e != nil {
		return e
	}
	for _, r := range batch {
		if e := s.recordRejectedRequest(ctx, r); e != nil {
			if errors.Is(e, ErrCapacity) {
				return nil
			}
			return e
		}
	}
	return nil
}
