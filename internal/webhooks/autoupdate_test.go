package webhooks

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// ruleDispatcher offers changes and answers each run with result.
type ruleDispatcher struct {
	testDispatcher
	changes []UpdateChange
	busy    bool
	// busyBy, when set, marks only the named stacks busy.
	busyBy map[string]bool
}

func (d *ruleDispatcher) DueUpdates(context.Context, Trigger) []UpdateChange { return d.changes }
func (d *ruleDispatcher) Busy(_ context.Context, t Trigger) bool {
	if d.busyBy != nil {
		return d.busyBy[t.StackID]
	}
	return d.busy
}

func rule(stack string) Trigger {
	return Trigger{Name: "Updates of " + stack, StackID: stack, TargetID: "local", Action: ActionAutoUpdate, Enabled: true,
		Steps: []string{StepMinor, StepSame}, Days: UpdateDays, Until: "05:00", Schedule: &DailySchedule{At: "02:00", Zone: "UTC"}}
}

func change(image string) UpdateChange {
	return UpdateChange{Step: StepMinor, Service: "db", From: "db:1.0", To: image, Images: []string{"db " + image}}
}

// ruled is a service whose queue works for d.
type ruled struct {
	*Service
	d *ruleDispatcher
}

func ruleService(t *testing.T, d *ruleDispatcher) (ruled, *time.Time) {
	t.Helper()
	s := testService(t, 10)
	now := time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC) // a Tuesday
	s.now = func() time.Time { return now }
	return ruled{s, d}, &now
}

func saveRule(t *testing.T, s *Service, r Trigger) Trigger {
	t.Helper()
	saved, secret, err := s.SaveTrigger(context.Background(), r)
	if err != nil || secret != "" {
		t.Fatal(secret, err)
	}
	return saved
}

