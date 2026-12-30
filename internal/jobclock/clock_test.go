package jobclock

import (
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/testutil"
)

func utc(value string) time.Time {
	at, err := time.Parse("2006-01-02 15:04", value)
	if err != nil {
		panic(err)
	}
	return at
}

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := Zone(name)
	testutil.OK(t, err)
	return loc
}

var intervals = []time.Duration{15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 3 * time.Hour, 4 * time.Hour, 6 * time.Hour, 12 * time.Hour}

func TestEachFormOfASchedule(t *testing.T) {
	t.Parallel()
	// 2030-01-02 is a Wednesday.
	now := utc("2030-01-02 12:19")
	for name, c := range map[string]struct {
		schedule     host.JobSchedule
		latest, next string
	}{
		"daily":               {host.JobSchedule{At: "07:40"}, "2030-01-02 07:40", "2030-01-03 07:40"},
		"daily, later today":  {host.JobSchedule{At: "23:50"}, "2030-01-01 23:50", "2030-01-02 23:50"},
		"weekly":              {host.JobSchedule{At: "07:40", Day: "sunday"}, "2029-12-30 07:40", "2030-01-06 07:40"},
		"weekly, today":       {host.JobSchedule{At: "12:19", Day: "wednesday"}, "2030-01-02 12:19", "2030-01-09 12:19"},
		"weekly, later today": {host.JobSchedule{At: "12:20", Day: "wednesday"}, "2029-12-26 12:20", "2030-01-02 12:20"},
		"every, from 00:00":   {host.JobSchedule{Every: 6 * time.Hour}, "2030-01-02 12:00", "2030-01-02 18:00"},
		"every, from at":      {host.JobSchedule{Every: 6 * time.Hour, At: "02:15"}, "2030-01-02 08:15", "2030-01-02 14:15"},
		// At is one of the day's times, not the first: those before it run too.
		"every, at late": {host.JobSchedule{Every: 3 * time.Hour, At: "23:50"}, "2030-01-02 11:50", "2030-01-02 14:50"},
	} {
		if got := Latest(c.schedule, time.UTC, now); !got.Equal(utc(c.latest)) {
			t.Errorf("%s: latest %s, want %s", name, got.UTC(), c.latest)
		}
		if got := Next(c.schedule, time.UTC, now); !got.Equal(utc(c.next)) {
			t.Errorf("%s: next %s, want %s", name, got.UTC(), c.next)
		}
	}
	for name, bad := range map[string]host.JobSchedule{"none": {}, "no time": {At: "7"}, "no day": {At: "07:40", Day: "sun"}} {
		if l, n := Latest(bad, time.UTC, now), Next(bad, time.UTC, now); !l.IsZero() || !n.IsZero() {
			t.Errorf("%s: %s %s", name, l, n)
		}
	}
}

func TestTheZoneOfASchedule(t *testing.T) {
	t.Parallel()
	got := Latest(host.JobSchedule{At: "07:40"}, zone(t, "Europe/Berlin"), utc("2030-01-02 07:00"))
	if !got.Equal(utc("2030-01-02 06:40")) || got.Format("15:04") != "07:40" {
		t.Error(got)
	}
	for _, bad := range []string{"", "Local", "localtime", "/etc/localtime", "Europe/../UTC", "Nowhere", ":Europe/Berlin", "CET-1CEST,M3.5.0"} {
		if _, err := Zone(bad); err == nil {
			t.Errorf("%q is taken for a zone", bad)
		}
	}
}

// Every form, minute by minute over both changes of the clocks: the newest due
// time never goes back, each comes once, Next names it before it comes, and none
// is missing for longer than the hour that the clocks repeat or skip.
func TestOverChangesOfTheClocks(t *testing.T) {
	t.Parallel()
	london := zone(t, "Europe/London")
	var schedules []host.JobSchedule
	for _, every := range intervals {
		schedules = append(schedules, host.JobSchedule{Every: every, At: "00:15"})
	}
	schedules = append(schedules, host.JobSchedule{At: "01:15"}, host.JobSchedule{At: "01:15", Day: "sunday"})
	for _, change := range []string{"2026-03-29 01:00", "2026-10-25 01:00"} {
		for _, s := range schedules {
			period := s.Every
			switch {
			case s.Day != "":
				period = 7 * 24 * time.Hour
			case period == 0:
				period = 24 * time.Hour
			}
			var last, next time.Time
			for now := utc(change).Add(-30 * time.Hour); now.Before(utc(change).Add(30 * time.Hour)); now = now.Add(time.Minute) {
				due := Latest(s, london, now)
				if due.IsZero() || due.After(now) || due.Before(last) {
					t.Fatalf("%+v at %s: %s after %s", s, now, due, last)
				}
				if !due.Equal(last) {
					if !next.IsZero() && !next.Equal(due) {
						t.Fatalf("%+v at %s: %s is due, and %s was said", s, now, due, next)
					}
					if gap := due.Sub(last); !last.IsZero() && gap > period+time.Hour {
						t.Fatalf("%+v: %s between %s and %s", s, gap, last, due)
					}
					last = due
				}
				next = Next(s, london, now)
			}
		}
	}
	hourly := host.JobSchedule{Every: time.Hour, At: "00:15"}
	for _, c := range []struct{ now, want string }{
		// 01:15 is skipped, and due when the clocks have gone on.
		{"2026-03-29 01:00", "2026-03-29 01:00"},
		{"2026-03-29 01:20", "2026-03-29 01:15"},
		// 01:15 comes twice and is due once: here the second time.
		{"2026-10-25 00:15", "2026-10-24 23:15"},
		{"2026-10-25 01:15", "2026-10-25 01:15"},
		{"2026-10-25 02:15", "2026-10-25 02:15"},
	} {
		if got := Latest(hourly, london, utc(c.now)); !got.Equal(utc(c.want)) {
			t.Errorf("%s: %s, want %s", c.now, got.UTC(), c.want)
		}
	}
	// A daily time in the hour that is skipped is the change itself.
	daily := host.JobSchedule{At: "01:30"}
	if got := Latest(daily, london, utc("2026-03-29 12:00")); !got.Equal(utc("2026-03-29 01:00")) {
		t.Error(got.UTC())
	}
}

func TestLateLimit(t *testing.T) {
	t.Parallel()
	for every, want := range map[time.Duration]time.Duration{0: time.Hour, 15 * time.Minute: 15 * time.Minute, 30 * time.Minute: 30 * time.Minute, 6 * time.Hour: time.Hour} {
		if got := LateLimit(host.JobSchedule{Every: every}); got != want {
			t.Errorf("every %s: %s", every, got)
		}
	}
}
