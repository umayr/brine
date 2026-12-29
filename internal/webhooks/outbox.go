package webhooks

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

func validEvent(e Event) bool {
	return e.ID != "" && len(e.ID) <= 256 && e.SchemaVersion == 1 && knownEvent(e.Type) && !e.OccurredAt.IsZero() && len(e.OperationID) <= 256 && len(e.Action) <= 64 && len(e.Outcome) <= 128 && len(e.Reason) <= 128 && len(marshal(e)) <= 4096
}

func (s *outbox) Publish(ctx context.Context, event Event) error { return s.publish(ctx, event, "") }
func (s *outbox) publish(ctx context.Context, event Event, only string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return s.publishTx(ctx, tx, event, only) })
}

// publishTx stores an event, its deliveries and its alerts in tx. An event that
// no endpoint takes and no alert is made of is not stored. While there is no
// room for its deliveries they wait, and its alerts do not. While webhooks are off
// no endpoint takes it. A test, for the endpoint only, returns ErrCapacity or
// ErrOff instead.
func (s *outbox) publishTx(ctx context.Context, tx *sql.Tx, event Event, only string) error {
	if !validEvent(event) {
		return ErrInvalid
	}
	payload := marshal(event)
	var previous []byte
	e := one(ctx, tx, "SELECT payload FROM events WHERE id=?", event.ID).into(&previous)
	if e == nil {
		if bytes.Equal(previous, payload) {
			return nil
		}
		return ErrConflict
	}
	if !errors.Is(e, ErrNotFound) {
		return e
	}
	var to []receiver
	switch {
	case s.on():
		if to, e = receivers(ctx, tx, event, only); e != nil {
			return e
		}
	case only != "":
		return ErrOff
	}
	room := true
	if len(to) > 0 {
		if room, e = s.room(ctx, tx, len(to)); e != nil {
			return e
		}
	}
	var alerts []alertChange
	switch {
	case only == "":
		alerts = alertChanges(event)
	case len(to) == 0:
		return ErrConflict
	case !room:
		return ErrCapacity
	}
	if len(to)+len(alerts) == 0 {
		return nil
	}
	if e := write(ctx, tx, "INSERT INTO events(id,payload,created) VALUES(?,?,?)", event.ID, payload, encodeTime(s.now())); e != nil {
		return e
	}
	if room {
		e = s.addDeliveries(ctx, tx, event.ID, to)
	} else {
		e = write(ctx, tx, "INSERT INTO waiting_events(id) SELECT ? WHERE (SELECT COUNT(*) FROM waiting_events)<?", event.ID, maxDeliveries)
	}
	if e != nil {
		return e
	}
	s.alerts.recordAlerts(ctx, tx, alerts)
	return nil
}

// maxDeliveries is the most deliveries kept, and the most events that wait for
// room among them.
const maxDeliveries = 100000

type receiver struct {
	Endpoint
	secret []byte
}

// receivers are the endpoints that take event, or the one with the ID only.
func receivers(ctx context.Context, tx *sql.Tx, event Event, only string) ([]receiver, error) {
	to, e := all(ctx, tx, func(r *receiver) []any { return []any{jsonColumn{&r.Endpoint}, &r.secret} }, "SELECT config,secret FROM endpoints")
	return slices.DeleteFunc(to, func(r receiver) bool {
		takes := only == r.ID || only == "" && slices.Contains(r.Events, event.Type) && (len(r.Stacks) == 0 || slices.Contains(r.Stacks, event.Stack.ID))
		return !r.Enabled || !takes
	}), e
}

// room says whether n more deliveries can be stored.
func (s *outbox) room(ctx context.Context, tx *sql.Tx, n int) (bool, error) {
	var pending, kept int
	e := one(ctx, tx, "SELECT (SELECT COUNT(*) FROM deliveries WHERE status IN ('pending','sending')),(SELECT COUNT(*) FROM deliveries)").into(&pending, &kept)
	return e == nil && pending+n <= s.cfg.MaxPending && kept+n <= maxDeliveries, e
}

func (s *outbox) addDeliveries(ctx context.Context, tx *sql.Tx, event string, to []receiver) error {
	now := encodeTime(s.now())
	for _, r := range to {
		if e := write(ctx, tx, "INSERT INTO deliveries(id,endpoint_id,event_id,url,secret,status,next_at,created,updated) VALUES(?,?,?,?,?,'pending',?,?,?)", newID("del_"), r.ID, event, r.URL, r.secret, now, now, now); e != nil {
			return e
		}
	}
	return nil
}

// deliverWaiting makes the deliveries of the events that waited for room, the
// oldest first, for the endpoints that take them now.
func (s *outbox) deliverWaiting(ctx context.Context) error {
	for more := true; more; {
		e := s.inTx(ctx, func(tx *sql.Tx) (e error) {
			more, e = s.deliverOldest(ctx, tx)
			return e
		})
		if e != nil {
			return e
		}
	}
	return nil
}