// queued are the requests of a rule, newest first.
func queued(t *testing.T, s ruled, id string) []IncomingRequest {
	t.Helper()
	testutil.OK(t, s.with(s.d).queueSchedules(context.Background(), s.now()))
	all, err := s.Requests(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func finish(t *testing.T, s ruled, result TriggerResult) IncomingRequest {
	t.Helper()
	r, err := s.with(s.d).claimIncoming(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, s.finishIncoming(r, result))
	return r
}

func TestRuleIsValidated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := ruleService(t, &ruleDispatcher{})
	for name, spoil := range map[string]func(*Trigger){
		"major":       func(r *Trigger) { r.Steps = []string{StepPatch, "major"} },
		"unclear":     func(r *Trigger) { r.Steps = []string{StepUnclear} },
		"no steps":    func(r *Trigger) { r.Steps = nil },
		"no days":     func(r *Trigger) { r.Days = nil },
		"unknown day": func(r *Trigger) { r.Days = []string{"monday"} },
		"no end":      func(r *Trigger) { r.Until = "" },
		"bad end":     func(r *Trigger) { r.Until = "25:00" },
		"bad zone":    func(r *Trigger) { r.Schedule = &DailySchedule{At: "02:00", Zone: "Nowhere/Here"} },
		"no schedule": func(r *Trigger) { r.Schedule = nil },
		"other action": func(r *Trigger) {
			r.Action = ActionUpdate
		},
	} {
		r := rule("p")
		spoil(&r)
		if _, _, err := s.SaveTrigger(ctx, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	saved := saveRule(t, s.Service, rule("p"))
	if !slices.Equal(saved.Steps, []string{StepSame, StepMinor}) || !saved.NoEndDate {
		t.Fatalf("%+v", saved)
	}
	if _, _, err := s.SaveTrigger(ctx, rule("p")); !errors.Is(err, ErrConflict) {
		t.Fatal("a second rule for the stack", err)
	}
	if got, err := s.UpdateRule(ctx, "p"); err != nil || got == nil || got.ID != saved.ID {
		t.Fatal(got, err)
	}
}

func TestRuleWindow(t *testing.T) {
	t.Parallel()
	night := rule("p")
	night.Schedule, night.Until, night.Days = &DailySchedule{At: "22:00", Zone: "Europe/Paris"}, "04:00", []string{"fri"}
	allDay := rule("p")
	allDay.Schedule, allDay.Until, allDay.Days = &DailySchedule{At: "00:00", Zone: "UTC"}, "00:00", []string{"sun"}
	for _, tc := range []struct {
		name string
		rule Trigger
		at   string
		open bool
	}{
		{"before", night, "2030-01-04T20:59:00Z", false},
		{"begins", night, "2030-01-04T21:00:00Z", true},
		{"the next morning counts for the day it began", night, "2030-01-05T02:59:00Z", true},
		{"ends", night, "2030-01-05T03:00:00Z", false},
		{"another day", night, "2030-01-05T22:00:00Z", false},
		{"a whole day begins", allDay, "2030-01-06T00:00:00Z", true},
		{"a whole day", allDay, "2030-01-06T23:59:00Z", true},
		{"a whole day ends", allDay, "2030-01-07T00:00:00Z", false},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		if _, open := tc.rule.window(at); open != tc.open {
			t.Errorf("%s: open %t", tc.name, open)
		}
	}
}

func TestRuleQueuesOnlyInItsWindow(t *testing.T) {
	t.Parallel()
	d := &ruleDispatcher{changes: []UpdateChange{change("db:1.1")}}
	s, now := ruleService(t, d)
	saved := saveRule(t, s.Service, rule("p"))
	if got := queued(t, s, saved.ID); len(got) != 0 {
		t.Fatal("queued before its window", got)
	}
	*now = now.Add(90 * time.Minute)
	d.busy = true
	if got := queued(t, s, saved.ID); len(got) != 0 {
		t.Fatal("queued while others work on the stack", got)
	}
	d.busy = false
	got := queued(t, s, saved.ID)
	if len(got) != 1 || got[0].Status != "accepted" || got[0].Change == nil || got[0].Change.To != "db:1.1" {
		t.Fatalf("%+v", got)
	}
	// Not started when the window ends: it waits for the next one, and nothing
	// is said to have been skipped.
	*now = now.Add(3 * time.Hour)
	r, err := s.with(s.d).claimIncoming(context.Background())
	if err != nil || r.Status != "cancelled" || r.Reason != "window_ended" {
		t.Fatal(r, err)
	}
	var skipped int
	if s.db.QueryRow("SELECT COUNT(*) FROM events").Scan(&skipped) != nil || skipped != 0 {
		t.Fatal("events", skipped)
	}
	if got := queued(t, s, saved.ID); len(got) != 1 {
		t.Fatal("queued after its window", got)
	}
	*now = now.Add(21 * time.Hour)
	if got := queued(t, s, saved.ID); len(got) != 2 {
		t.Fatal("not queued in the next window", got)
	}
}

func TestRuleUpdatesOneStackOfAHostAtATime(t *testing.T) {
	t.Parallel()
	d := &ruleDispatcher{changes: []UpdateChange{change("db:1.1")}}
	s, now := ruleService(t, d)
	first, second := saveRule(t, s.Service, rule("p")), saveRule(t, s.Service, rule("q"))
	elsewhere := rule("r")
	elsewhere.TargetID = "host_b"
	other := saveRule(t, s.Service, elsewhere)
	*now = now.Add(2 * time.Hour)
	if n := len(queued(t, s, first.ID)) + len(queued(t, s, second.ID)); n != 1 {
		t.Fatal("queued on one host:", n)
	}
	if len(queued(t, s, other.ID)) != 1 {
		t.Fatal("another host waits too")
	}
	finish(t, s, TriggerResult{Status: "completed", Outcome: "success"})
	finish(t, s, TriggerResult{Status: "completed", Outcome: "success"})
	if n := len(queued(t, s, first.ID)) + len(queued(t, s, second.ID)); n != 2 {
		t.Fatal("the second stack did not follow:", n)
	}
}

func foundationRules(t *testing.T, foundations []string, names ...string) (ruled, *time.Time, map[string]string) {
	t.Helper()
	d := &ruleDispatcher{changes: []UpdateChange{change("db:1.1")}}
	s, now := ruleService(t, d)
	s.cfg.Foundations = func() ([]string, error) { return foundations, nil }
	ids := map[string]string{}
	for _, name := range names {
		ids[name] = saveRule(t, s.Service, rule(name)).ID
	}
	return s, now, ids
}

func queueCounts(t *testing.T, s ruled, ids map[string]string, now time.Time) map[string]int {
	t.Helper()
	testutil.OK(t, s.with(s.d).queueSchedules(context.Background(), now))
	out := map[string]int{}
	for name, id := range ids {
		all, err := s.Requests(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = len(all)
	}
	return out
}

func TestFoundationUpdatesWaitForTheRestAndGoLastFirst(t *testing.T) {
	t.Parallel()
	s, now, ids := foundationRules(t, []string{"dns", "auth"}, "app", "auth", "dns")
	*now = now.Add(2 * time.Hour)
	if got := queueCounts(t, s, ids, *now); got["app"] != 1 || got["auth"] != 0 || got["dns"] != 0 {
		t.Fatalf("queued %v, want only app", got)
	}
	finish(t, s, TriggerResult{Status: "completed", Outcome: "success"})
	if got := queueCounts(t, s, ids, *now); got["app"] != 1 || got["auth"] != 1 || got["dns"] != 0 {
		t.Fatalf("queued %v, want auth next", got)
	}
	finish(t, s, TriggerResult{Status: "completed", Outcome: "success"})
	if got := queueCounts(t, s, ids, *now); got["app"] != 1 || got["auth"] != 1 || got["dns"] != 1 {
		t.Fatalf("queued %v, want dns last", got)
	}
}

func TestAFoundationWaitsForAnotherStackDue(t *testing.T) {
	t.Parallel()
	s, now, ids := foundationRules(t, []string{"dns"}, "app", "dns")
	s.d.busy = true
	*now = now.Add(2 * time.Hour)
	if got := queueCounts(t, s, ids, *now); got["app"] != 0 || got["dns"] != 0 {
		t.Fatalf("queued %v while app was busy", got)
	}
	s.d.busy = false
	if got := queueCounts(t, s, ids, *now); got["app"] != 1 || got["dns"] != 0 {
		t.Fatalf("queued %v, want app first", got)
	}
}

func TestAFoundationGoesInTheLastThirdOfItsWindow(t *testing.T) {
	t.Parallel()
	s, now, ids := foundationRules(t, []string{"dns"}, "app", "dns")
	*now = now.Add(2 * time.Hour) // 03:00, the window is 02:00 to 05:00
	if got := queueCounts(t, s, ids, *now); got["app"] != 1 || got["dns"] != 0 {
		t.Fatalf("queued %v at 03:00", got)
	}
	finish(t, s, TriggerResult{Status: "completed", Outcome: "success"})
	// Another update is due for the app, but it cannot queue yet: the
	// foundation waits for it before the last third, and not in the last third.
	s.d.changes = []UpdateChange{change("db:1.2")}
	s.d.busyBy = map[string]bool{"app": true}
	*now = time.Date(2030, 1, 1, 3, 59, 0, 0, time.UTC)
	if got := queueCounts(t, s, ids, *now); got["app"] != 1 || got["dns"] != 0 {
		t.Fatalf("dns queued before the last third: %v", got)
	}
	*now = time.Date(2030, 1, 1, 4, 1, 0, 0, time.UTC)
	if got := queueCounts(t, s, ids, *now); got["dns"] != 1 {
		t.Fatalf("dns held back past the last third: %v", got)
	}
}

func TestAFoundationStillWaitsForARunningUpdateInTheLastThird(t *testing.T) {
	t.Parallel()
	s, now, ids := foundationRules(t, []string{"dns"}, "app", "dns")
	*now = now.Add(2 * time.Hour)
	if got := queueCounts(t, s, ids, *now); got["app"] != 1 || got["dns"] != 0 {
		t.Fatalf("queued %v at 03:00", got)
	}
	if _, err := s.with(s.d).claimIncoming(context.Background()); err != nil {
		t.Fatal(err)
	}
	*now = time.Date(2030, 1, 1, 4, 1, 0, 0, time.UTC)
	if got := queueCounts(t, s, ids, *now); got["dns"] != 0 {
		t.Fatalf("dns queued beside the app's running update: %v", got)
	}
}

func TestRuleTriesAChangeOnceInAWindow(t *testing.T) {
	t.Parallel()
	d := &ruleDispatcher{changes: []UpdateChange{change("db:1.1"), change("db:1.0.1")}}
	s, now := ruleService(t, d)
	saved := saveRule(t, s.Service, rule("p"))
	*now = now.Add(2 * time.Hour)
	queued(t, s, saved.ID)
	finish(t, s, TriggerResult{Status: "rejected", Reason: "image_not_plain"})
	*now = now.Add(time.Minute)
	if got := queued(t, s, saved.ID); len(got) != 2 {
		t.Fatal("the other change was not tried", got)
	}
	// What refuses the stack would refuse every change of it.
	finish(t, s, TriggerResult{Status: "rejected", Reason: "undeployed_changes"})
	d.changes = append(d.changes, change("db:1.2"))
	*now = now.Add(time.Minute)
	if got := queued(t, s, saved.ID); len(got) != 2 {
		t.Fatal("tried again after the stack was refused", got)
	}
	refusals, err := s.UpdateRefusals(context.Background(), "p")
	if err != nil || len(refusals) != 2 || refusals[0].Reason != "undeployed_changes" {
		t.Fatal(refusals, err)
	}
	*now = now.Add(24 * time.Hour)
	queued(t, s, saved.ID)
	finish(t, s, TriggerResult{Status: "rejected", Reason: "image_not_plain"})
	if refusals, err = s.UpdateRefusals(context.Background(), "p"); err != nil || len(refusals) != 2 || refusals[0].Reason != "image_not_plain" {
		t.Fatal("one refusal is listed twice", refusals, err)
	}
}

func TestRuleTriesAgainAfterARefusalThatPasses(t *testing.T) {
	t.Parallel()
	d := &ruleDispatcher{changes: []UpdateChange{change("db:1.1")}}
	s, now := ruleService(t, d)
	saved := saveRule(t, s.Service, rule("p"))
	*now = now.Add(time.Hour)
	for n := range maxPassing + 1 {
		if got := queued(t, s, saved.ID); len(got) != n+1 || got[0].Status != "accepted" || got[0].Change.To != "db:1.1" {
			t.Fatal("not tried again", n, got)
		}
		finish(t, s, TriggerResult{Status: "rejected", Reason: "host_not_ready"})
		pause := time.Minute << n
		*now = now.Add(pause - time.Second)
		if got := queued(t, s, saved.ID); len(got) != n+1 {
			t.Fatal("tried again without a pause", n, got)
		}
		*now = now.Add(time.Second)
	}
	if got := queued(t, s, saved.ID); len(got) != maxPassing+1 {
		t.Fatal("tried without end", len(got))
	}
	// The next window begins anew, and a try that got through is the last.
	*now = time.Date(2030, 1, 2, 2, 0, 0, 0, time.UTC)
	queued(t, s, saved.ID)
	finish(t, s, TriggerResult{Status: "rejected", Reason: "host_busy"})
	*now = now.Add(time.Minute)
	queued(t, s, saved.ID)
	finish(t, s, TriggerResult{Status: "completed", Outcome: "success"})
	*now = now.Add(time.Hour)
	if got := queued(t, s, saved.ID); len(got) != maxPassing+3 {
		t.Fatal("tried again after it was done", len(got))
	}
}

func TestRuleDoesNotRepeatAFailedVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := &ruleDispatcher{changes: []UpdateChange{change("db:1.1")}}
	s, now := ruleService(t, d)
	saved := saveRule(t, s.Service, rule("p"))
	*now = now.Add(2 * time.Hour)
	queued(t, s, saved.ID)
	finish(t, s, TriggerResult{Status: "completed", Outcome: "failure", Reason: "rolled_back"})
	for range 40 { // longer than its requests are kept
		*now = now.Add(24 * time.Hour)
		testutil.OK(t, s.prune(ctx))
	}
	if got := queued(t, s, saved.ID); len(got) != 0 {
		t.Fatal("the version that failed was tried again", got)
	}
	d.changes = []UpdateChange{change("db:1.1"), change("db:1.2")}
	got := queued(t, s, saved.ID)
	if len(got) != 1 || got[0].Change.To != "db:1.2" {
		t.Fatal("a later version waits", got)
	}
	// Nothing more by itself until a person looked at an unknown outcome.
	finish(t, s, TriggerResult{Status: "unknown"})
	d.changes = []UpdateChange{change("db:1.3")}
	*now = now.Add(24 * time.Hour)
	if got := queued(t, s, saved.ID); len(got) != 1 {
		t.Fatal("queued after an unknown outcome", got)
	}
	testutil.OK(t, s.DeleteStackTriggers(ctx, "p"))
	var held int
	if s.db.QueryRow("SELECT COUNT(*) FROM update_holds").Scan(&held) != nil || held != 0 {
		t.Fatal("a deleted stack's versions are kept", held)
	}
}

func TestChangedRuleCancelsWhatItQueued(t *testing.T) {
	t.Parallel()
	d := &ruleDispatcher{changes: []UpdateChange{change("db:1.1")}}
	s, now := ruleService(t, d)
	saved := saveRule(t, s.Service, rule("p"))
	*now = now.Add(2 * time.Hour)
	queued(t, s, saved.ID)
	testutil.OK(t, s.DeleteTrigger(context.Background(), saved.ID, saved.Version))
	if got := queued(t, s, saved.ID); len(got) != 1 || got[0].Status != "cancelled" {
		t.Fatal(got)
	}
}
