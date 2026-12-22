//go:build linux || darwin

package hosthelper

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The test binary also serves as a helper process that a test can kill.
func TestMain(m *testing.M) {
	if path := os.Getenv("HOSTHELPER_TEST_CONFIG"); path != "" {
		s, err := open(path, filepath.Dir(path), log.New(io.Discard, "", 0))
		if err != nil {
			os.Exit(1)
		}
		os.Stdout.WriteString("ready\n")
		s.Serve()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type fixture struct {
	t        *testing.T
	dir      string
	config   string
	commands map[string]any
	log      syncBuffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	// Short, for the socket path limit, and free of symlinks.
	dir, err := os.MkdirTemp("/tmp", "hh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, dir: dir, config: filepath.Join(dir, "config.json"), commands: map[string]any{}}
}

func (f *fixture) path(name string) string { return filepath.Join(f.dir, name) }

func (f *fixture) script(name, body string, extra map[string]any, args ...string) string {
	f.t.Helper()
	path := f.path(name + ".sh")
	f.must(os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	cmd := map[string]any{"path": path, "args": args, "timeout": "1m"}
	for k, v := range extra {
		cmd[k] = v
	}
	f.commands[name] = cmd
	return path
}

func (f *fixture) writeConfig() {
	f.t.Helper()
	data, err := json.Marshal(map[string]any{"socket": f.path("s"), "state_dir": f.path("state"), "commands": f.commands})
	f.must(err)
	f.must(os.WriteFile(f.config, data, 0o600))
}

func (f *fixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) open() (*Server, error) {
	f.writeConfig()
	return open(f.config, f.dir, log.New(&f.log, "", 0))
}

func (f *fixture) start() (*Server, Client) {
	f.t.Helper()
	s, err := f.open()
	f.must(err)
	go s.Serve()
	f.t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s.Close(ctx)
	})
	return s, Client{f.path("s")}
}

func (f *fixture) fifo(name string) string {
	f.t.Helper()
	f.must(unix.Mkfifo(f.path(name), 0o600))
	return f.path(name)
}

func (f *fixture) lines(name string) int {
	data, _ := os.ReadFile(f.path(name))
	return bytes.Count(data, []byte("\n"))
}

// gate is a script that says it has started, then waits to be released.
type gate struct {
	f                *fixture
	started, release string
}

func (f *fixture) gate(name string) gate {
	g := gate{f, f.fifo(name + ".started"), f.fifo(name + ".release")}
	f.script(name, `echo run >> "$3"; echo up > "$1"; read x < "$2"`, nil, g.started, g.release, f.path(name+".count"))
	return g
}

func within[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatal("timed out")
		panic("unreachable")
	}
}

func (g gate) waitStarted() {
	g.f.t.Helper()
	done := make(chan error, 1)
	go func() { _, err := os.ReadFile(g.started); done <- err }()
	g.f.must(within(g.f.t, done))
}

func (g gate) open() {
	g.f.t.Helper()
	done := make(chan error, 1)
	go func() { done <- os.WriteFile(g.release, []byte("go\n"), 0o600) }()
	g.f.must(within(g.f.t, done))
}

type result struct {
	out Outcome
	err error
}

func async(c Client, ctx context.Context, req Request) <-chan result {
	ch := make(chan result, 1)
	go func() { out, err := c.Run(ctx, req); ch <- result{out, err} }()
	return ch
}

func request(id, name string) Request {
	return Request{RunID: "run-" + id + "-0000", RequestID: strings.Repeat("ab", 16), Name: name,
		Operation: Save, SnapshotID: "snap-1", Stack: "media", Service: "db"}
}

// done waits until the run is no longer active.
func done(s *Server, id string) {
	s.mu.Lock()
	j := s.jobs[id]
	s.mu.Unlock()
	if j != nil {
		<-j.done
	}
}

func want(t *testing.T, out Outcome, err error, state State) {
	t.Helper()
	if err != nil || out.State != state {
		t.Fatalf("got %+v, %v; want %s", out, err, state)
	}
}

func wantRefused(t *testing.T, out Outcome, err error) {
	t.Helper()
	if !errors.Is(err, ErrRefused) || out.State != "" {
		t.Fatalf("got %+v, %v; want a refusal", out, err)
	}
}

func TestRunEnvironmentAndOutput(t *testing.T) {
	t.Setenv("HOSTHELPER_CANARY", "do-not-leak")
	f := newFixture(t)
	f.script("env", `env > "$1"; echo "$2"; echo script-secret; echo more-secret >&2`, nil, f.path("env"), "a b; $(touch x)")
	f.script("fail", "exit 7", nil)
	_, c := f.start()
	ctx := context.Background()

	req := request("env", "env")
	out, err := c.Run(ctx, req)
	want(t, out, err, Succeeded)
	data, err := os.ReadFile(f.path("env"))
	f.must(err)
	allowed := map[string]string{
		"PATH": scriptPath, "BRINE_RUN_ID": req.RunID, "BRINE_NAME": "env", "BRINE_OPERATION": "save",
		"BRINE_SNAPSHOT_ID": "snap-1", "BRINE_STACK": "media", "BRINE_SERVICE": "db",
		// Set by the shell itself.
		"PWD": "/", "SHLVL": "", "_": "", "OLDPWD": "",
	}
	seen := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		key, value, _ := strings.Cut(line, "=")
		expected, ok := allowed[key]
		if !ok || expected != "" && value != expected {
			t.Errorf("unexpected environment %q", line)
		}
		if strings.HasPrefix(key, "BRINE_") {
			seen++
		}
	}
	if seen != 6 {
		t.Errorf("got %d BRINE_ variables", seen)
	}
	for _, logged := range []string{"script-secret", "more-secret", "a b; $(touch x)", req.RequestID} {
		if !strings.Contains(f.log.String(), logged) {
			t.Errorf("log lacks %q", logged)
		}
	}
	if strings.Contains(out.Detail, "secret") {
		t.Errorf("output reached the client: %+v", out)
	}
	rec, err := os.ReadFile(f.path("state/runs/" + req.RunID + ".json"))
	f.must(err)
	if !bytes.Contains(rec, []byte(req.RequestID)) || bytes.Contains(rec, []byte("secret")) {
		t.Errorf("record %s", rec)
	}

	out, err = c.Run(ctx, request("fail", "fail"))
	want(t, out, err, Failed)
	if out.ExitCode != 7 {
		t.Errorf("exit code %d", out.ExitCode)
	}
}

