package webhooks

import (
	"path"
	"strings"
	"time"
	_ "time/tzdata" // Packaged Brine must not depend on the host's zoneinfo installation.
)

// DailySchedule runs in a named IANA zone. Only the current wall-clock minute
// is eligible; a missed or nonexistent minute is never made up. Both occurrences
// of a repeated DST minute share one durable local-date key.
type DailySchedule struct {
	At   string `json:"at"`
	Zone string `json:"zone"`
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
func (s DailySchedule) slot(now time.Time) (string, bool, error) {
	loc, e := s.location()
	if e != nil {
		return "", false, e
	}
	local := now.In(loc)
	if local.Format("15:04") != s.At {
		return "", false, nil
	}
	return local.Format("2006-01-02"), true, nil
}
