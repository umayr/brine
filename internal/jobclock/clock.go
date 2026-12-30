// Package jobclock is when a job with a schedule is due, and the time zone of a
// schedule that names none.
package jobclock

import (
	"errors"
	"path"
	"strings"
	"time"
	_ "time/tzdata" // Packaged Brine must not depend on the host's zoneinfo installation.

	"github.com/umayr/brine/dill/host"
)

// lateLimit is how long after its time a job may still be started.
const lateLimit = time.Hour

// LateLimit is how long after one of its times s may still start: an hour, or
// less where the next time is due sooner.
func LateLimit(s host.JobSchedule) time.Duration {
	if s.Every > 0 {
		return min(lateLimit, s.Every)
	}
	return lateLimit
}

var errZone = errors.New(`not a time zone: write an IANA name, such as "Europe/Berlin"`)

// Zone is the time zone of an IANA name. "Local" and "localtime" are whatever
// zone the machine is set to, and are none.
func Zone(name string) (*time.Location, error) {
	if name == "" || len(name) > 100 || name == "Local" || name == "localtime" || path.Clean(name) != name ||
		strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
		return nil, errZone
	}
	for _, c := range name {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.ContainsRune("/_+-", c)) {
			return nil, errZone
		}
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, errZone
	}
	return loc, nil
}

// days is more than the days between two times of any schedule.
const days = 16

// Latest is the newest of the times of s in loc that is not after now, or zero
// where s has none. A time the clocks skip is the first minute after the gap,
// and one they repeat is due once.
func Latest(s host.JobSchedule, loc *time.Location, now time.Time) time.Time {
	year, month, day := now.In(loc).Date()
	for back := range days {
		var newest time.Time
		for _, t := range timesOn(s, loc, year, month, day-back) {
			if !t.After(now) && t.After(newest) {
				newest = t
			}
		}
		if !newest.IsZero() {
			return newest
		}
	}
	return time.Time{}
}

// Next is the first of the times of s in loc that is after now, or zero where s
// has none.
func Next(s host.JobSchedule, loc *time.Location, now time.Time) time.Time {
	year, month, day := now.In(loc).Date()
	for ahead := range days {
		var first time.Time
		for _, t := range timesOn(s, loc, year, month, day+ahead) {
			if t.After(now) && (first.IsZero() || t.Before(first)) {
				first = t
			}
		}
		if !first.IsZero() {
			return first
		}
	}
	return time.Time{}
}

// timesOn are the times of s on one date of loc.
func timesOn(s host.JobSchedule, loc *time.Location, year int, month time.Month, day int) []time.Time {
	// The day of the week is that of the date asked for, whatever a change of
	// the clocks does to a time.
	weekday := time.Date(year, month, day, 12, 0, 0, 0, loc).Weekday()
	if s.Day != "" && s.Day != strings.ToLower(weekday.String()) {
		return nil
	}
	const dayMinutes = 24 * 60
	first, every := 0, int(s.Every/time.Minute)
	if s.At != "" {
		at, err := time.Parse("15:04", s.At)
		if err != nil {
			return nil
		}
		first = at.Hour()*60 + at.Minute()
	} else if every <= 0 {
		return nil
	}
	if every <= 0 {
		every = dayMinutes
	} else {
		// At is one of the day's times, not the first.
		first %= every
	}
	var out []time.Time
	for minute := first; minute < dayMinutes; minute += every {
		out = append(out, wallTime(year, month, day, minute, loc))
	}
	return out
}

// wallTime is when the clocks of loc read that minute of the day. Where the day
// has no such minute, Date gives one before or after the change of the clocks,
// and it is the change.
func wallTime(year int, month time.Month, day, minute int, loc *time.Location) time.Time {
	t := time.Date(year, month, day, minute/60, minute%60, 0, 0, loc)
	if t.Hour()*60+t.Minute() != minute {
		start, end := t.ZoneBounds()
		if t.Sub(start) < 24*time.Hour {
			return start
		}
		return end
	}
	return t
}