func TestOutputIsBounded(t *testing.T) {
	f := newFixture(t)
	f.script("loud", `head -c 1000000 /dev/zero`, nil)
	_, c := f.start()
	out, err := c.Run(context.Background(), request("loud", "loud"))
	want(t, out, err, Succeeded)
	if n := len(f.log.String()); n > 5*maxOutput {
		t.Errorf("logged %d bytes", n)
	}
}

func TestNamesStacksAndCheck(t *testing.T) {
	f := newFixture(t)
	f.script("zfs", `echo run >> "$1"`, map[string]any{"stacks": []string{"media"}}, f.path("count"))
	s, c := f.start()
	ctx := context.Background()

	f.must(c.Allowed(ctx, "zfs", "media", Restore))
	var messages []string
	var turnedDown []Request
	for i, test := range []struct{ name, stack string }{{"other", "media"}, {"zfs", "photos"}} {
		err := c.Allowed(ctx, test.name, test.stack, Save)
		if !errors.Is(err, ErrRefused) || strings.Contains(err.Error(), f.dir) || strings.Contains(err.Error(), "zfs") {
			t.Errorf("check %v: %v", test, err)
		}
		messages = append(messages, err.Error())
		req := request("no"+strconv.Itoa(i), test.name)
		req.Stack = test.stack
		out, err := c.Run(ctx, req)
		want(t, out, err, NotStarted)
		turnedDown = append(turnedDown, req)
	}
	if messages[0] != messages[1] {
		t.Errorf("the check tells unlisted from disallowed: %q", messages)
	}
	if f.lines("count") != 0 || s.records != 2 {
		t.Error("a refused request ran or was not recorded")
	}
	// The run IDs stay not_started, even once the request would be allowed.
	s.Close(ctx)
	f.script("other", "exit 0", nil)
	delete(f.commands["zfs"].(map[string]any), "stacks")
	_, c = f.start()
	for _, req := range turnedDown {
		out, err := c.Lookup(ctx, req.RunID)
		want(t, out, err, NotStarted)
		out, err = c.Run(ctx, req)
		want(t, out, err, NotStarted)
		out, err = c.Cancel(ctx, req.RunID)
		want(t, out, err, NotStarted)
	}
	if f.lines("count") != 0 {
		t.Error("ran")
	}
}

func TestLongestNames(t *testing.T) {
	f := newFixture(t)
	name := "a." + strings.Repeat("b", 61)
	f.script("x", "exit 0", nil)
	f.commands[name] = f.commands["x"]
	s, c := f.start()
	ctx := context.Background()
	req := request(strings.Repeat("0", 55), name)
	req.RunID = strings.Repeat("0123456789abcdef", 2)
	req.Stack = "A." + strings.Repeat("_", 253)
	req.Service = "S" + strings.Repeat(".", 254)
	f.must(c.Allowed(ctx, name, req.Stack, Save))
	out, err := c.Run(ctx, req)
	want(t, out, err, Succeeded)
	s.Close(ctx)
	_, c = f.start()
	out, err = c.Lookup(ctx, req.RunID)
	want(t, out, err, Succeeded)

	for _, change := range []func(*Request){
		func(r *Request) { r.Name += "b" },
		func(r *Request) { r.Stack += "a" },
		func(r *Request) { r.Service += "a" },
		func(r *Request) { r.Stack = ".." },
	} {
		other := req
		change(&other)
		if _, err := c.Run(ctx, other); !errors.Is(err, ErrNotSent) {
			t.Errorf("%+v: %v", other, err)
		}
	}
}

