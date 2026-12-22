package agenthost

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// fakeHelper answers every message with the same line, or hangs up when there
// is none, and keeps what it was sent.
type fakeHelper struct {
	socket string
	mu     sync.Mutex
	answer string
	got    []map[string]any
}

func newFakeHelper(t *testing.T) *fakeHelper {
	t.Helper()
	// Short, for the socket path limit.
	dir, err := os.MkdirTemp("/tmp", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeHelper{socket: filepath.Join(dir, "s")}
	l, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			line, err := bufio.NewReader(conn).ReadBytes('\n')
			var m map[string]any
			if err == nil && json.Unmarshal(line, &m) == nil {
				f.mu.Lock()
				f.got = append(f.got, m)
				if f.answer != "" {
					_, _ = conn.Write([]byte(f.answer + "\n"))
				}
				f.mu.Unlock()
			}
			_ = conn.Close()
		}
	}()
	return f
}

func (f *fakeHelper) say(answer string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answer, f.got = answer, nil
}

func (f *fakeHelper) sent() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.got
}

const testRunID = "0123456789abcdef0123456789abcdef"

func testRun() host.HostRun {
	return host.HostRun{ID: testRunID, SnapshotID: testRunID, RequestID: strings.Repeat("ab", 16),
		Name: "data", Stack: "media", Service: "db", Operation: host.SnapshotOperationSave}
}

func TestHostCommandStates(t *testing.T) {
	f := newFakeHelper(t)
	commands := NewHostCommands(f.socket, t.Logf)
	answer := func(state, more string) string {
		return `{"state":"` + state + `","run_id":"` + testRunID + `"` + more + `}`
	}
	for _, c := range []struct {
		name, answer string
		want         host.HostRunState
		failed       bool
	}{
		{"succeeded", answer("succeeded", ""), host.HostSucceeded, false},
		{"failed", answer("failed", `,"exit_code":3`), host.HostFailed, false},
		{"stopped", answer("stopped", ""), host.HostStopped, false},
		{"unknown", answer("unknown", ""), host.HostUnknown, false},
		{"running", answer("running", ""), host.HostRunning, false},
		{"not started", answer("not_started", ""), host.HostNotStarted, false},
		{"a state this does not know", answer("done", ""), host.HostUnknown, false},
		{"success with an exit code", answer("succeeded", `,"exit_code":1`), host.HostUnknown, false},
		{"another run", `{"state":"succeeded","run_id":"ffffffffffffffff"}`, host.HostUnknown, false},
		{"no answer", "", host.HostUnknown, false},
		{"nonsense", "nonsense", host.HostUnknown, false},
		{"refused", answer("refused", ""), host.HostUnknown, true},
		{"error", answer("error", ""), host.HostUnknown, true},
		{"not found", answer("not_found", ""), host.HostUnknown, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f.say(c.answer)
			state, err := commands.Run(t.Context(), testRun())
			if state != c.want || (err != nil) != c.failed {
				t.Fatalf("run: %s, %v", state, err)
			}
			if got := f.sent(); len(got) != 1 {
				t.Fatalf("sent %d times", len(got))
			}
			state, err = commands.Lookup(t.Context(), testRunID)
			if state != c.want || (err != nil) != c.failed {
				t.Fatalf("lookup: %s, %v", state, err)
			}
		})
	}
}

// A cancel is only done once the helper says so: after nil, Dill takes it that
// a run which has not started never will.
func TestHostCommandCancel(t *testing.T) {
	f := newFakeHelper(t)
	commands := NewHostCommands(f.socket, t.Logf)
	for _, state := range []string{"not_started", "stopped", "running", "unknown"} {
		f.say(`{"state":"` + state + `","run_id":"` + testRunID + `"}`)
		if err := commands.Cancel(t.Context(), testRunID); err != nil {
			t.Errorf("%s: %v", state, err)
		}
	}
	for _, answer := range []string{"", "nonsense", `{"state":"not_started","run_id":"ffffffffffffffff"}`,
		`{"state":"error","run_id":"` + testRunID + `"}`, `{"state":"refused"}`} {
		f.say(answer)
		if err := commands.Cancel(t.Context(), testRunID); err == nil {
			t.Errorf("cancel answered %q was taken", answer)
		}
	}
}