// oldestWaiting asks for each waiting event by its ID: a plain JOIN lets SQLite
// read every stored event instead, once a second. Events of one moment are
// taken as they were stored.
const oldestWaiting = "SELECT payload FROM waiting_events CROSS JOIN events USING(id) ORDER BY created,events.rowid LIMIT 1"

func (s *outbox) deliverOldest(ctx context.Context, tx *sql.Tx) (bool, error) {
	var event Event
	e := one(ctx, tx, oldestWaiting).into(jsonColumn{&event})
	if errors.Is(e, ErrNotFound) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	to, e := receivers(ctx, tx, event, "")
	if e != nil {
		return false, e
	}
	if room, e := s.room(ctx, tx, len(to)); e != nil || !room {
		return false, e
	}
	if e := s.addDeliveries(ctx, tx, event.ID, to); e != nil {
		return false, e
	}
	return true, write(ctx, tx, "DELETE FROM waiting_events WHERE id=?", event.ID)
}

func (s *outbox) Test(ctx context.Context, id string) (Delivery, error) {
	ep, _, e := endpoint(ctx, s.db, id)
	if e != nil {
		return Delivery{}, e
	}
	if !ep.Enabled {
		return Delivery{}, ErrConflict
	}
	event := Event{ID: newID("evt_"), SchemaVersion: 1, Type: "webhook.test", OccurredAt: s.now(), Reason: "operator_test"}
	if e = s.publish(ctx, event, id); e != nil {
		return Delivery{}, e
	}
	made, e := s.deliveries(ctx, "WHERE d.endpoint_id=? AND d.event_id=?", id, event.ID)
	if e != nil || len(made) == 0 {
		return Delivery{}, storage(cmp.Or(e, sql.ErrNoRows))
	}
	return made[0], nil
}

func (s *outbox) Deliveries(ctx context.Context, endpointID string) ([]Delivery, error) {
	const newest = " ORDER BY d.created DESC,d.id LIMIT 200"
	if endpointID == "" {
		return s.deliveries(ctx, newest)
	}
	return s.deliveries(ctx, "WHERE d.endpoint_id=?"+newest, endpointID)
}

func (s *outbox) deliveries(ctx context.Context, where string, args ...any) ([]Delivery, error) {
	out, e := all(ctx, s.db, func(d *Delivery) []any {
		return []any{&d.ID, &d.EndpointID, jsonColumn{&d.Event}, &d.Status, &d.Attempts, &d.HTTPStatus, &d.ErrorCategory, timeColumn{&d.NextAttemptAt}, timeColumn{&d.CreatedAt}, timeColumn{&d.UpdatedAt}}
	}, "SELECT d.id,d.endpoint_id,e.payload,d.status,d.attempts,d.http_status,d.error_category,d.next_at,d.created,d.updated FROM deliveries d JOIN events e ON e.id=d.event_id "+where, args...)
	for i := range out {
		if out[i].Status != DeliveryPending {
			out[i].NextAttemptAt = time.Time{}
		}
	}
	return out, e
}

func (s *outbox) Attempts(ctx context.Context, id string) ([]Attempt, error) {
	if n, e := count(ctx, s.db, "SELECT COUNT(*) FROM deliveries WHERE id=?", id); e != nil || n == 0 {
		return nil, cmp.Or(e, ErrNotFound)
	}
	return all(ctx, s.db, func(a *Attempt) []any {
		return []any{&a.Number, timeColumn{&a.At}, &a.DurationMS, &a.HTTPStatus, &a.ErrorCategory}
	}, "SELECT number,at,duration,http_status,error_category FROM attempts WHERE delivery_id=? ORDER BY number LIMIT 100", id)
}

// Redeliver preserves immutable event identity but never reuses a retired URL
// or signing credential. Attempt history is retained; the total stays bounded.
func (s *outbox) Redeliver(ctx context.Context, id string) error {
	if !s.on() {
		return ErrOff
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var to, url string
		var status DeliveryStatus
		var secret []byte
		var attempts int
		if e := one(ctx, tx, "SELECT endpoint_id,url,status,secret,attempts FROM deliveries WHERE id=?", id).into(&to, &url, &status, &secret, &attempts); e != nil {
			return e
		}
		if status == DeliverySending || status == DeliveryPending || attempts >= 100 {
			return ErrConflict
		}
		ep, current, e := endpoint(ctx, tx, to)
		if errors.Is(e, ErrNotFound) {
			return ErrConflict
		}
		if e != nil {
			return e
		}
		if !ep.Enabled || ep.URL != url || !bytes.Equal(secret, current) {
			return ErrConflict
		}
		if n, e := count(ctx, tx, "SELECT COUNT(*) FROM deliveries WHERE status IN ('pending','sending')"); e != nil || n >= s.cfg.MaxPending {
			return cmp.Or(e, ErrCapacity)
		}
		now := encodeTime(s.now())
		return write(ctx, tx, "UPDATE deliveries SET status='pending',next_at=?,updated=?,http_status=0,error_category='operator_redelivery' WHERE id=?", now, now, id)
	})
}
