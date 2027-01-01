package webhooks

// A routine's address is an incoming webhook of no stack: the same address,
// secret, signature, delivery ID and rate limit. It queues nothing. An accepted
// delivery starts a run, and the request kept of it is what stops the same
// delivery from starting another. While webhooks are off it is refused.

import (
	"context"
	"database/sql"
	"errors"
)

// ActionRoutine is the action of a routine's address. Its trigger's StackID is
// the routine's ID, and it is not listed with the stacks' triggers.
const ActionRoutine = "routine"

// RoutineStarter is a dispatcher that can start a routine's run. It returns the
// run's ID, ErrBusy while a run is under way and ErrNotFound without the
// routine.
type RoutineStarter interface {
	StartRoutine(ctx context.Context, routine string) (string, error)
}

// RoutineHook is the routine's address, nil when it has none.
func (s *triggers) RoutineHook(ctx context.Context, routine string) (*Trigger, error) {
	return s.stackTrigger(ctx, routine, ActionRoutine)
}

// RoutineHooks are the addresses of all routines. Each StackID is a routine's.
func (s *triggers) RoutineHooks(ctx context.Context) ([]Trigger, error) {
	return records[Trigger](ctx, s.db, "SELECT config FROM triggers WHERE json_extract(CAST(config AS TEXT),'$.action')=? ORDER BY id", ActionRoutine)
}

// AddRoutineHook makes the routine's address and returns its secret, which is
// shown only now. A routine has one: ErrConflict where it has.
func (s *triggers) AddRoutineHook(ctx context.Context, routine, name string) (Trigger, string, error) {
	if !validID(routine) {
		return Trigger{}, "", ErrInvalid
	}
	now, secret := s.now(), newSecret()
	t := Trigger{ID: newID("trg_"), Name: name, StackID: routine, TargetID: ActionRoutine, Action: ActionRoutine, Enabled: true,
		NoEndDate: true, RequestsPerMinute: 5, Version: 1, CreatedAt: now, UpdatedAt: now}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		old, e := firstRecord[Trigger](ctx, tx, "SELECT config FROM triggers WHERE json_extract(CAST(config AS TEXT),'$.action')=? AND json_extract(CAST(config AS TEXT),'$.stack_id')=?", ActionRoutine, routine)
		if e != nil {
			return e
		}
		if old != nil {
			return ErrConflict
		}
		return write(ctx, tx, "INSERT INTO triggers(id,config,secret) VALUES(?,?,?)", t.ID, marshal(t), s.seal([]byte(secret)))
	})
	if err != nil {
		return Trigger{}, "", err
	}
	return t, secret, nil
}

// DeleteRoutineHook removes the routine's address, if it has one.
func (s *triggers) DeleteRoutineHook(ctx context.Context, routine string) error {
	t, err := s.RoutineHook(ctx, routine)
	if err != nil || t == nil {
		return err
	}
	return s.DeleteTrigger(ctx, t.ID, t.Version)
}

// startRoutine starts a run for an authenticated delivery, once for each of its
// IDs.
func (s *ingress) startRoutine(ctx context.Context, a admission, dispatcher TriggerDispatcher) (IncomingRequest, error) {
	var zero IncomingRequest
	starter, ok := dispatcher.(RoutineStarter)
	if !ok {
		return zero, ErrUnsupported
	}
	if before, e := a.earlier(ctx, s.db); !errors.Is(e, ErrNotFound) {
		// One without a run is still being started, or never was.
		if e == nil && before.OperationID == "" {
			e = ErrBusy
		}
		return before, e
	}
	if s.incoming.stopped() {
		return zero, errStorage
	}
	// Every attempt counts towards the limit, refused ones too.
	if e := s.reserveValidation(ctx, a.trigger); e != nil {
		return zero, e
	}
	// A run cannot be held as a stack's work is, so nothing is kept of it.
	if !s.on() {
		return zero, ErrOff
	}
	now := s.now()
	r := IncomingRequest{ID: newID("req_"), TriggerID: a.trigger.ID, IdempotencyKey: a.key, Status: StatusCompleted, Binding: a.trigger, CreatedAt: now, UpdatedAt: now}
	e := s.inTx(ctx, func(tx *sql.Tx) error {
		if stands, e := a.stands(ctx, tx); e != nil || !stands {
			return errors.Join(e, ErrConflict)
		}
		if e := queueRoom(ctx, tx); e != nil {
			return e
		}
		if e := saveRequest(ctx, tx, r, ""); e != nil {
			return e
		}
		return write(ctx, tx, "UPDATE incoming_requests SET digest=?,binding=? WHERE id=?", a.digest, a.config, r.ID)
	})
	if e != nil {
		return zero, e
	}
	// What was accepted is started, whether or not the sender waits for it.
	ctx = context.WithoutCancel(ctx)
	if r.OperationID, e = starter.StartRoutine(ctx, a.trigger.StackID); e != nil {
		// Nothing started, so the same delivery may be sent again.
		return zero, errors.Join(e, write(ctx, s.db, "DELETE FROM incoming_requests WHERE id=?", r.ID))
	}
	return r, s.inTx(ctx, func(tx *sql.Tx) error { return saveRequest(ctx, tx, r, StatusCompleted) })
}
