//go:build linux

package server

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/localattempts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

func openAttemptLedger(t *testing.T) *localattempts.Store {
	t.Helper()
	dir, err := os.MkdirTemp(os.Getenv("HOME"), ".webhook-attempt-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := localattempts.Initialize(dir); err != nil {
		t.Fatal(err)
	}
	s, err := localattempts.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// A webhook-started local deploy goes through the same ledger and revision
// lookup as a browser deploy, so it advances the deployed-revision marker.
func TestWebhookDeployIsRecordedInTheLocalAttemptLedger(t *testing.T) {
	rev := strings.Repeat("d", 64)
	for _, action := range []string{"deploy", "restart"} {
		t.Run(action, func(t *testing.T) {
			s, st, _, _ := dispatcherServer(t)
			ledger := openAttemptLedger(t)
			s.mount.SetLocalAttempts(ledger)
			s.mount.SetSourceRevision(func(_ context.Context, stack *store.Stack) string { return rev })
			d := s.webhookDispatcher.(*webhookDispatcher)
			stack, _ := st.Get("example")
			result := d.Execute(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: action}, webhooks.IncomingRequest{ID: "req_ledger_" + action})
			if result.Status != "completed" {
				t.Fatalf("%+v", result)
			}
			rows, err := ledger.List("example", stack.CreatedAt)
			if err != nil || len(rows) != 1 {
				t.Fatalf("ledger: %v %v", rows, err)
			}
			r := rows[0]
			if r.Input.Actor != "webhook" || r.State != localattempts.ReturnedOK {
				t.Fatalf("record: %+v", r)
			}
			want := ""
			if action == "deploy" {
				want = rev
			}
			if r.Input.Action != action || r.Input.SourceRevision != want {
				t.Fatalf("action/revision: %+v", r.Input)
			}
		})
	}
}

// With a full ledger no launch starts, and the marker cannot advance.
func TestWebhookDeployRefusedWhenTheLedgerIsFull(t *testing.T) {
	s, st, _, logPath := dispatcherServer(t)
	ledger := openAttemptLedger(t)
	s.mount.SetLocalAttempts(ledger)
	stack, _ := st.Get("example")
	filler := localattempts.Input{Stack: "other", Actor: "operator", Source: "workspace", Action: "restart", TargetDigest: strings.Repeat("a", 64), RegisteredAt: stack.CreatedAt, SourceUpdatedAt: stack.CreatedAt}
	for {
		if _, err := ledger.Begin(filler, stack.CreatedAt.Add(1)); err != nil {
			break
		}
	}
	d := s.webhookDispatcher.(*webhookDispatcher)
	result := d.Execute(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "deploy"}, webhooks.IncomingRequest{ID: "req_full"})
	if result.Status != "rejected" || result.Outcome == "unknown" || result.Reason != "attempt_history_unavailable" {
		t.Fatalf("a full ledger must be a clean refusal, got %+v", result)
	}
	if _, e := os.Stat(logPath); !os.IsNotExist(e) {
		t.Fatal("the runner was invoked")
	}
}

// Without a configured ledger a webhook deploy still runs and completes.
func TestWebhookDeployRunsWithoutALedger(t *testing.T) {
	s, st, _, logPath := dispatcherServer(t)
	d := s.webhookDispatcher.(*webhookDispatcher)
	stack, _ := st.Get("example")
	result := d.Execute(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "deploy"}, webhooks.IncomingRequest{ID: "req_no_ledger"})
	if result.Status != "completed" || result.Outcome != "success" {
		t.Fatalf("%+v", result)
	}
	if _, e := os.Stat(logPath); e != nil {
		t.Fatal("runner not invoked")
	}
}