func TestHostCommandAllowed(t *testing.T) {
	f := newFakeHelper(t)
	commands := NewHostCommands(f.socket, t.Logf)
	ask := func(name, stack string) (bool, error) {
		return commands.Allowed(t.Context(), name, stack, host.SnapshotOperationSave)
	}
	f.say(`{"state":"allowed"}`)
	if ok, err := ask("data", "media"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.say(`{"state":"refused","detail":"no"}`)
	if ok, err := ask("data", "media"); ok || err != nil {
		t.Fatal(ok, err)
	}
	f.say("")
	if ok, err := ask("data", "media"); ok || err == nil {
		t.Fatal("allowed without an answer")
	}
	// Values the helper does not take are not allowed, and are not sent.
	f.say(`{"state":"allowed"}`)
	for _, bad := range [][2]string{{"Data", "media"}, {"../data", "media"}, {"data", "-media"}, {"data", "a/b"}} {
		if ok, err := ask(bad[0], bad[1]); ok || err != nil {
			t.Errorf("%q: %v %v", bad, ok, err)
		}
	}
	if got := f.sent(); len(got) != 0 {
		t.Fatal("sent", got)
	}
}

// An operation this does not know does not reach the helper.
func TestHostCommandRefusesOtherOperations(t *testing.T) {
	f := newFakeHelper(t)
	commands := NewHostCommands(f.socket, t.Logf)
	f.say(`{"state":"allowed"}`)
	for _, op := range []host.SnapshotOperation{"delete", ""} {
		if ok, err := commands.Allowed(t.Context(), "data", "media", op); ok || err != nil {
			t.Errorf("%q: %v %v", op, ok, err)
		}
		run := testRun()
		run.Operation = op
		if state, err := commands.Run(t.Context(), run); state != host.HostUnknown || err == nil {
			t.Errorf("%q: %s %v", op, state, err)
		}
	}
	if got := f.sent(); len(got) != 0 {
		t.Fatal("sent", got)
	}
}

// The operation is the only thing that tells a script to restore or to delete
// rather than to save.
func TestHostCommandOperationIsSent(t *testing.T) {
	f := newFakeHelper(t)
	commands := NewHostCommands(f.socket, t.Logf)
	for op, word := range map[host.SnapshotOperation]string{host.SnapshotOperationRestore: "restore", host.SnapshotOperationRemove: "remove-opt-in"} {
		f.say(`{"state":"succeeded","run_id":"` + testRunID + `"}`)
		run := testRun()
		run.Operation = op
		if state, err := commands.Run(t.Context(), run); state != host.HostSucceeded || err != nil {
			t.Fatal(state, err)
		}
		if got := f.sent(); len(got) != 1 || got[0]["operation"] != word || got[0]["snapshot_id"] != testRunID {
			t.Fatal("sent", got)
		}
		f.say(`{"state":"refused","detail":"no"}`)
		if ok, err := commands.Allowed(t.Context(), "data", "media", op); ok || err != nil {
			t.Fatal(ok, err)
		}
		if got := f.sent(); len(got) != 1 || got[0]["operation"] != word {
			t.Fatal("asked", got)
		}
	}
}

// releasedHelper answers a check or a run as the helper of v0.20.0 does, and a
// development build of that code, which has no version either: it takes three
// operations, knows of no opt-in, and refuses any other request unrecorded. ran
// counts the scripts it started, whatever they would have made of the operation.
func releasedHelper(t *testing.T) (socket string, ran func() []string) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var mu sync.Mutex
	var started []string
	runs := map[string]string{}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			var m struct {
				Action, Operation string
				RunID             string `json:"run_id"`
			}
			_ = json.NewDecoder(conn).Decode(&m)
			known := m.Operation == "save" || m.Operation == "restore" || m.Operation == "remove"
			mu.Lock()
			answer := map[string]string{"state": "refused", "detail": "malformed request"}
			switch {
			case m.Action == "check" && known:
				answer = map[string]string{"state": "allowed"}
			case m.Action == "run" && known:
				started = append(started, m.Operation)
				runs[m.RunID] = "succeeded"
				answer = map[string]string{"state": "succeeded", "run_id": m.RunID}
			case m.Action == "cancel" && runs[m.RunID] == "":
				runs[m.RunID] = "not_started"
				answer = map[string]string{"state": "not_started", "run_id": m.RunID}
			case m.Action == "lookup" && runs[m.RunID] == "":
				answer = map[string]string{"state": "not_found", "run_id": m.RunID}
			case m.Action == "lookup" || m.Action == "cancel":
				answer = map[string]string{"state": runs[m.RunID], "run_id": m.RunID}
			}
			mu.Unlock()
			_ = json.NewEncoder(conn).Encode(answer)
			_ = conn.Close()
		}
	}()
	return filepath.Join(dir, "s"), func() []string { mu.Lock(); defer mu.Unlock(); return started }
}

