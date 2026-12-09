package webhooks

import (
	"testing"
	"time"
)

func TestDailyScheduleWallTime(t *testing.T) {
	for _, tc := range []struct{ at, zone, utc, slot string }{{"01:30", "America/New_York", "2025-11-02T05:30:00Z", "2025-11-02"}, {"01:30", "America/New_York", "2025-11-02T06:30:59Z", "2025-11-02"}, {"02:30", "America/New_York", "2025-03-09T07:30:00Z", ""}, {"02:30", "America/New_York", "2025-03-10T06:30:00Z", "2025-03-10"}, {"00:15", "Asia/Kathmandu", "2025-10-01T18:30:00Z", "2025-10-02"}, {"10:15", "UTC", "2025-10-01T10:16:00Z", ""}} {
		now, e := time.Parse(time.RFC3339, tc.utc)
		if e != nil {
			t.Fatal(e)
		}
		slot, due, e := (DailySchedule{tc.at, tc.zone}).slot(now)
		if e != nil || slot != tc.slot || due != (tc.slot != "") {
			t.Errorf("%+v => %q %t %v", tc, slot, due, e)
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
