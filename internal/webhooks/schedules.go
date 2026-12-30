package webhooks

import (
	"context"
	"database/sql"
	"path"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // Packaged Brine must not depend on the host's zoneinfo installation.
)

// DailySchedule runs in a named IANA zone, every day or on one day of the week.
// A time may start up to LateLimit late; one the clocks skip is the first minute
// after the gap. Both occurrences of a repeated DST minute share one durable
// local-date key.
type DailySchedule struct {
	At   string `json:"at"`
	Zone string `json:"zone"`
	// Day is one of UpdateDays for a weekly schedule, "" for a daily one.
	Day string `json:"day,omitempty"`
}

// on reports whether the schedule runs on that day of the week.
func (s DailySchedule) on(day time.Weekday) bool {
	return s.Day == "" || s.Day == strings.ToLower(day.String()[:3])
}

// Valid reports whether the time, zone and day are ones a schedule can have.
func (s DailySchedule) Valid() bool {
	_, e := s.location()
	return e == nil
}

func (s DailySchedule) location() (*time.Location, error) {
	at, e := time.Parse("15:04", s.At)
	if s.Day != "" && !slices.Contains(UpdateDays, s.Day) {
		return nil, ErrInvalid
	}
	if e != nil || at.Format("15:04") != s.At || len(s.Zone) > 100 || s.Zone == "" || s.Zone == "Local" || path.Clean(s.Zone) != s.Zone || strings.HasPrefix(s.Zone, "/") || strings.Contains(s.Zone, "..") {
		return nil, ErrInvalid
	}
	for _, c := range s.Zone {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("/_+-", c)) {
			return nil, ErrInvalid
		}
	}
	loc, e := time.LoadLocation(s.Zone)
	if e != nil {
		return nil, ErrInvalid
	}
	return loc, nil
}

// Latest is the newest of the schedule's times that is not after now.
func (s DailySchedule) Latest(now time.Time) (time.Time, error) {
	loc, e := s.location()
	if e != nil {
		return time.Time{}, e
	}
	at, e := time.Parse("15:04", s.At)
	if e != nil {
		return time.Time{}, ErrInvalid
	}
	local := now.In(loc)
	for day := local.Day(); ; day-- {
		slot := time.Date(local.Year(), local.Month(), day, at.Hour(), at.Minute(), 0, 0, loc)
		// Where the day has no such minute, Date gives one before or after the
		// change of the clocks.
		if slot.Format("15:04") != s.At {
			start, end := slot.ZoneBounds()
			if slot.Sub(start) < 24*time.Hour {
				slot = start
			} else {
				slot = end
			}
		}
		// The day is of the date asked for, whatever a change of the clocks did
		// to the time.
		if !slot.After(now) && s.on(time.Date(local.Year(), local.Month(), day, 12, 0, 0, 0, loc).Weekday()) {
			return slot, nil
		}
	}
}

// Next is the first of the schedule's times that is after now.
func (s DailySchedule) Next(now time.Time) (time.Time, error) {
	// Half a day at a step passes no time of a schedule by: none are so close.
	for step := 1; step <= 18; step++ {
		slot, err := s.Latest(now.Add(time.Duration(step) * 12 * time.Hour))
		if err != nil || slot.After(now) {
			return slot, err
		}
	}
	return time.Time{}, ErrInvalid
}

// LateLimit is how long after its time a schedule may still be queued, and how
// long any queued request waits for its stack before it is recorded as not run.
const LateLimit = time.Hour

// queueSchedules is called once per newly observed UTC minute by the single
// trigger worker. Each schedule's latest time gets one record: queued, or not
// run and why. It inserts the grant snapshot and local-date key atomically; the
// unique constraint keeps a day from running twice.
func (s *dispatching) queueSchedules(ctx context.Context, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		grants, e := records[Trigger](ctx, tx, `SELECT config FROM triggers WHERE json_type(CAST(config AS TEXT),'$.schedule')='object' ORDER BY id`)
		if e != nil {
			return e
		}
		for _, t := range grants {
			queue := s.queueDaily
			if t.Action == ActionAutoUpdate {
				queue = s.queueUpdate
			}
			if !t.Enabled || t.Expired(now) {
				continue
			}
			if e := queue(ctx, tx, t, now); e != nil {
				return e
			}
		}
		return nil
	})
}

func (s *dispatching) queueDaily(ctx context.Context, tx *sql.Tx, t Trigger, now time.Time) error {
	slot, e := t.Schedule.Latest(now)
	if e != nil {
		return storage(e)
	}
	// A schedule saved since then had no run to miss.
	if !t.UpdatedAt.Before(slot) {
		return nil
	}
	key := "daily:" + slot.Format("2006-01-02")
	if n, e := count(ctx, tx, `SELECT COUNT(*) FROM incoming_requests WHERE trigger_id=? AND idempotency_key=?`, t.ID, key); e != nil || n > 0 {
		return e
	}
	total, queued, e := queueSize(ctx, tx)
	if e != nil || total >= maxRequests {
		return e
	}
	// Work that is queued or running is waited for; an outcome nobody knows is
	// not.
	unresolved, e := count(ctx, tx, unresolvedRequests, t.StackID, t.TargetID)
	if e != nil {
		return e
	}
	r := IncomingRequest{ID: newID("req_"), TriggerID: t.ID, IdempotencyKey: key, Status: StatusCancelled, Binding: t, CreatedAt: slot.UTC(), UpdatedAt: now}
	switch {
	case now.Sub(slot) > LateLimit:
		r.Reason = ReasonScheduleMissed
	case unresolved > 0:
		r.Reason = ReasonScheduleBusy
	case queued >= maxQueued:
		r.Reason = ReasonQueueFull
	default:
		r.Status, r.Reason = StatusAccepted, ReasonScheduleDue
		if t.Action == ActionBackup {
			r.BackupID = backupID(now, r.ID)
		}
	}
	if e := saveRequest(ctx, tx, r, ""); e != nil || r.Status == StatusAccepted {
		return e
	}
	return s.publishSkipped(ctx, tx, r)
}

// publishSkipped says that a scheduled time passed without a run.
func (s *requests) publishSkipped(ctx context.Context, tx *sql.Tx, r IncomingRequest) error {
	t := r.Binding
	return s.journal.outbox.publishTx(ctx, tx, Event{ID: r.ID + ":skipped", SchemaVersion: 1, Type: "schedule.skipped", OccurredAt: s.now(), Stack: Resource{ID: t.StackID, Kind: "stack"}, Target: Resource{ID: t.TargetID}, Action: t.Action, Reason: r.Reason}, "")
}
