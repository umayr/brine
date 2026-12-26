package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

func TestOperationJournalRecoversWithoutReplay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep := subscribe(t, s, "operation.accepted", "operation.started", "operation.outcome_unknown", "operation.completed", "operation.rejected")
	op, e := s.BeginOperation(ctx, testEvent("op_interrupted"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.BeginOperation(ctx, testEvent("op_interrupted")); !errors.Is(e, ErrConflict) {
		t.Fatal("duplicate operation admitted")
	}
	testutil.OK(t, op.Started(ctx))
	cfg := s.cfg
	cfg.EncryptionKey = bytes.Repeat([]byte{1}, 32)
	s.Close()
	reopened, e := OpenExisting(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	testutil.OK(t, reopened.reconcileOperations(ctx))
	testutil.OK(t, reopened.reconcileOperations(ctx))
	ds, e := reopened.Deliveries(ctx, ep.ID)
	if e != nil || len(ds) != 3 {
		t.Fatalf("lost or duplicated transitions: %+v %v", ds, e)
	}
	found := false
	for _, d := range ds {
		if d.Event.Type == "operation.outcome_unknown" {
			found = d.Event.Outcome == "unknown" && d.Event.Effects == "unknown"
		}
	}
	if !found {
		t.Fatal("interrupted execution became a success")
	}
}
func TestOutcomePersistsWhenDeliveryQueueFull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 1)
	ep := subscribe(t, s, "operation.accepted", "operation.started", "operation.completed")
	op, e := s.BeginOperation(ctx, testEvent("op_queue_full"))
	if e != nil {
		t.Fatal(e)
	}
	op.Started(ctx)
	testutil.OK(t, op.Finish(ctx, "operation.completed", "success", "unknown", ""))
	testutil.OK(t, s.reconcileOperations(ctx))
	ds, _ := s.Deliveries(ctx, ep.ID)
	if len(ds) != 1 {
		t.Fatal("capacity bypass")
	}
	for i := 0; i < 3; i++ {
		s.db.Exec("UPDATE deliveries SET status='delivered'")
		testutil.OK(t, s.deliverWaiting(ctx))
	}
	ds, _ = s.Deliveries(ctx, ep.ID)
	if len(ds) != 3 {
		t.Fatal("terminal event lost to backpressure")
	}
	for _, d := range ds {
		if d.Event.Type == "operation.completed" && d.Event.Outcome != "success" {
			t.Fatal("notification failure changed outcome")
		}
	}
}

// However often the journal is reconciled, an operation publishes one accepted,
// one started and one terminal event, whatever its action is named.
func TestOperationPublishesEachEventOnce(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"update", "job", "an-action-no-one-listed"} {
		t.Run(action, func(t *testing.T) {
			s := testService(t, 10)
			ctx := context.Background()
			subscribe(t, s, "operation.accepted", "operation.started", "operation.completed")
			event := testEvent("op_" + action)
			event.Action = action
			op, err := s.BeginSentOperation(ctx, event)
			if err != nil {
				t.Fatal(err)
			}
			testutil.OK(t, s.reconcileOperations(ctx))
			testutil.OK(t, op.Finish(ctx, "operation.completed", "success", "unknown", ""))
			for range 2 {
				testutil.OK(t, s.reconcileOperations(ctx))
			}
			rows, err := s.db.Query("SELECT id FROM events ORDER BY id")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var ids []string
			for rows.Next() {
				var id string
				testutil.OK(t, rows.Scan(&id))
				ids = append(ids, id)
			}
			want := []string{event.ID + ":accepted", event.ID + ":started", event.ID + ":terminal"}
			if !slices.Equal(ids, want) {
				t.Fatalf("events: %v", ids)
			}
		})
	}
}

func TestRecoveryPreservesDurablyKnownOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	r, e := acceptRequest(s, tr, key, `{"id":"known-before-crash"}`, d)
	if e != nil {
		t.Fatal(e)
	}
	s.with(nil).claimIncoming(ctx)
	op, e := s.BeginOperation(ctx, Event{ID: r.ID, Stack: Resource{ID: tr.StackID}, Target: Resource{ID: tr.TargetID}, Action: tr.Action})
	if e != nil {
		t.Fatal(e)
	}
	op.Started(ctx)
	testutil.OK(t, op.Finish(ctx, "operation.completed", "success", "unknown", ""))
	testutil.OK(t, s.recoverIncoming(ctx))
	rows, _ := s.Requests(ctx, tr.ID)
	if rows[0].Status != "completed" || rows[0].Outcome != "success" || rows[0].OperationID != r.ID {
		t.Fatalf("known result discarded: %+v", rows[0])
	}
	s.executeOne(ctx, d)
	if d.calls != 0 {
		t.Fatal("known operation replayed")
	}
}
func TestAdmissionDenialHasDurableLifecycleEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	ep := subscribe(t, s, "operation.rejected")
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	if _, e := acceptRequest(s, tr, key, `{"id":"denied-after-acceptance"}`, d); e != nil {
		t.Fatal(e)
	}
	d.validate = func(Trigger) error { return errors.New("protected state unavailable") }
	if _, e := s.executeOne(ctx, d); e != nil {
		t.Fatal(e)
	}
	testutil.OK(t, s.reconcileOperations(ctx))
	deliveries, e := s.Deliveries(ctx, ep.ID)
	if e != nil || len(deliveries) != 1 || deliveries[0].Event.Type != "operation.rejected" || deliveries[0].Event.Effects != "none" {
		t.Fatalf("missing admission denial: %+v %v", deliveries, e)
	}
}

