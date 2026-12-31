package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	// A zone is known or not whatever zoneinfo the machine has.
	_ "time/tzdata"
)

// Schedule is when Brine runs a job, or saves a service's data, by itself. It
// is about the times only: no revision, digest of down hooks, label or
// snapshot's place covers it.
type Schedule struct {
	Every *GracePeriod `json:"every,omitempty"` // nil for a daily or weekly one
	At    string       `json:"at,omitempty"`    // "HH:MM"
	Day   string       `json:"day,omitempty"`   // a weekday
	Zone  string       `json:"zone,omitempty"`  // "" for that of Brine's settings
}

// Period is Every, and 0 without one.
func (s *Schedule) Period() time.Duration {
	if s.Every == nil {
		return 0
	}
	return time.Duration(*s.Every) * time.Second
}

var errEvery = errors.New("every must be 15.min, 30.min, 1.h, 2.h, 3.h, 4.h, 6.h or 12.h")

var (
	schedulePeriods = []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour,
		3 * time.Hour, 4 * time.Hour, 6 * time.Hour, 12 * time.Hour}
	weekdays  = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}
	clockTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
)

// CheckSchedule refuses what is no schedule. What is left out is 0 or "".
func CheckSchedule(every time.Duration, at, day, zone string) error {
	switch {
	case every != 0 && !slices.Contains(schedulePeriods, every):
		return errEvery
	case at != "" && !clockTime.MatchString(at):
		return errors.New(`at must be a time such as "07:40", from "00:00" to "23:59"`)
	case day != "" && !slices.Contains(weekdays, day):
		return errors.New(`day must be a weekday in lower case, such as "sunday"`)
	case every == 0 && at == "" && day == "":
		return errors.New(`schedule needs every or at: write every = 6.h, or at = "07:40"`)
	case day != "" && every != 0:
		return errors.New("schedule takes day or every, not both: leave out every for a weekly run, or leave out day")
	case day != "" && at == "":
		return errors.New(`schedule with day needs at: write at = "07:40"`)
	}
	if zone == "" {
		return nil
	}
	// "Local" and "localtime" are whatever zone the machine is set to.
	if _, err := time.LoadLocation(zone); err != nil || zone == "Local" || zone == "localtime" {
		return fmt.Errorf(`%q is not a time zone: write an IANA name, such as "Europe/Berlin", or leave zone out`, zone)
	}
	return nil
}

// check is [CheckSchedule] of what a recipe says.
func (s *Schedule) check() error {
	// A period of nothing is not one that was left out.
	if s.Every != nil && *s.Every == 0 {
		return errEvery
	}
	return CheckSchedule(s.Period(), s.At, s.Day, s.Zone)
}

func validateSchedule(name string, j *Job) error {
	if j.Schedule == nil {
		return nil
	}
	if j.Trigger != "manual" {
		return fmt.Errorf(`job %q: only a manual job can have a schedule: write trigger = "manual", or leave schedule out`, name)
	}
	if err := j.Schedule.check(); err != nil {
		return fmt.Errorf("job %q: %w", name, err)
	}
	return nil
}
