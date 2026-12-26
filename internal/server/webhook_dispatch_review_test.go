package server

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

func TestDispatcherNeverAdmitsUsingAnEmptyLockIdentity(t *testing.T) {
	t.Parallel()
	s, st, _, logPath := dispatcherServer(t)
	stack, _ := st.Get("example")
	testutil.Unlisted(t, st)
	d := s.webhookDispatcher.(*webhookDispatcher)
	result := d.Execute(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "restart"}, webhooks.IncomingRequest{ID: "req_initial_lookup_failure"})
	if result.Status != "rejected" {
		t.Fatal("a failed lookup led to unsafe admission", result)
	}
	if logPath.sent() != 0 {
		t.Fatal("lookup failure executed child")
	}
}
func TestOperationJournalCapacityRejectsBeforeExecution(t *testing.T) {
	t.Parallel()
	s, st, _, logPath := dispatcherServer(t)
	db, e := sql.Open("sqlite", filepath.Join(s.Config.WebhooksDir(), "webhooks.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	// Synthetic state saturates the journal without invoking any executor.
	_, e = db.Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<100000) INSERT INTO lifecycle_records(id,base,updated) SELECT 'synthetic_cap_'||x,'{}',0 FROM n`)
	if e != nil {
		t.Fatal(e)
	}
	stack, _ := st.Get("example")
	d := s.webhookDispatcher.(*webhookDispatcher)
	result := d.Execute(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "restart"}, webhooks.IncomingRequest{ID: "req_capacity_denied"})
	if result.Status != "rejected" || result.Reason != "operation_journal_capacity" {
		t.Fatal("capacity falsely marked uncertain execution", result)
	}
	if logPath.sent() != 0 {
		t.Fatal("capacity denial executed child")
	}
}
