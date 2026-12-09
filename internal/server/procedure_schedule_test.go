package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/procedure"
	"github.com/umayr/brine/internal/webhooks"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealScheduledProcedure(t *testing.T)                { realScheduledProcedure(t, false) }
func TestScheduledProcedureLostAcknowledgement(t *testing.T) { realScheduledProcedure(t, true) }

func realScheduledProcedure(t *testing.T, dropReceipt bool) {
	engine := os.Getenv("BRINE_PROCEDURE_TEST_CONTEXT")
	if engine == "" {
		t.Skip("requires dedicated Docker context")
	}
	if engine != "colima-paired-fc-docker" {
		t.Fatal("qualification requires the colima-paired-fc-docker disposable context")
	}
	probe, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	daemon, err := exec.CommandContext(probe, "docker", "--context", engine, "info", "--format", "{{.Name}} {{.Architecture}}").Output()
	if err != nil || strings.TrimSpace(string(daemon)) != "colima-paired-fc-docker aarch64" {
		t.Fatal("refusing unexpected qualification daemon")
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
	managerSocket := socket
	var dropped chan error
	if dropReceipt {
		managerSocket = filepath.Join(dir, "relay")
		l, err := net.Listen("unix", managerSocket)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		dropped = make(chan error, 1)
		go func() { dropped <- dropFinishedResponse(l, socket) }()
	}
	d := &webhookDispatcher{s: &Server{cfg: &config.Config{ProcedureSocket: managerSocket, ProcedureRevision: rev}, webhooks: svc}}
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
		wantStatus, wantOutcome := "completed", "succeeded"
		if dropReceipt {
			wantStatus, wantOutcome = "unknown", "unknown"
		}
		if len(rows) == 1 && rows[0].Status == wantStatus {
			r := rows[0]
			id := procedure.SlotID(g.ID, "daily:"+due.Format("2006-01-02"))
			if r.Outcome != wantOutcome || r.OperationID != id {
				t.Fatal(r.Status, r.Outcome)
			}
			state, e := (procedure.Client{Socket: socket}).Status(ctx, id, rev)
			if e != nil || state != procedure.Succeeded {
				t.Fatal(state, e)
			}
			if dropReceipt {
				if e := <-dropped; e != nil {
					t.Fatal(e)
				}
				if e := svc.ResolveRequest(ctx, r.ID, r.UpdatedAt.Add(-time.Second)); e != webhooks.ErrConflict {
					t.Fatal("stale inspection", e)
				}
				if e := svc.ResolveRequest(ctx, r.ID, r.UpdatedAt); e != nil {
					t.Fatal(e)
				}
				history, e := svc.Requests(ctx, g.ID)
				if e != nil || len(history) != 1 || history[0].Status != "resolved" || history[0].Outcome != "unknown" || history[0].OperationID != id {
					t.Fatal("inspection rewrote outcome or lost correlation", e)
				}
			}
			b, e := exec.Command("python3", "../../scripts/procedure_journal.py", journal, "history").Output()
			if e != nil || strings.Count(string(b), "\n") != 1 {
				t.Fatal("receipt count", e)
			}
			t.Logf("daily worker: manager %s/%s, confirmed runner receipt count=1, inspection exercised=%t", wantStatus, wantOutcome, dropReceipt)
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("scheduled completion not observed")
}

// Accept one local request. Wait for the real runner response before closing
// the downstream connection without sending any response bytes.
func dropFinishedResponse(l net.Listener, socket string) error {
	client, e := l.Accept()
	if e != nil {
		return e
	}
	defer client.Close()
	deadline := time.Now().Add(30 * time.Second)
	if e = client.SetDeadline(deadline); e != nil {
		return e
	}
	line, e := bufio.NewReader(io.LimitReader(client, 1024)).ReadString('\n')
	if e != nil {
		return e
	}
	runner, e := net.DialTimeout("unix", socket, time.Second)
	if e != nil {
		return e
	}
	defer runner.Close()
	if e = runner.SetDeadline(deadline); e != nil {
		return e
	}
	if _, e = io.WriteString(runner, line); e != nil {
		return e
	}
	reply, e := io.ReadAll(io.LimitReader(runner, 513))
	if e != nil {
		return e
	}
	if !strings.Contains(string(reply), `"succeeded"`) {
		return fmt.Errorf("expected confirmed response before simulated loss")
	}
	return nil
}
