package webhooks

import (
	"testing"
	"time"
)

func TestDailyScheduleNext(t *testing.T) {
	t.Parallel()
	at := func(s string) time.Time {
		parsed, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	for _, c := range []struct {
		schedule  DailySchedule
		now, want string
	}{
		{DailySchedule{At: "07:40", Zone: "UTC"}, "2026-03-10T07:39:00Z", "2026-03-10T07:40:00Z"},
		{DailySchedule{At: "07:40", Zone: "UTC"}, "2026-03-10T07:40:00Z", "2026-03-11T07:40:00Z"},
		{DailySchedule{At: "09:00", Zone: "UTC", Day: "sun"}, "2026-03-09T00:00:00Z", "2026-03-15T09:00:00Z"},
		// The day the clocks go back has 25 hours.
		{DailySchedule{At: "00:30", Zone: "Europe/London"}, "2026-10-24T23:45:00Z", "2026-10-26T00:30:00Z"},
	} {
		got, err := c.schedule.Next(at(c.now))
		if err != nil || !got.Equal(at(c.want)) {
			t.Errorf("%+v after %s: %v %v, want %s", c.schedule, c.now, got, err, c.want)
		}
	}
	if _, err := (DailySchedule{At: "07:40", Zone: "Nowhere/Such"}).Next(time.Now()); err == nil {
		t.Error("a zone that is not there")
	}
}