// The released helper would pass a removal to a script that may save instead.
// It is asked in words it refuses, so nothing runs, at plan or at apply, and the
// run is then settled as one that never started.
func TestRemovalIsRefusedByAnOlderHelper(t *testing.T) {
	socket, ran := releasedHelper(t)
	commands := NewHostCommands(socket, t.Logf)
	if ok, err := commands.Allowed(t.Context(), "data", "media", host.SnapshotOperationRemove); ok || err != nil {
		t.Fatal("allowed", ok, err)
	}
	run := testRun()
	run.Operation = host.SnapshotOperationRemove
	if state, err := commands.Run(t.Context(), run); state == host.HostSucceeded || err == nil {
		t.Fatal(state, err)
	}
	if err := commands.Cancel(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}
	if state, err := commands.Lookup(t.Context(), run.ID); state != host.HostNotStarted || err != nil {
		t.Fatal(state, err)
	}
	if got := ran(); len(got) != 0 {
		t.Fatal("ran", got)
	}
	// It still saves.
	run = testRun()
	run.ID = strings.Repeat("c", 32)
	if state, err := commands.Run(t.Context(), run); state != host.HostSucceeded || err != nil || len(ran()) != 1 {
		t.Fatal(state, err, ran())
	}
}

// Only a request of which nothing was sent is known never to have started. A
// hang-up after it was read, and a refusal the helper did not record, are
// unknown: see TestHostCommandStates.
func TestHostCommandNotSentNeverStarted(t *testing.T) {
	f := newFakeHelper(t)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	bad := testRun()
	bad.Name = "../data"
	gone := NewHostCommands(filepath.Join(t.TempDir(), "none"), t.Logf)
	for name, run := range map[string]func() (host.HostRunState, error){
		"no helper":         func() (host.HostRunState, error) { return gone.Run(t.Context(), testRun()) },
		"cancelled":         func() (host.HostRunState, error) { return NewHostCommands(f.socket, t.Logf).Run(cancelled, testRun()) },
		"a value not taken": func() (host.HostRunState, error) { return NewHostCommands(f.socket, t.Logf).Run(t.Context(), bad) },
	} {
		if state, err := run(); state != host.HostNotStarted || err != nil {
			t.Errorf("%s: %s %v", name, state, err)
		}
	}
	if got := f.sent(); len(got) != 0 {
		t.Fatal("sent", got)
	}
}

// A helper that is not there stops nothing from being made: it is only never
// allowed, and nothing it is asked about is known.
func TestHostCommandsWithoutAHelper(t *testing.T) {
	if NewHostCommands("", t.Logf) != nil {
		t.Fatal("a runner without a socket")
	}
	commands := NewHostCommands(filepath.Join(t.TempDir(), "none"), t.Logf)
	if ok, err := commands.Allowed(t.Context(), "data", "media", host.SnapshotOperationSave); ok || err == nil {
		t.Fatal(ok, err)
	}
	if state, err := commands.Run(t.Context(), testRun()); state != host.HostNotStarted || err != nil {
		t.Fatal(state, err)
	}
	if state, err := commands.Lookup(t.Context(), testRunID); state != host.HostUnknown || err == nil {
		t.Fatal(state, err)
	}
	if commands.Cancel(t.Context(), testRunID) == nil {
		t.Fatal("cancelled without a helper")
	}
}
