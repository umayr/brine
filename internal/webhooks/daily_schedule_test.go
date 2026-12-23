package webhooks

import (
	"testing"
	"time"
)

func TestDailyScheduleWallTime(t *testing.T) {
	for _, tc := range []struct {
		at, zone, utc, slot string
		skipped             bool
	}{
		{"01:30", "America/New_York", "2025-11-02T05:30:00Z", "2025-11-02T05:30:00Z", false},
		// The repeated hour has the same time and so the same date.
		{"01:30", "America/New_York", "2025-11-02T06:30:59Z", "2025-11-02T05:30:00Z", false},
		{"02:30", "America/New_York", "2025-03-09T07:30:00Z", "2025-03-09T06:30:00Z", true},
		{"02:30", "America/New_York", "2025-03-10T06:30:00Z", "2025-03-10T06:30:00Z", false},
		{"00:15", "Asia/Kathmandu", "2025-10-01T18:30:00Z", "2025-10-01T18:30:00Z", false},
		{"10:15", "UTC", "2025-10-01T10:14:00Z", "2025-09-30T10:15:00Z", false},
		{"23:50", "UTC", "2025-10-01T00:05:00Z", "2025-09-30T23:50:00Z", false},
	} {
		now, e := time.Parse(time.RFC3339, tc.utc)
		if e != nil {
			t.Fatal(e)
		}
		slot, skipped, e := (DailySchedule{tc.at, tc.zone}).latest(now)
		if e != nil || slot.UTC().Format(time.RFC3339) != tc.slot || skipped != tc.skipped {
			t.Errorf("%+v => %s %t %v", tc, slot.UTC(), skipped, e)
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
