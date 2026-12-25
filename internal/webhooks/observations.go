package webhooks

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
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
	return slices.Contains([]string{"reported", "unavailable", "not_configured", "empty"}, v.Availability) && ((v.Availability == "reported" && v.Value != nil && len(*v.Value) <= 1024) || (v.Availability != "reported" && v.Value == nil))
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
func (s *journal) Observe(ctx context.Context, target string, readings []Reading, whole bool) error {
	if !validID(target) {
		return ErrInvalid
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		type baseline struct {
			id          string
			value, base []byte
			updated     time.Time
		}
		rows, e := all(ctx, tx, func(b *baseline) []any { return []any{&b.id, &b.value, &b.base, timeColumn{&b.updated}} }, "SELECT id,value,base,updated FROM observations WHERE target=?", target)
		if e != nil {
			return e
		}
		seen, known := map[string]bool{}, map[string]baseline{}
		for _, r := range readings {
			seen[r.Key] = true
		}
		for _, b := range rows {
			known[b.id] = b
			if !whole || seen[b.id] {
				continue
			}
			var base Event
			var last Observation
			if json.Unmarshal(b.base, &base) != nil || json.Unmarshal(b.value, &last) != nil || !validObservation(last) {
				return storage(errDamaged)
			}
			if last.Availability != "unavailable" && base.Type != "target.connectivity_changed" && base.Type != "target.capabilities_changed" {
				readings = append(readings, Reading{b.id, base, Observation{Availability: "unavailable"}})
			}
		}
		now := s.now()
		var changed []Reading
		var events []Event
		added := 0
		for _, r := range readings {
			if !validID(r.Key) || !validObservation(r.Observation) || r.Event.Target.ID != target || !slices.Contains(observedTypes, r.Event.Type) {
				return ErrInvalid
			}
			event := r.Event
			event.ID, event.SchemaVersion, event.OccurredAt = newID("obs_"), 1, now
			b, ok := known[r.Key]
			switch {
			case !ok:
				added++
				changed = append(changed, r)
			case !bytes.Equal(b.value, marshal(r.Observation)):
				var last Observation
				if json.Unmarshal(b.value, &last) != nil || !validObservation(last) {
					return storage(errDamaged)
				}
				event.Observation = &ObservationChange{Previous: last, Current: r.Observation}
				events = append(events, event)
				changed = append(changed, r)
			case !bytes.Equal(b.base, marshal(r.Event)) || now.Sub(b.updated) >= observationRefresh:
				changed = append(changed, r)
			}
			if !validEvent(event) {
				return ErrInvalid
			}
		}
		if added > 0 {
			if n, e := count(ctx, tx, "SELECT COUNT(*) FROM observations"); e != nil || n+added > 100000 {
				return cmp.Or(e, ErrCapacity)
			}
		}
		if len(events) > 0 {
			if e := metadataRoom(ctx, tx, len(events)); e != nil {
				return e
			}
		}
		at := encodeTime(now)
		for _, event := range events {
			if e := write(ctx, tx, "INSERT INTO metadata_mutations(id,name,stack_id,before_head,kind,events,state,created,updated) VALUES(?,'observation',?,'','observation',?,'committed',?,?)", event.ID, target, marshal([]Event{event}), at, at); e != nil {
				return e
			}
		}
		for _, r := range changed {
			if e := write(ctx, tx, "INSERT INTO observations(id,value,base,target,updated) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET value=excluded.value,base=excluded.base,updated=excluded.updated", r.Key, marshal(r.Observation), marshal(r.Event), target, at); e != nil {
				return e
			}
		}
		return nil
	})
}

var observedTypes = []string{"container.state_changed", "container.health_changed", "stack.health_changed", "target.connectivity_changed", "target.capabilities_changed"}
