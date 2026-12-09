package procedure

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func shortDir(t *testing.T) string {
	t.Helper()
	p, e := os.MkdirTemp("/tmp", "brine-proc-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(p) })
	return p
}
func TestAmbiguousReceiptNeverSucceeds(t *testing.T) {
	for _, body := range []string{`{"version":1,"state":"unknown","state":"succeeded"}`, `{"version":1,"state":"succeeded"} {}`, `{"version":2,"state":"succeeded"}`, `{"version":1,"state":"absent"}`, strings.Repeat("x", 513)} {
		l, e := net.Listen("unix", filepath.Join(shortDir(t), "runner"))
		if e != nil {
			t.Fatal(e)
		}
		go func() {
			conn, e := l.Accept()
			if e != nil {
				return
			}
			defer conn.Close()
			var b [1024]byte
			conn.Read(b[:])
			io.WriteString(conn, body)
		}()
		id := SlotID("daily", "2030-01-01")
		state, e := (Client{l.Addr().String()}).Run(context.Background(), id, id, time.Now().Add(time.Minute))
		l.Close()
		if state != Unknown || e == nil {
			t.Fatal("ambiguous receipt accepted", state)
		}
	}
}
func TestRealProcedureInvocation(t *testing.T) {
	engine := os.Getenv("BRINE_PROCEDURE_TEST_CONTEXT")
	if engine == "" {
		t.Skip("dedicated Docker context required")
	}
	dir := shortDir(t)
	store := filepath.Join(dir, "journal")
	if e := os.Mkdir(store, 0700); e != nil {
		t.Fatal(e)
	}
	if b, e := exec.Command("python3", "../../scripts/procedure_journal.py", store, "init").CombinedOutput(); e != nil {
		t.Fatalf("init: %s %v", b, e)
	}
	src := []byte("if(process.getuid()!==65534)process.exit(9);\n")
	revision := fmt.Sprintf("%x", sha256.Sum256(src))
	path := filepath.Join(dir, "p.mjs")
	if e := os.WriteFile(path, src, 0600); e != nil {
		t.Fatal(e)
	}
	cli := Client{filepath.Join(dir, "runner.sock")}
	cmd := exec.Command("python3", "../../scripts/serve-offline-procedure.py", "--socket", cli.Socket, "--context", engine, "--module", path, "--sha256", revision, "--journal", store)
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		if _, e := os.Stat(cli.Socket); e == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runner not ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctx := context.Background()
	id := SlotID("stable-schedule", "2030-01-01")
	expect := func(want State) func(State, error) {
		return func(got State, e error) {
			t.Helper()
			if got != want || e != nil {
				t.Fatal(got, want, e)
			}
		}
	}
	expect(Absent)(cli.Status(ctx, id, revision))
	expect(Rejected)(cli.Run(ctx, id, strings.Repeat("0", 64), time.Now().Add(50*time.Second)))
	expect(Rejected)(cli.Run(ctx, id, revision, time.Now().Add(-time.Second)))
	expect(Absent)(cli.Status(ctx, id, revision))
	expect(Succeeded)(cli.Run(ctx, id, revision, time.Now().Add(50*time.Second)))
	expect(Succeeded)(cli.Run(ctx, id, revision, time.Now().Add(50*time.Second)))
	expect(Succeeded)(cli.Status(ctx, id, revision))
	b, e := exec.Command("python3", "../../scripts/procedure_journal.py", store, "history").Output()
	if e != nil || strings.Count(string(b), "\n") != 1 {
		t.Fatal("expected exactly one receipt", e)
	}
}
