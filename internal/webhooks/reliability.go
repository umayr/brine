package webhooks

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Apps that Brine starts once their storage is back, and restarts when they stay
// unhealthy: the settings, what was tried, and the events. Package server decides.

const reliabilitySchema = `
CREATE TABLE IF NOT EXISTS reliability(stack TEXT PRIMARY KEY,value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS kept_apps(stack TEXT NOT NULL,target TEXT NOT NULL,value BLOB NOT NULL,PRIMARY KEY(stack,target));`

// The events of an app that needs a person although Brine tried, or could not.
const (
	StorageLate   = "stack.storage_late"
	StorageBack   = "stack.storage_back"
	RestartsSpent = "stack.restarts_spent"
)

// Reliability is what Brine does by itself for apps in trouble.
type Reliability struct {
	// StartHeld starts apps the engine held back once their storage is there.
	StartHeld bool `json:"start_held"`
	// AlertMinutes is how long an app waits before it is told.
	AlertMinutes int `json:"alert_minutes"`
	// Restart restarts services that are unhealthy for Minutes, at most Tries
	// times.
	Restart bool `json:"restart"`
	Minutes int  `json:"minutes"`
	Tries   int  `json:"tries"`
}

// StackReliability is what a stack does otherwise. Nil and zero follow the
// setting for all stacks.
type StackReliability struct {
	StartHeld *bool `json:"start_held,omitempty"`
	Restart   *bool `json:"restart,omitempty"`
	Minutes   int   `json:"minutes,omitempty"`
	Tries     int   `json:"tries,omitempty"`
}

// The bounds of the numbers.
const (
	MaxReliabilityMinutes = 1440
	MaxReliabilityTries   = 10
)

func reliabilityDefaults() Reliability {
	return Reliability{StartHeld: true, AlertMinutes: 10, Minutes: 5, Tries: 3}
}

func between(n, low, high int) bool { return n >= low && n <= high }

// Over is the setting as it holds for a stack.
func (r Reliability) Over(o StackReliability) Reliability {
	if o.StartHeld != nil {
		r.StartHeld = *o.StartHeld
	}
	if o.Restart != nil {
		r.Restart = *o.Restart
	}
	if o.Minutes > 0 {
		r.Minutes = o.Minutes
	}
	if o.Tries > 0 {
		r.Tries = o.Tries
	}
	return r
}

// Reliability is the setting for all stacks.
func (s *apps) Reliability(ctx context.Context) (Reliability, error) {
	out := reliabilityDefaults()
	err := s.readReliability(ctx, "", &out)
	return out.fromFile(s.file), err
}

// StackReliability is the stack's own part of it.
func (s *apps) StackReliability(ctx context.Context, stackID string) (StackReliability, error) {
	var out StackReliability
	return out, s.readReliability(ctx, stackID, &out)
}

// readReliability reads one row into out and leaves it as it is without one. A
// damaged row is an error: what was turned off is not taken as on.
func (s *apps) readReliability(ctx context.Context, stackID string, out any) error {
	return ifAny(one(ctx, s.db, "SELECT value FROM reliability WHERE stack=?", stackID).into(jsonColumn{out}))
}

// ifAny is no error where nothing is stored.
func ifAny(e error) error {
	if errors.Is(e, ErrNotFound) {
		return nil
	}
	return e
}

func (s *apps) SetReliability(ctx context.Context, r Reliability) error {
	if !between(r.AlertMinutes, 1, MaxReliabilityMinutes) || !between(r.Minutes, 1, MaxReliabilityMinutes) || !between(r.Tries, 1, MaxReliabilityTries) {
		return ErrInvalid
	}
	saved := reliabilityDefaults()
	_ = s.readReliability(ctx, "", &saved) // what cannot be read is replaced
	return s.writeReliability(ctx, "", r.keepSaved(saved, s.file))
}

func (s *apps) SetStackReliability(ctx context.Context, stackID string, r StackReliability) error {
	if stackID == "" || !between(r.Minutes, 0, MaxReliabilityMinutes) || !between(r.Tries, 0, MaxReliabilityTries) {
		return ErrInvalid
	}
	return s.writeReliability(ctx, stackID, r)
}

func (s *apps) writeReliability(ctx context.Context, stackID string, value any) error {
	return write(ctx, s.db, "INSERT INTO reliability(stack,value) VALUES(?,?) ON CONFLICT(stack) DO UPDATE SET value=excluded.value", stackID, marshal(value))
}

// KeptApp is what Brine tried for an app, and told of it. It outlasts a restart
// of Brine, so that the tries are not counted afresh.
type KeptApp struct {
	// Starts and Restarts are the tries that did not help, At the last of them.
	Starts   int       `json:"starts,omitempty"`
	Restarts int       `json:"restarts,omitempty"`
	At       time.Time `json:"at,omitzero"`
	// Joins are the tries to give services back the network they share, Joined
	// at the last of them.
	Joins  int       `json:"joins,omitempty"`
	Joined time.Time `json:"joined,omitzero"`
	// Storage and Spent are the reasons that were told and are not over.
	Storage string `json:"storage,omitempty"`
	Spent   string `json:"spent,omitempty"`
}

func (s *apps) KeptApp(ctx context.Context, stackID, targetID string) (KeptApp, error) {
	var out KeptApp
	e := ifAny(one(ctx, s.db, "SELECT value FROM kept_apps WHERE stack=? AND target=?", stackID, targetID).into(jsonColumn{&out}))
	return out, e
}

// KeepApp remembers k and publishes told, if it is not empty, in one step.
func (s *apps) KeepApp(ctx context.Context, stack, target Resource, k KeptApp, told, reason string, services []string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if told != "" {
			if e := s.publishApp(ctx, tx, told, stack, target, reason, services, nil); e != nil {
				return e
			}
		}
		if k == (KeptApp{}) {
			return write(ctx, tx, "DELETE FROM kept_apps WHERE stack=? AND target=?", stack.ID, target.ID)
		}
		return write(ctx, tx, "INSERT INTO kept_apps(stack,target,value) VALUES(?,?,?) ON CONFLICT(stack,target) DO UPDATE SET value=excluded.value", stack.ID, target.ID, marshal(k))
	})
}

// forgetReliability deletes what is kept of a deleted stack.
func (s *apps) forgetReliability(ctx context.Context, stackID string) error {
	for _, table := range []string{"reliability", "kept_apps"} {
		if e := write(ctx, s.db, "DELETE FROM "+table+" WHERE stack=?", stackID); e != nil {
			return e
		}
	}
	return nil
}

func storageSubject(stackID, targetID string) string { return "storage|" + stackID + "|" + targetID }

// lateWords is what an alert says of an app whose storage is late, by reason.
var lateWords = map[string]string{
	"missing":      "waits for its storage. Mount it on the host.",
	"unreadable":   "waits for its storage, which cannot be read. Check it on the host.",
	"starts_off":   "its storage is back, but Brine is set not to start it. Open the stack.",
	"held":         "its storage is back, but Brine may not start it now. Open the stack.",
	"start_failed": "its storage is back, but it did not start. Open the stack's History.",
	"gone":         "its storage is gone while it runs. Check it on the host, then restart the app.",
}