func TestPlanRecoveryNeverInventsRuntimeEffects(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	ctx := context.Background()
	event := testEvent("op_plan_interrupted")
	event.Action = "plan"
	op, err := s.BeginOperation(ctx, event)
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, op.Started(ctx))
	testutil.OK(t, s.recoverOperations(ctx))
	var raw []byte
	var terminal Event
	testutil.OK(t, s.db.QueryRow("SELECT terminal FROM lifecycle_records WHERE id=?", event.ID).Scan(&raw))
	if json.Unmarshal(raw, &terminal) != nil || terminal.Outcome != "unknown" || terminal.Effects != "none" {
		t.Fatal("Plan gained runtime effects", terminal)
	}
}

// A sent request is journaled as started in one write, so a restart before its
// outcome is unknown, never rejected.
func TestSentOperationRecoversAsUnknown(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	ctx := context.Background()
	event := testEvent("op_sent_interrupted")
	event.Action = "deploy"
	if _, err := s.BeginSentOperation(ctx, event); err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, s.recoverOperations(ctx))
	var raw []byte
	var terminal Event
	testutil.OK(t, s.db.QueryRow("SELECT terminal FROM lifecycle_records WHERE id=?", event.ID).Scan(&raw))
	if json.Unmarshal(raw, &terminal) != nil || terminal.Type != "operation.outcome_unknown" || terminal.Outcome != "unknown" || terminal.Effects != "unknown" {
		t.Fatal("interrupted send", terminal)
	}
}

func TestUnknownQueueDispositionPreservesReceivedOutcome(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	d := &testDispatcher{execute: func(Trigger, IncomingRequest) TriggerResult {
		return TriggerResult{Status: "unknown", Outcome: "failure", Reason: "operation_history_unavailable"}
	}}
	r, err := acceptRequest(s, tr, key, `{"id":"received-but-history-unavailable"}`, d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.executeOne(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Requests(context.Background(), tr.ID)
	if err != nil || len(rows) != 1 || rows[0].ID != r.ID || rows[0].Status != "unknown" || rows[0].Outcome != "failure" {
		t.Fatal("received failure became unknown", rows, err)
	}
	if _, err = acceptRequest(s, tr, key, `{"id":"new-request"}`, d); err != ErrBusy {
		t.Fatal("known outcome released unknown queue fence", err)
	}
}

func TestGitDerivedEventsRetainReportedChangeAndUnknownAxes(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"operation.completed", "operation.outcome_unknown"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			ep := subscribe(t, s, "git.sync.started", "git.sync.completed", "git.sync.failed", "git.sync.outcome_unknown")
			event := testEvent("op_git")
			event.Action = "git-sync"
			op, e := s.BeginOperation(ctx, event)
			if e != nil {
				t.Fatal(e)
			}
			op.Started(ctx)
			if kind == "operation.completed" {
				op.FinishWithChanges(ctx, kind, "success", "unknown", "", false)
			} else {
				op.Finish(ctx, kind, "unknown", "unknown", "execution_unconfirmed")
			}
			testutil.OK(t, s.reconcileOperations(ctx))
			s.reconcileOperations(ctx)
			deliveries, e := s.Deliveries(ctx, ep.ID)
			if e != nil || len(deliveries) != 2 {
				t.Fatalf("missing/duplicated sync events: %+v %v", deliveries, e)
			}
			terminalFound := false
			for _, d := range deliveries {
				if d.Event.Type == "git.sync.completed" {
					terminalFound = true
					if d.Event.ChangesDetected == nil || *d.Event.ChangesDetected {
						t.Fatal("false changed value lost")
					}
				}
				if d.Event.Type == "git.sync.failed" {
					t.Fatal("uncertain sync mislabeled as failed")
				}
				if d.Event.Type == "git.sync.outcome_unknown" {
					terminalFound = true
					if d.Event.Outcome != "unknown" || d.Event.Effects != "unknown" || d.Event.ChangesDetected != nil {
						t.Fatal("unknown source effects inferred as unchanged")
					}
				}
			}
			if !terminalFound {
				t.Fatal("terminal sync event absent")
			}
		})
	}
}
