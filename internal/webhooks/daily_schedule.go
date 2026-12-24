package webhooks

import (
	"path"
	"strings"
	"time"
	_ "time/tzdata" // Packaged Brine must not depend on the host's zoneinfo installation.
)

// DailySchedule runs in a named IANA zone. A time may start up to lateLimit
// late; a minute the clocks skip is never made up. Both occurrences of a
// repeated DST minute share one durable local-date key.
type DailySchedule struct {
	At   string `json:"at"`
	Zone string `json:"zone"`
}

// Valid reports whether the time and zone are ones a schedule can have.
func (s DailySchedule) Valid() bool {
	_, e := s.location()
	return e == nil
}

func (s DailySchedule) location() (*time.Location, error) {
	at, e := time.Parse("15:04", s.At)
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

// Latest is the newest of the daily times that is not after now. skipped means
// the clocks went forward over that day's time, so it has no such minute.
func (s DailySchedule) Latest(now time.Time) (slot time.Time, skipped bool, e error) {
	loc, e := s.location()
	if e != nil {
		return slot, false, e
	}
	at, e := time.Parse("15:04", s.At)
	if e != nil {
		return slot, false, ErrInvalid
	}
	local := now.In(loc)
	for day := local.Day(); ; day-- {
		slot = time.Date(local.Year(), local.Month(), day, at.Hour(), at.Minute(), 0, 0, loc)
		if !slot.After(now) {
			return slot, slot.Format("15:04") != s.At, nil
		}
	}
}