func TestServiceScriptsCannotRestoreOrRemove(t *testing.T) {
	f := newFixture(t)
	f.script("x", `echo run >> "$1"`, map[string]any{"starts_services": true, "allow_remove": true}, f.path("count"))
	_, c := f.start()
	ctx := context.Background()
	f.must(c.Allowed(ctx, "x", "media", Save))
	for _, op := range []Operation{Restore, Remove} {
		if err := c.Allowed(ctx, "x", "media", op); !errors.Is(err, ErrRefused) {
			t.Errorf("%s allowed: %v", op, err)
		}
		req := request("x"+string(op), "x")
		req.Operation = op
		out, err := c.Run(ctx, req)
		want(t, out, err, NotStarted)
		if f.lines("count") != 0 || !strings.Contains(f.log.String(), "cannot "+op.String()) {
			t.Errorf("%s ran, or the owner is not told why", op)
		}
	}
}

// The plain word is what an older helper took without an opt-in, so this one
// takes it from nobody, nor any operation it does not know.
func TestOtherOperationsAreRefused(t *testing.T) {
	f := newFixture(t)
	f.script("x", `echo run >> "$1"`, map[string]any{"allow_remove": true}, f.path("count"))
	_, c := f.start()
	for _, op := range []string{"remove", "delete", ""} {
		for _, action := range []string{actionCheck, actionRun} {
			req := request("x", "x")
			if action == actionCheck {
				req = Request{Name: "x", Stack: "media"}
			}
			req.Operation = Operation(op)
			conn, err := net.Dial("unix", c.Socket)
			f.must(err)
			f.must(json.NewEncoder(conn).Encode(message{action, req}))
			var res response
			f.must(json.NewDecoder(conn).Decode(&res))
			conn.Close()
			if res.State != stateRefused {
				t.Errorf("%s %q: %+v", action, op, res)
			}
		}
	}
	if f.lines("count") != 0 {
		t.Error("the script ran")
	}
}

// Removal needs the owner's word: a script that ignores the operation's name
// would run its save.
func TestRemoveNeedsOptIn(t *testing.T) {
	f := newFixture(t)
	f.script("old", `echo run >> "$1"`, nil, f.path("old"))
	f.script("off", `echo run >> "$1"`, map[string]any{"allow_remove": false}, f.path("off"))
	f.script("new", `echo "$BRINE_OPERATION $BRINE_SNAPSHOT_ID" >> "$1"`, map[string]any{"allow_remove": true}, f.path("new"))
	f.script("other", `echo run >> "$1"`, map[string]any{"allow_remove": true, "stacks": []string{"photos"}}, f.path("other"))
	_, c := f.start()
	ctx := context.Background()
	for _, name := range []string{"old", "off", "other"} {
		if err := c.Allowed(ctx, name, "media", Remove); !errors.Is(err, ErrRefused) || strings.Contains(err.Error(), "allow_remove") {
			t.Errorf("%s: %v", name, err)
		}
		req := request(name, name)
		req.Operation = Remove
		out, err := c.Run(ctx, req)
		want(t, out, err, NotStarted)
		// The refusal is the run's result: it never runs.
		out, err = c.Lookup(ctx, req.RunID)
		want(t, out, err, NotStarted)
		if f.lines(name) != 0 {
			t.Errorf("%s ran", name)
		}
	}
	if !strings.Contains(f.log.String(), "not marked allow_remove") {
		t.Error("the owner is not told why")
	}
	f.must(c.Allowed(ctx, "old", "media", Save))
	f.must(c.Allowed(ctx, "new", "media", Remove))
	req := request("new", "new")
	req.Operation = Remove
	out, err := c.Run(ctx, req)
	want(t, out, err, Succeeded)
	out, err = c.Lookup(ctx, req.RunID)
	want(t, out, err, Succeeded)
	if data, _ := os.ReadFile(f.path("new")); string(data) != "remove snap-1\n" {
		t.Errorf("ran %q", data)
	}
}

// wait returns once nothing holds the lock of the request's stack and service.
func (s *Server) wait(t *testing.T, req Request) {
	t.Helper()
	sum := sha256.Sum256([]byte(req.Stack + "\x00" + req.Service))
	lock, err := os.Open(filepath.Join(s.locks(), hex.EncodeToString(sum[:])))
	if err != nil {
		t.Fatal(err)
	}
	freed := make(chan error, 1)
	go func() { freed <- syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) }()
	if err := errors.Join(within(t, freed), lock.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownBecomesStoppedOnceProven(t *testing.T) {
	for name, laterRun := range map[string]bool{"idle": false, "during a later run": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.script("x", f.service(), nil)
			g := f.gate("later")
			s, c := f.start()
			ctx := context.Background()
			req := request("x", "x")
			out, err := c.Run(ctx, req)
			want(t, out, err, Unknown)
			for range 2 {
				out, err = c.Cancel(ctx, req.RunID)
				want(t, out, err, Unknown)
				out, err = c.Lookup(ctx, req.RunID)
				want(t, out, err, Unknown)
			}

			released := make(chan error, 1)
			go func() {
				w, err := os.OpenFile(f.path("never"), os.O_WRONLY, 0)
				if err == nil {
					err = w.Close()
				}
				released <- err
			}()
			f.must(within(t, released))
			s.wait(t, req)
			var later <-chan result
			if laterRun {
				later = async(c, ctx, request("later", "later"))
				g.waitStarted()
			}
			for range 2 {
				out, err = c.Cancel(ctx, req.RunID)
				want(t, out, err, Stopped)
				out, err = c.Lookup(ctx, req.RunID)
				want(t, out, err, Stopped)
			}
			if laterRun {
				g.open()
				r := within(t, later)
				want(t, r.out, r.err, Succeeded)
			}
			s.Close(ctx)
			_, c = f.start()
			out, err = c.Lookup(ctx, req.RunID)
			want(t, out, err, Stopped)
		})
	}
}

