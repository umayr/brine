package server

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/webhooks"
)

func TestIncomingLocalSuccessSurvivesTerminalStorageFailure(t *testing.T) {
	t.Parallel()
	s, fs, _, log := dispatcherServer(t)
	stack, _ := fs.Get("example")
	d := s.webhookDispatcher.(*webhookDispatcher)
	db, e := sql.Open("sqlite", filepath.Join(s.Config.WebhooksDir(), "webhooks.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec(`CREATE TRIGGER fail_terminal BEFORE UPDATE OF terminal ON lifecycle_records WHEN NEW.terminal IS NOT NULL BEGIN SELECT RAISE(FAIL,'synthetic terminal storage outage'); END`); e != nil {
		t.Fatal(e)
	}
	r := d.Execute(context.Background(), webhooks.Trigger{StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "deploy"}, webhooks.IncomingRequest{ID: "req_terminal_outage"})
	if r.Status != "unknown" || r.Outcome != "success" || r.Reason != "operation_history_unavailable" {
		t.Fatal("incoming known result overwritten", r)
	}
	if log.appliesNow() != 1 {
		t.Fatal("Brine's own agent did not apply")
	}
	var started int64
	var terminalNull bool
	if e = db.QueryRow("SELECT started,terminal IS NULL FROM lifecycle_records WHERE id=?", "req_terminal_outage").Scan(&started, &terminalNull); e != nil || started == 0 || !terminalNull {
		t.Fatal("unresolved operation evidence lost", e, started)
	}
}
