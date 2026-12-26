package webhooks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// One record that does not read must not stop the queue.
func TestDamagedRecordIsSetAside(t *testing.T) {
	t.Parallel()
	for _, column := range []string{"record", "binding"} {
		t.Run(column, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			now := clock(s, time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
			a, b := dailyTrigger(t, s, "a", "03:00"), dailyTrigger(t, s, "b", "03:00")
			*now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
			queueDue(t, s)
			if _, e := s.db.Exec("UPDATE incoming_requests SET "+column+"=CAST('{cut' AS BLOB),created=created-1 WHERE trigger_id=?", a.ID); e != nil {
				t.Fatal(e)
			}
			started, release := make(chan string, 2), make(chan struct{})
			close(release)
			run, stop := context.WithCancel(ctx)
			done := make(chan error)
			go func() { done <- s.RunTriggers(run, blockingDispatcher{started: started, release: release}) }()
			defer func() { stop(); <-done }()
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("the other stack's request never ran")
			}
			if n, e := s.DamagedRequests(ctx); n != 1 || e != nil {
				t.Fatal(n, e)
			}
			// The damaged one is gone; its schedule's run, which never started,
			// may be queued again.
			rows, e := s.Requests(ctx, b.ID)
			if e != nil || len(rows) != 1 {
				t.Fatal(rows, e)
			}
		})
	}
}

// One that may have run goes on holding its stack.
func TestDamagedRunningRecordStaysUnknown(t *testing.T) {
	t.Parallel()
	for _, column := range []string{"record", "binding"} {
		t.Run(column, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			now := clock(s, time.Date(2030, 1, 1, 2, 0, 0, 0, time.UTC))
			a := dailyTrigger(t, s, "a", "03:00")
			*now = time.Date(2030, 1, 1, 3, 0, 0, 0, time.UTC)
			queueDue(t, s)
			if _, e := s.db.Exec("UPDATE incoming_requests SET status='running'," + column + "=CAST('{cut' AS BLOB)"); e != nil {
				t.Fatal(e)
			}
			testutil.OK(t, s.setAsideDamaged(ctx))
			rows, _, e := s.UnresolvedRequests(ctx, "")
			if e != nil || len(rows) != 1 || rows[0].Status != "unknown" || rows[0].Reason != ReasonUnreadable || rows[0].Binding.StackID != a.StackID {
				t.Fatalf("%+v %v", rows, e)
			}
		})
	}
}

// Whatever one column holds, the event is stored, the other destination is
// told, and the damaged one can be deleted.
func TestDamagedAlertDestination(t *testing.T) {
	t.Parallel()
	for _, column := range []string{"id", "config", "secret", "attempts", "next_at", "error", "failed"} {
		t.Run(column, func(t *testing.T) {
			ctx := context.Background()
			s, f, now := alertService(t)
			bad := addDestination(t, s, AlertInput{Name: "Bad", Kind: AlertNtfy, Address: "https://bad.example.com/a"})
			addDestination(t, s, AlertInput{Name: "Good", Kind: AlertNtfy, Address: "https://good.example.com/a"})
			if _, err := s.db.Exec("UPDATE alert_destinations SET "+column+"=x'00ff' WHERE id=?", bad.ID); err != nil {
				t.Fatal(err)
			}
			publish(t, s, deployEvent("evt_1", "failure", ""))
			drain(t, s, now)
			var stored int
			if s.db.QueryRow("SELECT COUNT(*) FROM events WHERE id='evt_1'").Scan(&stored) != nil || stored != 1 {
				t.Fatal("the event was not stored")
			}
			good := 0
			for _, r := range f.got {
				if r.host == "good.example.com" {
					good++
				}
			}
			if good != 1 {
				t.Fatalf("the other destination: %+v", f.got)
			}
			list, err := s.AlertDestinations(ctx)
			if err != nil || len(list) != 2 {
				t.Fatal(list, err)
			}
			// The error column is only words to show.
			if column == "error" {
				return
			}
			broken := list[0]
			if !broken.Broken || !strings.Contains(broken.Error, "delete it and add it again") || broken.Address != "" || list[1].Broken || len(f.got) != 1 {
				t.Fatalf("%+v %+v", list, f.got)
			}
			if _, err = s.TestAlert(ctx, broken.ID); !errors.Is(err, ErrInvalid) {
				t.Fatal(err)
			}
			testutil.OK(t, s.DeleteAlertDestination(ctx, broken.ID))
			if list, _ = s.AlertDestinations(ctx); len(list) != 1 || list[0].Name != "Good" {
				t.Fatalf("%+v", list)
			}
		})
	}
}

