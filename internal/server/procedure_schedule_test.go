package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/procedure"
	"github.com/umayr/brine/internal/webhooks"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealScheduledProcedure(t *testing.T) {
	engine := os.Getenv("BRINE_PROCEDURE_TEST_CONTEXT")
	if engine == "" {
		t.Skip("requires dedicated Docker context")
	}
	dir, e := os.MkdirTemp("/tmp", "schedule-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	journal := filepath.Join(dir, "receipts")
	if e = os.Mkdir(journal, 0700); e != nil {
		t.Fatal(e)
	}
	if b, e := exec.Command("python3", "../../scripts/procedure_journal.py", journal, "init").CombinedOutput(); e != nil {
		t.Fatalf("init: %s %v", b, e)
	}
	src := []byte("if(process.getuid()!==65534)process.exit(1);\n")
	rev := fmt.Sprintf("%x", sha256.Sum256(src))
	module := filepath.Join(dir, "module.mjs")
	if e = os.WriteFile(module, src, 0600); e != nil {
		t.Fatal(e)
	}
	socket := filepath.Join(dir, "runner")
	cmd := exec.Command("python3", "../../scripts/serve-offline-procedure.py", "--module", module, "--sha256", rev, "--socket", socket, "--journal", journal, "--context", engine)
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	for end := time.Now().Add(5 * time.Second); ; {
		if _, e = os.Stat(socket); e == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("socket unavailable")
		}
		time.Sleep(10 * time.Millisecond)
	}
	key := make([]byte, 32)
	if _, e = rand.Read(key); e != nil {
		t.Fatal(e)
	}
	svc, e := webhooks.Open(webhooks.Config{Directory: filepath.Join(dir, "manager"), EncryptionKey: key})
	if e != nil {
		t.Fatal(e)
	}
	defer svc.Close()
	d := &webhookDispatcher{s: &Server{cfg: &config.Config{ProcedureSocket: socket, ProcedureRevision: rev}, webhooks: svc}}
	opt, ok := d.procedureOption()
	if !ok {
		t.Fatal("missing option")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	due := time.Now().UTC().Add(65 * time.Second).Truncate(time.Minute)
	grant := webhooks.Trigger{Name: "fixture", Enabled: true, Action: "procedure", StackID: opt.StackID, TargetID: opt.TargetID}
	if d.Validate(ctx, grant) == nil {
		t.Fatal("ingress authorized")
	}
	if _, _, e = svc.SaveTrigger(ctx, grant); e == nil {
		t.Fatal("ingress persisted")
	}
	grant.Schedule = &webhooks.DailySchedule{Zone: "UTC", At: due.Format("15:04")}
	if e = d.Validate(ctx, grant); e != nil {
		t.Fatal(e)
	}
	g, secret, e := svc.SaveTrigger(ctx, grant)
	if e != nil || secret != "" {
		t.Fatal("schedule save", e)
	}
	done := make(chan error, 1)
	go func() { done <- svc.RunTriggers(ctx, d) }()
	defer func() { cancel(); <-done }()
	for time.Now().Before(due.Add(30 * time.Second)) {
		rows, e := svc.Requests(ctx, g.ID)
		if e != nil {
			t.Fatal(e)
		}
		if len(rows) == 1 && rows[0].Status == "completed" {
			r := rows[0]
			id := procedure.SlotID(g.ID, "daily:"+due.Format("2006-01-02"))
			if r.Outcome != "succeeded" || r.OperationID != id {
				t.Fatal(r.Status, r.Outcome)
			}
			state, e := (procedure.Client{Socket: socket}).Status(ctx, id, rev)
			if e != nil || state != procedure.Succeeded {
				t.Fatal(state, e)
			}
			b, e := exec.Command("python3", "../../scripts/procedure_journal.py", journal, "history").Output()
			if e != nil || strings.Count(string(b), "\n") != 1 {
				t.Fatal("receipt count", e)
			}
			t.Log("production daily worker: one completed manager record and one matching confirmed runner receipt")
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("scheduled completion not observed")
}
