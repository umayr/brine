package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"time"
)

const observationSchema = `CREATE TABLE IF NOT EXISTS observations(id TEXT PRIMARY KEY,value BLOB NOT NULL,base BLOB NOT NULL,target TEXT NOT NULL,updated INTEGER NOT NULL);`

// Value is nil unless the source actually reported a value. Empty reported
// strings remain distinct from unavailable and explicitly unconfigured health.
type Observation struct {
	Availability string  `json:"availability"`
	Value        *string `json:"value"`
}
type ObservationChange struct {
	Previous Observation `json:"previous"`
	Current  Observation `json:"current"`
}

func validObservation(v Observation) bool {
	return contains([]string{"reported", "unavailable", "not_configured", "empty"}, v.Availability) && ((v.Availability == "reported" && v.Value != nil && len(*v.Value) <= 1024) || (v.Availability != "reported" && v.Value == nil))
}

// Reading is one thing that was read of a target. Key names it, and Event says
// what it is about.
type Reading struct {
	Key         string
	Event       Event
	Observation Observation
}

// MaxObserved is the most containers of one target that are observed; above it
// none are, and Needs attention says so.
const MaxObserved = 1024

// observationRefresh is how often an unchanged reading is written all the same.
// prune forgets one that was not written for the retention, a day at least.
const observationRefresh = 6 * time.Hour

// Observe takes one round of readings of a target. In one transaction it
// advances the baseline of each that changed and journals the transition; a
// round that changes nothing writes nothing. whole says that the target was read
// completely, so that what else was known of it is unavailable now, which is
// never stopped or removed. A first reading establishes a baseline, not a
// fabricated change.
func (s *Service) Observe(ctx context.Context, target string, readings []Reading, whole bool) error {
	if !validID(target) {
		return ErrInvalid
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return storage(e)
	}
	defer tx.Rollback()
	type baseline struct {
		value, base []byte
		updated     int64
	}
	known := map[string]baseline{}
	rows, e := tx.QueryContext(ctx, "SELECT id,value,base,updated FROM observations WHERE target=?", target)
	if e != nil {
		return storage(e)
	}
	for rows.Next() {
		var id string
		var b baseline
		if e := rows.Scan(&id, &b.value, &b.base, &b.updated); e != nil {
			rows.Close()
			return storage(e)
		}
		known[id] = b
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return storage(e)
	}
	seen := map[string]bool{}
	for _, r := range readings {
		seen[r.Key] = true
	}
	for id, b := range known {
		if !whole || seen[id] {
			continue
		}
		var base Event
		var last Observation
		if json.Unmarshal(b.base, &base) != nil || json.Unmarshal(b.value, &last) != nil || !validObservation(last) {
			return storage(errDamaged)
		}
		if last.Availability != "unavailable" && base.Type != "target.connectivity_changed" && base.Type != "target.capabilities_changed" {
			readings = append(readings, Reading{id, base, Observation{Availability: "unavailable"}})
		}
	}
	now := s.now()
	var added, changed []Reading
	var events []Event
	for _, r := range readings {
		if !validID(r.Key) || !validObservation(r.Observation) || r.Event.Target.ID != target || !contains(observedTypes, r.Event.Type) {
			return ErrInvalid
		}
		event := r.Event
		event.ID, event.SchemaVersion, event.OccurredAt = newID("obs_"), 1, now
		b, ok := known[r.Key]
		switch {
		case !ok:
			added = append(added, r)
		case !bytes.Equal(b.value, marshal(r.Observation)):
			var last Observation
			if json.Unmarshal(b.value, &last) != nil || !validObservation(last) {
				return storage(errDamaged)
			}
			event.Observation = &ObservationChange{Previous: last, Current: r.Observation}
			events = append(events, event)
			changed = append(changed, r)
		case !bytes.Equal(b.base, marshal(r.Event)) || now.Sub(time.UnixMilli(b.updated)) >= observationRefresh:
			changed = append(changed, r)
		}
		if !validEvent(event) {
			return ErrInvalid
		}
	}
	if len(added)+len(changed) == 0 {
		return nil
	}
	var count int
	if len(added) > 0 {
		if e := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM observations").Scan(&count); e != nil {
			return storage(e)
		}
	}
	if count+len(added) > 100000 {
		return ErrCapacity
	}
	if len(events) > 0 {
		if _, e = tx.ExecContext(ctx, "DELETE FROM metadata_mutations WHERE state IN ('published','aborted')"); e != nil {
			return storage(e)
		}
		if e := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM metadata_mutations").Scan(&count); e != nil {
			return storage(e)
		}
		if count+len(events) > 100000 {
			return ErrCapacity
		}
	}
	at := encodeTime(now)
	for _, event := range events {
		if _, e = tx.ExecContext(ctx, "INSERT INTO metadata_mutations(id,name,stack_id,before_head,kind,events,state,created,updated) VALUES(?,?,?,'','observation',?,'committed',?,?)", event.ID, "observation", target, marshal([]Event{event}), at, at); e != nil {
			return storage(e)
		}
	}
	for _, r := range append(added, changed...) {
		if _, e = tx.ExecContext(ctx, "INSERT INTO observations(id,value,base,target,updated) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET value=excluded.value,base=excluded.base,updated=excluded.updated", r.Key, marshal(r.Observation), marshal(r.Event), target, at); e != nil {
			return storage(e)
		}
	}
	return storage(tx.Commit())
}

var observedTypes = []string{"container.state_changed", "container.health_changed", "stack.health_changed", "target.connectivity_changed", "target.capabilities_changed"}