// A damaged line or state holds up nothing.
func TestDamagedAlertLines(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"alert_items.destination", "alert_items.subject", "alert_items.body", "alert_items.due", "alert_items.claimed", "alert_state.destination", "alert_state.subject", "alert_state.state"} {
		t.Run(damage, func(t *testing.T) {
			s, f, now := alertService(t)
			addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a"})
			publish(t, s, deployEvent("evt_1", "failure", ""))
			table, column, _ := strings.Cut(damage, ".")
			if _, err := s.db.Exec("UPDATE " + table + " SET " + column + "=x'00ff'"); err != nil {
				t.Fatal(err)
			}
			drain(t, s, now)
			other := deployEvent("evt_2", "failure", "")
			other.Stack = Resource{ID: "stack-2", Name: "mail", Kind: "stack"}
			publish(t, s, other)
			*now = now.Add(time.Hour)
			drain(t, s, now)
			if len(f.got) == 0 || !strings.Contains(f.last(t).body, "mail on nas") {
				t.Fatalf("%+v", f.got)
			}
		})
	}
}

// Tables that fail do not take the event, or its webhooks, with them.
func TestFailingAlertTablesKeepTheEvent(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"alert_destinations", "alert_items", "alert_state"} {
		t.Run(table, func(t *testing.T) {
			ctx := context.Background()
			s, _, _ := alertService(t)
			ep, _ := testEndpoint(t, s)
			addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a"})
			if _, err := s.db.Exec("DROP TABLE " + table); err != nil {
				t.Fatal(err)
			}
			publish(t, s, deployEvent("evt_1", "failure", ""))
			deliveries, err := s.Deliveries(ctx, ep.ID)
			if err != nil || len(deliveries) != 1 || !s.AlertsLost() {
				t.Fatal(deliveries, err, s.AlertsLost())
			}
			// The delivery worker goes on: nothing is returned to it.
			if s.startAlert(ctx) {
				t.Fatal("sent")
			}
		})
	}
}

func TestAlertsAutomaticDeployWaiting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{"auto_deploy_waiting", "deploy_failed"}})
	stack, target := Resource{ID: "stack-1", Name: "blog"}, Resource{ID: "host_1", Name: "nas"}
	refuse := func(reason string) {
		t.Helper()
		testutil.OK(t, s.AutoDeployRefused(ctx, stack, target, reason))
		drain(t, s, now)
	}
	sends := func(want int, when string) {
		t.Helper()
		if len(f.got) != want {
			t.Fatalf("%s: %d messages, %+v", when, len(f.got), f.got)
		}
	}
	refuse("take_over_needs_review")
	refuse("take_over_needs_review")
	sends(1, "once for a reason")
	if f.last(t).body != "blog on nas: an automatic deploy is waiting for you (take_over_needs_review). Open the stack." {
		t.Fatal(f.last(t).body)
	}

	// A passing reason is told only when it lasts.
	refuse("stack_busy")
	sends(1, "busy")
	*now = now.Add(waitingGrace)
	testutil.OK(t, s.AutoDeployPassed(ctx, stack.ID))
	refuse("stack_busy")
	sends(1, "busy again after a pass that was not refused")
	refuse("take_over_needs_review")
	sends(1, "a reason already told")
	*now = now.Add(waitingGrace)
	refuse("stack_busy")
	sends(1, "busy again after another reason")
	*now = now.Add(waitingGrace)
	refuse("stack_busy")
	refuse("stack_busy")
	sends(2, "busy for ten minutes")

	// A deploy that succeeds ends it.
	publish(t, s, deployEvent("evt_ok", "success", ""))
	refuse("take_over_needs_review")
	sends(3, "after a success")

	// A trigger's refusal is the same; what Dill declined is a failed deploy.
	rejected := deployEvent("evt_trigger", "unavailable", "secrets_unavailable")
	rejected.Type = "operation.rejected"
	publish(t, s, rejected)
	drain(t, s, now)
	sends(4, "trigger")
	if !strings.Contains(f.last(t).body, "waiting for you (secrets_unavailable)") {
		t.Fatal(f.last(t).body)
	}
	declined := deployEvent("evt_declined", "unavailable", "target_declined")
	declined.Type = "operation.rejected"
	publish(t, s, declined)
	drain(t, s, now)
	if !strings.Contains(f.last(t).body, "the deploy did not run") {
		t.Fatal(f.last(t).body)
	}
}

func TestAlertKindWaitingIsDefault(t *testing.T) {
	t.Parallel()
	for _, k := range AlertKinds() {
		if k.ID == "auto_deploy_waiting" && k.Default && k.Label == "An automatic deploy is waiting for you" {
			return
		}
	}
	t.Fatal("missing")
}