// A process that closed the descriptors shows only in the process group, which
// matters when the helper did not live to kill it.
func TestLiveProcessGroupStaysUnknown(t *testing.T) {
	f := newFixture(t)
	s, c := f.start()
	never := f.fifo("never")
	child := exec.Command("/bin/cat", never)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	f.must(child.Start())
	t.Cleanup(func() { child.Process.Kill() })
	rec := record{Request: request("x", "x"), State: Unknown, PGID: child.Process.Pid}
	f.must(s.write(rec))
	ctx := context.Background()
	out, err := c.Cancel(ctx, rec.RunID)
	want(t, out, err, Unknown)
	f.must(child.Process.Kill())
	child.Wait()
	out, err = c.Lookup(ctx, rec.RunID)
	want(t, out, err, Stopped)
}

// A process outside the group that kept only the output can never be proven
// gone.
func TestEscapedProcessStaysUnknown(t *testing.T) {
	f := newFixture(t)
	never := f.fifo("never")
	t.Cleanup(func() {
		if w, err := os.OpenFile(never, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	f.script("x", `/bin/bash -c 'set -m; /bin/bash -c "exec 10>&- 11>&-; exec cat \"\$0\"" "$0" &' "$1"`, nil, never)
	_, c := f.start()
	ctx := context.Background()
	out, err := c.Run(ctx, request("x", "x"))
	want(t, out, err, Unknown)
	out, err = c.Cancel(ctx, request("x", "x").RunID)
	want(t, out, err, Unknown)
}

func TestUnrecordedCancelIsAnError(t *testing.T) {
	f := newFixture(t)
	g := f.gate("x")
	s, c := f.start()
	ctx := context.Background()
	s.mu.Lock()
	s.maxRecords = 0
	s.mu.Unlock()
	if out, err := c.Cancel(ctx, "run-unseen-0000"); err == nil {
		t.Errorf("full records: %+v", out)
	}
	if os.Geteuid() == 0 {
		t.Skip("root writes into any folder")
	}
	s.mu.Lock()
	s.maxRecords = maxRecords
	s.mu.Unlock()
	req := request("x", "x")
	run := async(c, ctx, req)
	g.waitStarted()
	runs := f.path("state/runs")
	f.must(os.Chmod(runs, 0o500))
	defer os.Chmod(runs, 0o700)
	if out, err := c.Cancel(ctx, req.RunID); err == nil {
		t.Errorf("running: %+v", out)
	}
	r := within(t, run)
	want(t, r.out, r.err, Unknown)
	if out, err := c.Cancel(ctx, "run-unseen-0000"); err == nil {
		t.Errorf("not yet arrived: %+v", out)
	}
	if _, err := c.Lookup(ctx, "run-unseen-0000"); !errors.Is(err, ErrNotFound) {
		t.Errorf("lookup: %v", err)
	}
	// Nothing could be recorded, so it is not not_started.
	other := request("other", "x")
	other.Service = "web"
	out, err := c.Run(ctx, other)
	wantRefused(t, out, err)
}

func TestUnsafeFilesStopStart(t *testing.T) {
	for name, test := range map[string]struct {
		want  string // in the error; empty means it starts
		spoil func(f *fixture, script string)
	}{
		"untouched":       {"", func(*fixture, string) {}},
		"writable config": {"writable by group", func(f *fixture, _ string) { f.must(os.Chmod(f.config, 0o620)) }},
		"writable script": {"writable by group", func(f *fixture, script string) { f.must(os.Chmod(script, 0o702)) }},
		"writable parent": {"writable by group", func(f *fixture, _ string) { f.must(os.Chmod(f.path("bin"), 0o770)) }},
		"writable top":    {"writable by group", func(f *fixture, _ string) { f.must(os.Chmod(f.dir, 0o777)) }},
		"not executable":  {"not executable", func(f *fixture, script string) { f.must(os.Chmod(script, 0o600)) }},
		"symlinked script": {"is a symlink", func(f *fixture, script string) {
			f.must(os.Rename(script, script+".real"))
			f.must(os.Symlink(script+".real", script))
		}},
		"symlinked parent": {"is a symlink", func(f *fixture, _ string) {
			f.must(os.Rename(f.path("bin"), f.path("real")))
			f.must(os.Symlink(f.path("real"), f.path("bin")))
		}},
		"symlinked config": {"is a symlink", func(f *fixture, _ string) {
			f.must(os.Rename(f.config, f.config+".real"))
			f.must(os.Symlink(f.config+".real", f.config))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.must(os.Mkdir(f.path("bin"), 0o700))
			script := f.script("bin/x", "exit 0", nil)
			f.commands["x"] = f.commands["bin/x"]
			delete(f.commands, "bin/x")
			f.writeConfig()
			test.spoil(f, script)
			s, err := open(f.config, f.dir, log.New(io.Discard, "", 0))
			if err == nil {
				s.listener.Close()
				s.stateLock.Close()
			}
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}

func TestRealRootPaths(t *testing.T) {
	system, err := filepath.EvalSymlinks("/bin/ls")
	if err == nil {
		err = checkScript(system, "/")
	}
	if err != nil {
		t.Error(err)
	}
	// /tmp is writable by others, or a symlink to such a folder.
	f := newFixture(t)
	script := f.script("x", "exit 0", nil)
	if checkScript(script, "/") == nil {
		t.Fatal("accepted a script below a shared folder")
	}
}

func TestScriptCheckedAgainBeforeEachRun(t *testing.T) {
	f := newFixture(t)
	script := f.script("x", `echo run >> "$1"`, nil, f.path("count"))
	_, c := f.start()
	ctx := context.Background()
	out, err := c.Run(ctx, request("one", "x"))
	want(t, out, err, Succeeded)

	f.must(os.Chmod(script, 0o722))
	if err := c.Allowed(ctx, "x", "media", Save); !errors.Is(err, ErrRefused) {
		t.Errorf("check: %v", err)
	}
	req := request("two", "x")
	out, err = c.Run(ctx, req)
	want(t, out, err, NotStarted)
	if strings.Contains(out.Detail, f.dir) {
		t.Errorf("refusal names a path: %s", out.Detail)
	}
	out, err = c.Lookup(ctx, req.RunID)
	want(t, out, err, NotStarted)
	if f.lines("count") != 1 {
		t.Error("ran an unsafe script")
	}
}

func TestMalformedAndOversized(t *testing.T) {
	f := newFixture(t)
	f.script("x", `echo run >> "$1"`, nil, f.path("count"))
	s, c := f.start()

	for name, change := range map[string]func(*Request){
		"short run ID":  func(r *Request) { r.RunID = "a" },
		"run ID path":   func(r *Request) { r.RunID = "../../etc/x" },
		"request ID":    func(r *Request) { r.RequestID = "XYZ" },
		"name":          func(r *Request) { r.Name = "x;id" },
		"operation":     func(r *Request) { r.Operation = "delete" },
		"snapshot":      func(r *Request) { r.SnapshotID = "-rf" },
		"stack":         func(r *Request) { r.Stack = "a b" },
		"service":       func(r *Request) { r.Service = "../db" },
		"empty service": func(r *Request) { r.Service = "" },
	} {
		req := request("bad", "x")
		change(&req)
		if _, err := c.Run(context.Background(), req); !errors.Is(err, ErrNotSent) {
			t.Errorf("client, %s: %v", name, err)
		}
		data, err := json.Marshal(message{actionRun, req})
		f.must(err)
		if res := raw(t, c, string(data)); res.State != stateRefused {
			t.Errorf("server, %s: %+v", name, res)
		}
	}
	good, err := json.Marshal(message{actionRun, request("raw", "x")})
	f.must(err)
	for _, extra := range []string{`"command":"id"`, `"path":"/bin/sh"`, `"args":["-c"]`, `"env":{"A":"b"}`} {
		line := strings.TrimSuffix(string(good), "}") + "," + extra + "}"
		if res := raw(t, c, line); res.State != stateRefused {
			t.Errorf("%s: %+v", extra, res)
		}
	}
	big := string(good) + strings.Repeat(" ", 2*maxMessage)
	if res := raw(t, c, big); res.State != stateRefused && res.State != "" {
		t.Errorf("oversized: %+v", res)
	}
	if f.lines("count") != 0 || s.records != 0 {
		t.Error("a bad request ran or was recorded")
	}
}

// raw sends one line as it is. A connection the helper drops reads as empty.
func raw(t *testing.T, c Client, line string) response {
	t.Helper()
	conn, err := net.Dial("unix", c.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	conn.Write([]byte(line + "\n"))
	var res response
	if data, err := bufio.NewReader(conn).ReadBytes('\n'); err == nil {
		if err := json.Unmarshal(data, &res); err != nil {
			t.Fatal(err)
		}
	}
	return res
}

func TestOtherUsersAreRefused(t *testing.T) {
	f := newFixture(t)
	f.script("x", `echo run >> "$1"`, nil, f.path("count"))
	s, c := f.start()
	info, err := os.Stat(c.Socket)
	f.must(err)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("socket mode %v", info.Mode())
	}
	// The peer is read as this user, not as some other id that is allowed.
	s.uids = map[uint32]bool{uint32(os.Geteuid()): true}
	if err := c.Allowed(context.Background(), "x", "media", Save); err != nil {
		t.Fatal(err)
	}
	s.uids = map[uint32]bool{uint32(os.Geteuid()) + 1: true}
	out, err := c.Run(context.Background(), request("x", "x"))
	wantRefused(t, out, err)
	if f.lines("count") != 0 {
		t.Error("ran")
	}
}

func TestRunIDNeverRunsTwice(t *testing.T) {
	f := newFixture(t)
	f.script("x", `echo run >> "$1"; exit 3`, nil, f.path("count"))
	s, c := f.start()
	ctx := context.Background()
	req := request("x", "x")
	for range 2 {
		out, err := c.Run(ctx, req)
		want(t, out, err, Failed)
		if out.ExitCode != 3 {
			t.Fatal(out.ExitCode)
		}
	}
	for name, change := range map[string]func(*Request){
		"operation":  func(r *Request) { r.Operation = Restore },
		"snapshot":   func(r *Request) { r.SnapshotID = "snap-2" },
		"request ID": func(r *Request) { r.RequestID = strings.Repeat("cd", 16) },
		"stack":      func(r *Request) { r.Stack = "photos" },
		"service":    func(r *Request) { r.Service = "web" },
		"name":       func(r *Request) { r.Name = "other" },
	} {
		other := req
		change(&other)
		out, err := c.Run(ctx, other)
		if !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %+v %v", name, out, err)
		}
	}
	// The record holds across a restart.
	s.Close(ctx)
	_, c = f.start()
	out, err := c.Run(ctx, req)
	want(t, out, err, Failed)
	out, err = c.Lookup(ctx, req.RunID)
	want(t, out, err, Failed)
	if f.lines("count") != 1 {
		t.Errorf("ran %d times", f.lines("count"))
	}
}

func TestFullRecordsRefuse(t *testing.T) {
	f := newFixture(t)
	f.script("x", "exit 0", nil)
	s, c := f.start()
	s.maxRecords = 1
	ctx := context.Background()
	out, err := c.Run(ctx, request("one", "x"))
	want(t, out, err, Succeeded)
	out, err = c.Run(ctx, request("two", "x"))
	wantRefused(t, out, err)
	out, err = c.Run(ctx, request("one", "x"))
	want(t, out, err, Succeeded)
}

func TestDisconnectAndConcurrency(t *testing.T) {
	f := newFixture(t)
	g := f.gate("slow")
	f.script("quick", "exit 0", nil)
	s, c := f.start()
	s.maxRunning = 2
	ctx, disconnect := context.WithCancel(context.Background())
	req := request("slow", "slow")
	first := async(c, ctx, req)
	g.waitStarted()

	bg := context.Background()
	out, err := c.Run(bg, req)
	want(t, out, err, Running)
	// One run per stack and service; another service is free.
	out, err = c.Run(bg, request("same", "quick"))
	want(t, out, err, NotStarted)
	other := request("other", "quick")
	other.Service = "web"
	out, err = c.Run(bg, other)
	want(t, out, err, Succeeded)
	s.mu.Lock()
	s.maxRunning = 1
	s.mu.Unlock()
	other = request("many", "quick")
	other.Service = "web"
	out, err = c.Run(bg, other)
	want(t, out, err, NotStarted)

	disconnect()
	r := within(t, first)
	want(t, r.out, r.err, Unknown)
	// The disconnect did not stop the run.
	out, err = c.Lookup(bg, req.RunID)
	want(t, out, err, Running)
	g.open()
	done(s, req.RunID)
	out, err = c.Lookup(bg, req.RunID)
	want(t, out, err, Succeeded)
	if f.lines("slow.count") != 1 {
		t.Error("ran twice")
	}
}

// held starts a script whose background child keeps a FIFO open, and returns a
// channel that closes when every writer of that FIFO is gone.
func (f *fixture) held(name string, extra map[string]any) <-chan error {
	alive, never := f.fifo(name+".alive"), f.fifo(name+".never")
	f.script(name, `exec 3> "$1"; cat "$2" & echo up >&3; wait`, extra, alive, never)
	gone := make(chan error, 1)
	go func() {
		_, err := os.ReadFile(alive)
		gone <- err
	}()
	return gone
}

func TestTimeoutKillsTheProcessGroup(t *testing.T) {
	f := newFixture(t)
	gone := f.held("x", map[string]any{"timeout": "1s"})
	_, c := f.start()
	out, err := c.Run(context.Background(), request("x", "x"))
	want(t, out, err, Stopped)
	if out.Detail != "timed out" {
		t.Error(out.Detail)
	}
	f.must(within(t, gone))
}

// The leftover is killed, so the run has stopped, with no result.
func TestLeftoverProcessIsStopped(t *testing.T) {
	f := newFixture(t)
	never := f.fifo("never")
	// Its output is redirected, so only the inherited descriptor shows it.
	f.script("x", `cat "$1" > /dev/null 2>&1 & exit 0`, nil, never)
	_, c := f.start()
	out, err := c.Run(context.Background(), request("x", "x"))
	want(t, out, err, Stopped)
}

func TestCancel(t *testing.T) {
	for _, op := range []Operation{Save, Remove} {
		t.Run(string(op), func(t *testing.T) { testCancel(t, op) })
	}
}

func testCancel(t *testing.T, op Operation) {
	f := newFixture(t)
	request := func(id, name string) Request {
		req := request(id, name)
		req.Operation = op
		return req
	}
	alive, never := f.fifo("alive"), f.fifo("never")
	g := gate{f, f.fifo("started"), ""}
	removes := map[string]any{"allow_remove": true}
	f.script("x", `exec 3> "$1"; cat "$2" & echo up > "$3"; wait`, removes, alive, never, g.started)
	f.script("quick", "exit 0", removes)
	_, c := f.start()
	gone := make(chan error, 1)
	go func() { _, err := os.ReadFile(alive); gone <- err }()
	ctx := context.Background()
	req := request("x", "x")
	run := async(c, ctx, req)
	g.waitStarted()

	out, err := c.Cancel(ctx, req.RunID)
	want(t, out, err, Stopped)
	r := within(t, run)
	want(t, r.out, r.err, Stopped)
	f.must(within(t, gone))
	out, err = c.Lookup(ctx, req.RunID)
	want(t, out, err, Stopped)

	// A finished run keeps its result.
	quick := request("quick", "quick")
	out, err = c.Run(ctx, quick)
	want(t, out, err, Succeeded)
	out, err = c.Cancel(ctx, quick.RunID)
	want(t, out, err, Succeeded)

	// A cancel that overtakes its run stops it from starting.
	late := request("late", "quick")
	for range 2 {
		out, err = c.Cancel(ctx, late.RunID)
		want(t, out, err, NotStarted)
	}
	out, err = c.Run(ctx, late)
	want(t, out, err, NotStarted)
}

func TestCloseStopsRuns(t *testing.T) {
	f := newFixture(t)
	g := f.gate("x")
	s, c := f.start()
	req := request("x", "x")
	run := async(c, context.Background(), req)
	g.waitStarted()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.Close(ctx)
	r := within(t, run)
	want(t, r.out, r.err, Stopped)
	_, c = f.start()
	out, err := c.Lookup(context.Background(), req.RunID)
	want(t, out, err, Stopped)
}

func TestKilledHelper(t *testing.T) {
	f := newFixture(t)
	g := f.gate("x")
	f.writeConfig()
	helper := exec.Command(os.Args[0])
	helper.Env = append(os.Environ(), "HOSTHELPER_TEST_CONFIG="+f.config)
	stdout, err := helper.StdoutPipe()
	f.must(err)
	f.must(helper.Start())
	t.Cleanup(func() { helper.Process.Kill() })
	_, err = bufio.NewReader(stdout).ReadString('\n')
	f.must(err)

	ctx := context.Background()
	c := Client{f.path("s")}
	req := request("x", "x")
	run := async(c, ctx, req)
	g.waitStarted()
	f.must(helper.Process.Kill())
	helper.Wait()
	r := within(t, run)
	want(t, r.out, r.err, Unknown)

	s, c := f.start()
	out, err := c.Lookup(ctx, req.RunID)
	want(t, out, err, Unknown)
	out, err = c.Run(ctx, req)
	want(t, out, err, Unknown)
	// The orphaned script still holds its stack and service.
	out, err = c.Run(ctx, request("next", "x"))
	want(t, out, err, NotStarted)
	out, err = c.Cancel(ctx, req.RunID)
	want(t, out, err, Unknown)

	g.open()
	s.wait(t, req)
	// The orphan is not this test's child, so when it is reaped, and its group
	// with it, is not known here. TestLiveProcessGroupStaysUnknown covers that.
	rec, err := s.read(req.RunID)
	f.must(err)
	if rec.PGID == 0 {
		t.Log("killed before the process group was recorded")
	}
	rec.PGID = 0
	f.must(s.write(rec))
	out, err = c.Cancel(ctx, req.RunID)
	want(t, out, err, Stopped)
	if f.lines("x.count") != 1 {
		t.Errorf("ran %d times", f.lines("x.count"))
	}
}

// A leftover that closed the inherited descriptors, as many daemons and
// language runtimes do, is still in the process group.
func TestLeftoverWithoutDescriptorsIsStopped(t *testing.T) {
	f := newFixture(t)
	never := f.fifo("never")
	// Only bash can close descriptors above 9.
	f.script("x", `/bin/bash -c 'exec 10>&- 11>&-; exec cat "$0"' "$1" > /dev/null 2>&1 &`, nil, never)
	_, c := f.start()
	// Releases a leftover that was not killed.
	t.Cleanup(func() {
		if w, err := os.OpenFile(never, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	out, err := c.Run(context.Background(), request("x", "x"))
	want(t, out, err, Stopped)
}

// Only a socket that refuses connections is stale. Any other failure to reach
// it may hide a helper that is listening.
func TestUnreachableSocketIsKept(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can connect to any socket")
	}
	f := newFixture(t)
	l, err := net.Listen("unix", f.path("s"))
	f.must(err)
	defer l.Close()
	f.must(os.Chmod(f.path("s"), 0))
	before, err := os.Lstat(f.path("s"))
	f.must(err)
	if s, err := f.open(); err == nil {
		s.listener.Close()
		t.Fatal("started")
	}
	after, err := os.Lstat(f.path("s"))
	f.must(err)
	if !os.SameFile(before, after) {
		t.Error("replaced the socket")
	}
}

func TestStaleSocketIsReplaced(t *testing.T) {
	f := newFixture(t)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: f.path("s"), Net: "unix"})
	f.must(err)
	l.SetUnlinkOnClose(false)
	f.must(l.Close())
	_, c := f.start()
	if _, err := c.Lookup(context.Background(), "run-unseen-0000"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

func TestSocketGroup(t *testing.T) {
	f := newFixture(t)
	f.writeConfig()
	gid := os.Getegid()
	setGID := func(gid int) {
		data, err := json.Marshal(map[string]any{"socket": f.path("s"), "state_dir": f.path("state"), "socket_gid": gid})
		f.must(err)
		f.must(os.WriteFile(f.config, data, 0o600))
	}
	setGID(-1)
	if s, err := open(f.config, f.dir, log.New(io.Discard, "", 0)); err == nil {
		s.listener.Close()
		t.Fatal("accepted a negative socket_gid")
	}
	setGID(gid)
	s, err := open(f.config, f.dir, log.New(io.Discard, "", 0))
	f.must(err)
	defer s.listener.Close()
	info, err := os.Lstat(f.path("s"))
	f.must(err)
	if info.Mode().Perm() != 0o660 || int(info.Sys().(*syscall.Stat_t).Gid) != gid {
		t.Errorf("socket %v, group %d", info.Mode(), info.Sys().(*syscall.Stat_t).Gid)
	}
}

// lines passes each log line on, for a test that waits for one.
type lines chan string

func (l lines) Write(p []byte) (int, error) {
	select {
	case l <- string(p):
	default:
	}
	return len(p), nil
}

// Running out of descriptors must not end the helper: systemd would then kill
// the scripts that are running.
func TestServeOutlastsTooManyOpenFiles(t *testing.T) {
	f := newFixture(t)
	f.writeConfig()
	logged := make(lines, 100)
	s, err := open(f.config, f.dir, log.New(logged, "", 0))
	f.must(err)
	served := make(chan error, 1)
	go func() { served <- s.Serve() }()
	t.Cleanup(func() { s.Close(context.Background()) })

	// The clients' sockets exist before the descriptors run out. There are two
	// because macOS drops the connection that it could not accept.
	var clients [2]int
	for i := range clients {
		clients[i], err = unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		f.must(err)
		defer unix.Close(clients[i])
	}

	var limit, low unix.Rlimit
	f.must(unix.Getrlimit(unix.RLIMIT_NOFILE, &limit))
	low = limit
	low.Cur = 256
	f.must(unix.Setrlimit(unix.RLIMIT_NOFILE, &low))
	var fill []*os.File
	release := func() {
		for _, file := range fill {
			file.Close()
		}
		fill = nil
		f.must(unix.Setrlimit(unix.RLIMIT_NOFILE, &limit))
	}
	defer release()
	for {
		file, err := os.Open(os.DevNull)
		if errors.Is(err, syscall.EMFILE) {
			break
		}
		f.must(err)
		fill = append(fill, file)
	}

	// The second error shows that it goes on, and waits longer.
	for i, wait := range []string{"in 5ms", "in 10ms"} {
		f.must(unix.Connect(clients[i], &unix.SockaddrUnix{Name: f.path("s")}))
		select {
		case line := <-logged:
			if !strings.Contains(line, "too many open files") || !strings.Contains(line, wait) {
				t.Fatalf("logged %q", line)
			}
		case err := <-served:
			t.Fatalf("stopped serving: %v", err)
		case <-time.After(20 * time.Second):
			t.Fatal("no accept error")
		}
	}
	release()

	if _, err := (Client{f.path("s")}).Lookup(context.Background(), "run-unseen-0000"); !errors.Is(err, ErrNotFound) {
		t.Errorf("lookup: %v", err)
	}
}

// service is a script line that leaves a process behind as `podman run -d`
// does: outside the process group, without the output, with the inherited
// descriptors. It runs until the test ends. Job control gives it its own group.
func (f *fixture) service() string {
	never := f.fifo("never")
	f.t.Cleanup(func() {
		if w, err := os.OpenFile(never, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
	})
	return `/bin/bash -c 'set -m; cat "$0" > /dev/null 2>&1 &' '` + never + `'`
}

func TestStartedServices(t *testing.T) {
	starts := map[string]any{"starts_services": true}
	for name, test := range map[string]struct {
		extra map[string]any
		then  string // after the service has started
		state State
		busy  bool // the stack and service stay locked
	}{
		"not marked": {nil, "exit 0", Unknown, true},
		"success":    {starts, "exit 0", Succeeded, false},
		"failure":    {starts, "exit 3", Failed, false},
		"signal":     {starts, "kill -9 $$", Unknown, true},
		"timeout":    {map[string]any{"starts_services": true, "timeout": "1s"}, "sleep 60", Unknown, true},
		// Still in the group, so it is not taken for a service.
		"child in the group": {starts, `cat "$1" > /dev/null 2>&1 &`, Unknown, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.script("x", f.service()+"\n"+test.then, test.extra, f.path("never"))
			f.script("quick", "exit 0", nil)
			_, c := f.start()
			ctx := context.Background()
			out, err := c.Run(ctx, request("x", "x"))
			want(t, out, err, test.state)
			out, err = c.Run(ctx, request("next", "quick"))
			if test.busy {
				want(t, out, err, NotStarted)
			} else {
				want(t, out, err, Succeeded)
			}
		})
	}
}
