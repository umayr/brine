//go:build linux || darwin

package hosthelper

import (
	"bufio"
	"bytes"
	"context"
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

func want(t *testing.T, out Outcome, err error, status Status) {
	t.Helper()
	if err != nil || out.Status != status {
		t.Fatalf("got %+v, %v; want %s", out, err, status)
	}
}

func wantRefused(t *testing.T, out Outcome, err error) {
	t.Helper()
	if !errors.Is(err, ErrRefused) || out.Status != "" {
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
	want(t, out, err, Success)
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
	want(t, out, err, Success)
	if n := len(f.log.String()); n > 5*maxOutput {
		t.Errorf("logged %d bytes", n)
	}
}

func TestNamesStacksAndCheck(t *testing.T) {
	f := newFixture(t)
	f.script("zfs", `echo run >> "$1"`, map[string]any{"stacks": []string{"media"}}, f.path("count"))
	s, c := f.start()
	ctx := context.Background()

	f.must(c.Check(ctx, "zfs", "media", Restore))
	var messages []string
	for _, test := range []struct{ name, stack string }{{"other", "media"}, {"zfs", "photos"}} {
		err := c.Check(ctx, test.name, test.stack, Save)
		if !errors.Is(err, ErrRefused) || strings.Contains(err.Error(), f.dir) || strings.Contains(err.Error(), "zfs") {
			t.Errorf("check %v: %v", test, err)
		}
		messages = append(messages, err.Error())
		req := request("no", test.name)
		req.Stack = test.stack
		out, err := c.Run(ctx, req)
		wantRefused(t, out, err)
	}
	if messages[0] != messages[1] {
		t.Errorf("the check tells unlisted from disallowed: %q", messages)
	}
	if f.lines("count") != 0 || s.records != 0 {
		t.Error("a refused request ran or was recorded")
	}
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
	want(t, out, err, Success)

	f.must(os.Chmod(script, 0o722))
	if err := c.Check(ctx, "x", "media", Save); !errors.Is(err, ErrRefused) {
		t.Errorf("check: %v", err)
	}
	req := request("two", "x")
	out, err = c.Run(ctx, req)
	wantRefused(t, out, err)
	if strings.Contains(err.Error(), f.dir) {
		t.Errorf("refusal names a path: %v", err)
	}
	if _, err := c.Lookup(ctx, req.RunID); !errors.Is(err, ErrNotFound) {
		t.Errorf("lookup: %v", err)
	}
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
		if res := raw(t, c, string(data)); res.Status != statusRefused {
			t.Errorf("server, %s: %+v", name, res)
		}
	}
	good, err := json.Marshal(message{actionRun, request("raw", "x")})
	f.must(err)
	for _, extra := range []string{`"command":"id"`, `"path":"/bin/sh"`, `"args":["-c"]`, `"env":{"A":"b"}`} {
		line := strings.TrimSuffix(string(good), "}") + "," + extra + "}"
		if res := raw(t, c, line); res.Status != statusRefused {
			t.Errorf("%s: %+v", extra, res)
		}
	}
	big := string(good) + strings.Repeat(" ", 2*maxMessage)
	if res := raw(t, c, big); res.Status != statusRefused && res.Status != "" {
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
	if err := c.Check(context.Background(), "x", "media", Save); err != nil {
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
	want(t, out, err, Success)
	out, err = c.Run(ctx, request("two", "x"))
	wantRefused(t, out, err)
	out, err = c.Run(ctx, request("one", "x"))
	want(t, out, err, Success)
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
	want(t, out, err, Unknown)
	if !out.Running {
		t.Error("a repeat does not say it is running")
	}
	// One run per stack and service; another service is free.
	out, err = c.Run(bg, request("same", "quick"))
	wantRefused(t, out, err)
	other := request("other", "quick")
	other.Service = "web"
	out, err = c.Run(bg, other)
	want(t, out, err, Success)
	s.mu.Lock()
	s.maxRunning = 1
	s.mu.Unlock()
	other = request("many", "quick")
	other.Service = "web"
	out, err = c.Run(bg, other)
	wantRefused(t, out, err)

	disconnect()
	r := within(t, first)
	want(t, r.out, r.err, Unknown)
	out, err = c.Lookup(bg, req.RunID)
	want(t, out, err, Unknown)
	if !out.Running {
		t.Error("the disconnect stopped the run")
	}
	g.open()
	done(s, req.RunID)
	out, err = c.Lookup(bg, req.RunID)
	want(t, out, err, Success)
	if out.Running || f.lines("slow.count") != 1 {
		t.Error("still running, or ran twice")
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
	want(t, out, err, Unknown)
	if out.Detail != "timed out" {
		t.Error(out.Detail)
	}
	f.must(within(t, gone))
}

func TestLeftoverProcessIsUnknown(t *testing.T) {
	f := newFixture(t)
	never := f.fifo("never")
	// Its output is redirected, so only the inherited descriptor shows it.
	f.script("x", `cat "$1" > /dev/null 2>&1 & exit 0`, nil, never)
	_, c := f.start()
	out, err := c.Run(context.Background(), request("x", "x"))
	want(t, out, err, Unknown)
}

func TestCancel(t *testing.T) {
	f := newFixture(t)
	alive, never := f.fifo("alive"), f.fifo("never")
	g := gate{f, f.fifo("started"), ""}
	f.script("x", `exec 3> "$1"; cat "$2" & echo up > "$3"; wait`, nil, alive, never, g.started)
	f.script("quick", "exit 0", nil)
	_, c := f.start()
	gone := make(chan error, 1)
	go func() { _, err := os.ReadFile(alive); gone <- err }()
	ctx := context.Background()
	req := request("x", "x")
	run := async(c, ctx, req)
	g.waitStarted()

	out, err := c.Cancel(ctx, req.RunID)
	want(t, out, err, Unknown)
	if !out.Ended || out.Running {
		t.Errorf("%+v", out)
	}
	r := within(t, run)
	want(t, r.out, r.err, Unknown)
	f.must(within(t, gone))
	out, err = c.Lookup(ctx, req.RunID)
	want(t, out, err, Unknown)

	// A finished run keeps its result.
	quick := request("quick", "quick")
	out, err = c.Run(ctx, quick)
	want(t, out, err, Success)
	out, err = c.Cancel(ctx, quick.RunID)
	want(t, out, err, Success)

	// A cancel that overtakes its run stops it from starting.
	late := request("late", "quick")
	out, err = c.Cancel(ctx, late.RunID)
	want(t, out, err, Unknown)
	out, err = c.Run(ctx, late)
	wantRefused(t, out, err)
}

func TestCloseStopsRunsAsUnknown(t *testing.T) {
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
	want(t, r.out, r.err, Unknown)
	_, c = f.start()
	out, err := c.Lookup(context.Background(), req.RunID)
	want(t, out, err, Unknown)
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
	wantRefused(t, out, err)
	out, err = c.Cancel(ctx, req.RunID)
	want(t, out, err, Unknown)
	if out.Ended {
		t.Error("says the orphan ended")
	}

	lock, err := s.lockTarget(req)
	if err == nil {
		t.Fatal("the lock is free")
	}
	entries, err := os.ReadDir(s.locks())
	f.must(err)
	lock, err = os.Open(filepath.Join(s.locks(), entries[0].Name()))
	f.must(err)
	g.open()
	freed := make(chan error, 1)
	go func() { freed <- syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) }()
	f.must(within(t, freed))
	f.must(lock.Close())
	out, err = c.Cancel(ctx, req.RunID)
	want(t, out, err, Unknown)
	if !out.Ended || f.lines("x.count") != 1 {
		t.Errorf("ended %v, ran %s times", out.Ended, strconv.Itoa(f.lines("x.count")))
	}
}

// A leftover that closed the inherited descriptors, as many daemons and
// language runtimes do, is still in the process group.
func TestLeftoverWithoutDescriptorsIsUnknown(t *testing.T) {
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
	want(t, out, err, Unknown)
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
		extra  map[string]any
		then   string // after the service has started
		status Status
		busy   bool // the stack and service stay locked
	}{
		"not marked": {nil, "exit 0", Unknown, true},
		"success":    {starts, "exit 0", Success, false},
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
			want(t, out, err, test.status)
			if out.Ended == test.busy {
				t.Errorf("ended: %+v", out)
			}
			out, err = c.Run(ctx, request("next", "quick"))
			if test.busy {
				wantRefused(t, out, err)
			} else {
				want(t, out, err, Success)
			}
		})
	}
}
