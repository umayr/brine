package webhooks

import (
	"testing"
	"time"
)

func TestDailyScheduleWallTime(t *testing.T) {
	for _, tc := range []struct {
		at, zone, utc, slot string
	}{
		{"01:30", "America/New_York", "2025-11-02T05:30:00Z", "2025-11-02T05:30:00Z"},
		// The repeated hour has the same time and so the same date.
		{"01:30", "America/New_York", "2025-11-02T06:30:59Z", "2025-11-02T05:30:00Z"},
		// The clocks go from 02:00 to 03:00, which is when 02:30 is due.
		{"02:30", "America/New_York", "2025-03-09T07:30:00Z", "2025-03-09T07:00:00Z"},
		{"02:30", "America/New_York", "2025-03-09T06:59:00Z", "2025-03-08T07:30:00Z"},
		{"02:30", "Europe/Berlin", "2025-03-30T01:00:00Z", "2025-03-30T01:00:00Z"},
		{"00:30", "Asia/Beirut", "2025-03-29T22:10:00Z", "2025-03-29T22:00:00Z"},
		{"02:30", "America/New_York", "2025-03-10T06:30:00Z", "2025-03-10T06:30:00Z"},
		{"00:15", "Asia/Kathmandu", "2025-10-01T18:30:00Z", "2025-10-01T18:30:00Z"},
		{"10:15", "UTC", "2025-10-01T10:14:00Z", "2025-09-30T10:15:00Z"},
		{"23:50", "UTC", "2025-10-01T00:05:00Z", "2025-09-30T23:50:00Z"},
	} {
		now, e := time.Parse(time.RFC3339, tc.utc)
		if e != nil {
			t.Fatal(e)
		}
		slot, e := (DailySchedule{tc.at, tc.zone}).Latest(now)
		if e != nil || slot.UTC().Format(time.RFC3339) != tc.slot {
			t.Errorf("%+v => %s %v", tc, slot.UTC(), e)
		}
	}
}
func TestDailyScheduleStrictInputs(t *testing.T) {
	for _, s := range []DailySchedule{{"1:30", "UTC"}, {"24:00", "UTC"}, {"10:00", "Local"}, {"10:00", "/etc/localtime"}, {"00:00", ""}, {"10:00", "../UTC"}, {"10:00", "Unknown/Zone"}} {
		if _, e := s.location(); e == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}
