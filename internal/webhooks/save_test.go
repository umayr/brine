package webhooks

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// A save that failed is told as a failed backup; one that was skipped is not.
func TestSaveAlerts(t *testing.T) {
	t.Parallel()
	of := func(typ string, outcome Outcome, reason string) (kinds []string) {
		for _, c := range alertChanges(Event{Type: typ, Action: ActionBackup, Outcome: outcome, Reason: reason}) {
			kinds = append(kinds, c.kinds...)
		}
		return kinds
	}
	if got := of(OperationRejected, "", ReasonNothingRunning); len(got) != 0 {
		t.Fatal("skipped", got)
	}
	for name, got := range map[string][]string{
		"failed":  of(OperationCompleted, "failure", "execution_failed"),
		"refused": of(OperationRejected, "", "variables_changed_since_deploy"),
		"unknown": of(OperationUnknown, "unknown", ""),
	} {
		if !slices.Contains(got, "backup_failed") {
			t.Fatal(name, got)
		}
	}
	if got := of(OperationCompleted, OutcomeSuccess, ""); len(got) != 0 {
		t.Fatal("saved", got)
	}
}

// A schedule may name a day, and one kept without is still daily.
func TestScheduleDay(t *testing.T) {
	t.Parallel()
	var daily, weekly DailySchedule
	if err := json.Unmarshal([]byte(`{"at":"03:00","zone":"UTC"}`), &daily); err != nil {
		t.Fatal(err)
	}
	if kept, err := json.Marshal(daily); err != nil || string(kept) != `{"at":"03:00","zone":"UTC"}` {
		t.Fatal(string(kept), err)
	}
	weekly = daily
	weekly.Day = "sun"
	now := time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC) // a Thursday
	for want, s := range map[time.Time]DailySchedule{
		time.Date(2030, 1, 10, 3, 0, 0, 0, time.UTC): daily,
		time.Date(2030, 1, 6, 3, 0, 0, 0, time.UTC):  weekly,
	} {
		if got, err := s.Latest(now); err != nil || !got.Equal(want) {
			t.Fatal(s.Day, got, err)
		}
	}
}

// A save is waited for as long as it may take.
func TestSaveRunTimeout(t *testing.T) {
	t.Parallel()
	s := &dispatching{}
	data := Trigger{Action: ActionBackup}
	job := Trigger{Action: ActionBackup, Job: "backup"}
	if !data.SavesData() || job.SavesData() || s.runTimeout(data) != saveRunTimeout || s.runTimeout(job) != backupRunTimeout {
		t.Fatal(s.runTimeout(data), s.runTimeout(job))
	}
}
