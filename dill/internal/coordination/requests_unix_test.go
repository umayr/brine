//go:build linux || darwin

package coordination

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/stacklock"
)

const (
	requestA = "0123456789abcdef0123456789abcdef"
	requestB = "fedcba9876543210fedcba9876543210"
)

func requestState(t *testing.T, path string) *State {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), requestWait)
	defer cancel()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func stateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func admit(t *testing.T, s *State, id, stack string) *PendingRequest {
	t.Helper()
	p, _, err := s.Admit(context.Background(), id, "print", "engine", stack, "up")
	if err != nil || p == nil {
		t.Fatal("not admitted", err)
	}
	t.Cleanup(p.Close)
	return p
}

func start(t *testing.T, p *PendingRequest) {
	t.Helper()
	if err := p.Lock(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
}

func lookup(t *testing.T, s *State, id string) RequestRecord {
	t.Helper()
	r, err := s.Lookup(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRequestRunsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := requestState(t, stateDir(t))
	p := admit(t, s, requestA, "app")
	again := func(print string) (*PendingRequest, RequestRecord, error) {
		return s.Admit(ctx, requestA, print, "engine", "app", "up")
	}
	// While it is live, from another state handle too.
	if other, r, err := again("print"); err != nil || other != nil || r.Phase != PhaseReceived {
		t.Fatal(other, r, err)
	}
	if _, _, err := again("other"); !errors.Is(err, ErrRequestReused) {
		t.Fatal(err)
	}
	start(t, p)
	if r := lookup(t, s, requestA); r.Phase != PhaseRunning {
		t.Fatal(r)
	}
	if _, err := s.Accept(ctx, requestA); !errors.Is(err, ErrStackBusy) {
		t.Fatal("accepted a running request", err)
	}
	resources := []RequestResource{{Kind: "container", Name: "app_web", Verb: "create", State: "done"}}
	if err := p.Update(resources, 2); err != nil {
		t.Fatal(err)
	}
	if r := lookup(t, s, requestA); len(r.Resources) != 1 || r.Events != 2 {
		t.Fatal(r)
	}
	if _, err := p.Finish(OutcomeDeclined, "", nil, 0); !errors.Is(err, ErrRequestInvalid) {
		t.Fatal("declined after starting", err)
	}
	if _, err := p.Finish(OutcomeSucceeded, "", resources, 3); err != nil {
		t.Fatal(err)
	}
	if other, r, err := again("print"); err != nil || other != nil || r.Outcome != OutcomeSucceeded {
		t.Fatal(other, r, err)
	}
	if _, _, err := again("other"); !errors.Is(err, ErrRequestReused) {
		t.Fatal(err)
	}
}

func TestRequestStackLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := requestState(t, stateDir(t))
	first := admit(t, s, requestA, "app")
	start(t, first)
	second := admit(t, s, requestB, "app")
	if err := second.Lock(ctx); !errors.Is(err, ErrStackBusy) {
		t.Fatal(err)
	}
	// Another stack, and the same name on another engine, run at once.
	start(t, admit(t, s, strings.Repeat("1", 32), "other"))
	p, _, err := s.Admit(ctx, strings.Repeat("2", 32), "print", "second-engine", "app", "up")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	start(t, p)
}

func TestRequestFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := requestState(t, stateDir(t))
	r, err := s.Fence(ctx, requestA)
	if err != nil || r.Outcome != OutcomeDeclined || r.Reason != RequestFenced {
		t.Fatal(r, err)
	}
	p, r, err := s.Admit(ctx, requestA, "print", "engine", "app", "up")
	if err != nil || p != nil || r.Reason != RequestFenced {
		t.Fatal("fenced ID admitted", p, r, err)
	}
	live := admit(t, s, requestB, "app")
	if r, err := s.Fence(ctx, requestB); err != nil || r.Phase != PhaseReceived {
		t.Fatal("fence changed a recorded request", r, err)
	}
	start(t, live)
}

func TestRequestUnknownBlocksUntilAccepted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := requestState(t, stateDir(t))
	p := admit(t, s, requestA, "app")
	start(t, p)
	if _, err := p.Finish(OutcomeUnknown, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	next := admit(t, s, requestB, "app")
	var blocked *BlockedError
	if err := next.Lock(ctx); !errors.As(err, &blocked) || blocked.RequestID != requestA {
		t.Fatal(err)
	}
	if r, err := s.Accept(ctx, requestA); err != nil || !r.Acknowledged || r.Outcome != OutcomeUnknown {
		t.Fatal(r, err)
	}
	if _, err := s.Accept(ctx, requestA); !errors.Is(err, ErrNotBlocking) {
		t.Fatal(err)
	}
	start(t, next)
}

// The watcher of jobs holds the lock of a blocked stack for a moment at a time.
func TestAcceptWaitsForAMomentsHolder(t *testing.T) {
	t.Parallel()
	s := requestState(t, stateDir(t))
	p := admit(t, s, requestA, "app")
	start(t, p)
	engine := p.record.Engine
	if _, err := p.Finish(OutcomeUnknown, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	held, err := s.TryHoldStack(engine, "app")
	if err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.Accept(gone, requestA); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("a caller that left: ", err)
	}
	time.AfterFunc(50*time.Millisecond, func() { held.Release() })
	if r, err := s.Accept(context.Background(), requestA); err != nil || !r.Acknowledged {
		t.Fatal(r, err)
	}
}

func TestRequestDamagedRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, body := range map[string]string{"empty": "", "garbage": "{", "wrong id": `{"version":"dill.request/1","id":"` + requestB + `","phase":"received"}`, "extra": `{"version":"dill.request/1","id":"` + requestA + `","phase":"received","more":1}`} {
		t.Run(name, func(t *testing.T) {
			dir := stateDir(t)
			s := requestState(t, dir)
			p := admit(t, s, requestA, "app")
			start(t, p)
			p.Close()
			if err := os.WriteFile(filepath.Join(dir, recordName(requestA)), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Lookup(ctx, requestA); !errors.Is(err, ErrRequestState) {
				t.Fatal("lookup", err)
			}
			if _, err := s.Fence(ctx, requestA); !errors.Is(err, ErrRequestState) {
				t.Fatal("fence", err)
			}
			if err := admit(t, s, requestB, "app").Lock(ctx); !errors.Is(err, ErrRequestState) {
				t.Fatal("stack with a damaged record unlocked", err)
			}
		})
	}
}

// TestRequestChild is the other process of the tests below.
func TestRequestChild(t *testing.T) {
	t.Parallel()
	dir := os.Getenv("DILL_TEST_REQUEST_DIR")
	if dir == "" {
		t.Skip("helper process")
	}
	s := requestState(t, dir)
	stop, _ := strconv.Atoi(os.Getenv("DILL_TEST_REQUEST_KILL"))
	if stop > 0 {
		writes := 0
		s.fault = func(string) error {
			if writes++; writes == stop {
				os.Exit(3)
			}
			return nil
		}
	}
	p := admit(t, s, requestA, "app")
	start(t, p)
	if stop == 0 {
		os.Stdout.WriteString("holding\n")
		bufio.NewReader(os.Stdin).ReadString('\n')
		os.Exit(3)
	}
	resources := []RequestResource{{Kind: "container", Name: "app_web", Verb: "create"}}
	if err := p.Update(resources, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Finish(OutcomeSucceeded, "", resources, 2); err != nil {
		t.Fatal(err)
	}
}

func requestChild(dir string, kill int) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestRequestChild$")
	cmd.Env = append(os.Environ(), "DILL_TEST_REQUEST_DIR="+dir, "DILL_TEST_REQUEST_KILL="+strconv.Itoa(kill))
	return cmd
}

func TestRequestTwoProcesses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := stateDir(t)
	s := requestState(t, dir)
	child := requestChild(dir, 0)
	in, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "holding\n" {
		t.Fatal(line, err)
	}
	if r := lookup(t, s, requestA); r.Phase != PhaseRunning {
		t.Fatal(r)
	}
	if r, err := s.Fence(ctx, requestA); err != nil || r.Phase != PhaseRunning {
		t.Fatal(r, err)
	}
	next := admit(t, s, requestB, "app")
	if err := next.Lock(ctx); !errors.Is(err, ErrStackBusy) {
		t.Fatal(err)
	}
	in.Write([]byte("die\n"))
	child.Wait()
	// Nobody asked for its status first: taking the lock finds it.
	var blocked *BlockedError
	if err := next.Lock(ctx); !errors.As(err, &blocked) {
		t.Fatal(err)
	}
	if r := lookup(t, s, requestA); r.Outcome != OutcomeUnknown || r.Reason != RequestInterrupted {
		t.Fatal(r)
	}
}

// Killed at every step of every write, a request is never left running, and its
// stack is blocked exactly when its outcome is unknown.
func TestRequestKilledAtEachWriteStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seen := map[string]bool{}
	for step := 1; ; step++ {
		dir := stateDir(t)
		s := requestState(t, dir)
		err := requestChild(dir, step).Run()
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 3) {
			t.Fatal(step, err)
		}
		r, lookupErr := s.Lookup(ctx, requestA)
		outcome := r.Outcome
		if errors.Is(lookupErr, ErrRequestNotFound) {
			outcome = "absent"
		} else if lookupErr != nil || r.Phase != PhaseFinished {
			t.Fatal(step, r, lookupErr)
		}
		seen[outcome] = true
		lockErr := admit(t, s, requestB, "app").Lock(ctx)
		var blocked *BlockedError
		if outcome == OutcomeUnknown && !errors.As(lockErr, &blocked) || outcome != OutcomeUnknown && lockErr != nil {
			t.Fatal(step, outcome, lockErr)
		}
		if err == nil {
			break // past the last step
		}
	}
	for _, outcome := range []string{"absent", OutcomeDeclined, OutcomeUnknown, OutcomeSucceeded} {
		if !seen[outcome] {
			t.Fatal("never saw", outcome, seen)
		}
	}
}

// Status is polled while the record is being replaced.
func TestRequestLookupDuringWrites(t *testing.T) {
	t.Parallel()
	s := requestState(t, stateDir(t))
	p := admit(t, s, requestA, "app")
	start(t, p)
	done := make(chan error)
	go func() {
		var err error
		for i := range 200 {
			if err = p.Update(nil, uint64(i)); err != nil {
				break
			}
		}
		done <- err
	}()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
		if _, err := s.Lookup(context.Background(), requestA); err != nil {
			t.Error(err)
			<-done
			return
		}
	}
}

func TestRequestEngineSetBeforeLock(t *testing.T) {
	t.Parallel()
	s := requestState(t, stateDir(t))
	p, _, err := s.Admit(context.Background(), requestA, "print", "", "app", "up")
	if err != nil || p == nil {
		t.Fatal("not admitted", err)
	}
	t.Cleanup(p.Close)
	if err := p.Lock(context.Background()); err == nil {
		t.Fatal("locked a request without an engine")
	}
	if err := p.SetEngine("engine"); err != nil {
		t.Fatal(err)
	}
	if err := p.SetEngine("other"); err == nil {
		t.Fatal("engine set twice")
	}
	if err := p.Lock(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lookup(t, s, requestA).Engine; got != "engine" {
		t.Fatalf("engine %q", got)
	}
}

// Only the resources of old resolved requests are dropped: the ID, what it was
// used for and the outcome stay, and an unresolved request keeps everything.
func TestRequestJournalIsTrimmed(t *testing.T) {
	t.Parallel()
	dir := stateDir(t)
	s := requestState(t, dir)
	resources := []RequestResource{{Kind: "container", Name: "web", Verb: "create", State: "done"}}
	id := func(n int) string { return fmt.Sprintf("%032x", n) }
	finish := func(n int, stack, outcome string) {
		t.Helper()
		p := admit(t, s, id(n), stack)
		start(t, p)
		if _, err := p.Finish(outcome, "", resources, 1); err != nil {
			t.Fatal(err)
		}
		// Older than the file system's clock can tell apart.
		when := time.Unix(int64(n), 0)
		if err := os.Chtimes(filepath.Join(dir, recordName(id(n))), when, when); err != nil {
			t.Fatal(err)
		}
	}
	finish(1, "web", OutcomeSucceeded)
	finish(2, "web", OutcomeUnknown)
	if _, err := s.Accept(context.Background(), id(2)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, recordName(id(2))), time.Unix(2, 0), time.Unix(2, 0)); err != nil {
		t.Fatal(err)
	}
	finish(3, "other", OutcomeSucceeded)
	finish(4, "other-unknown", OutcomeUnknown)
	for n := range keptRequests {
		finish(10+n, "web", OutcomeSucceeded)
	}
	finish(100, "web", OutcomeFailed)
	finish(101, "other-unknown-2", OutcomeSucceeded)
	for _, n := range []int{1, 2} {
		if r := lookup(t, s, id(n)); len(r.Resources) != 0 || r.Fingerprint == "" || r.Outcome == "" {
			t.Fatalf("%d: %+v", n, r)
		}
	}
	for _, n := range []int{3, 4, 11, 100} {
		if r := lookup(t, s, id(n)); len(r.Resources) != 1 {
			t.Fatalf("%d lost its resources", n)
		}
	}
	// What has been trimmed is retired: it has no file of its own to be read
	// again.
	for _, n := range []int{1, 2, 3, 4} {
		_, err := os.Stat(filepath.Join(dir, recordName(id(n))))
		if retired := errors.Is(err, os.ErrNotExist); retired != (n <= 2) || err != nil && !retired {
			t.Fatalf("%d is retired: %v %v", n, retired, err)
		}
	}
	// Its lock goes with it, and only then.
	locked := func(n int) bool { return stacklock.ExistsAt(s.dir, s.requestKey(id(n))) }
	for _, n := range []int{1, 2, 3, 4, 11, 100} {
		if locked(n) != (n > 2) {
			t.Fatalf("%d has a lock: %v", n, locked(n))
		}
	}
	if p, r, err := s.Admit(context.Background(), id(1), "print", "engine", "web", "up"); err != nil || p != nil || r.Outcome != OutcomeSucceeded {
		t.Fatal("a repeated ID was not seen", err)
	}
	if _, _, err := s.Admit(context.Background(), id(1), "other print", "engine", "web", "up"); !errors.Is(err, ErrRequestReused) {
		t.Fatal(err)
	}
	if r, err := s.Fence(context.Background(), id(1)); err != nil || r.Outcome != OutcomeSucceeded {
		t.Fatal("a retired request was fenced", r, err)
	}
	if locked(1) {
		t.Fatal("looking at a retired request left a lock")
	}
}

// Every retired request is still on record, whatever shares its file, and a
// damaged file is never read as absent.
func TestRetiredRequests(t *testing.T) {
	ctx := context.Background()
	dir := stateDir(t)
	s := requestState(t, dir)
	ids := []string{"ab" + strings.Repeat("0", 30), "ab" + strings.Repeat("1", 30), "cd" + strings.Repeat("0", 30)}
	for _, id := range ids {
		p := admit(t, s, id, "web")
		start(t, p)
		if _, err := p.Finish(OutcomeFailed, "", nil, 1); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range ids {
		if _, err := os.Stat(filepath.Join(dir, recordName(id))); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("not retired", err)
		}
		if r := lookup(t, s, id); r.Outcome != OutcomeFailed {
			t.Fatal(r)
		}
	}
	// The last one started is retired, and its stack is not blocked by it.
	next := admit(t, s, requestB, "web")
	if err := next.Lock(ctx); err != nil {
		t.Fatal(err)
	}
	next.Close()
	if stacklock.ExistsAt(s.dir, s.requestKey(ids[2])) {
		t.Fatal("locking the stack left a lock")
	}
	if err := os.WriteFile(filepath.Join(dir, retiredName(ids[0])), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lookup(ctx, ids[0]); !errors.Is(err, ErrRequestState) {
		t.Fatal(err)
	}
	if p, _, err := s.Admit(ctx, ids[1], "print", "engine", "web", "up"); p != nil || !errors.Is(err, ErrRequestState) {
		t.Fatal("ran beside a damaged file", err)
	}
}

// An old record that is not finished keeps its lock: it says that the request
// is still running.
func TestTrimKeepsTheLockOfALiveRequest(t *testing.T) {
	t.Parallel()
	dir := stateDir(t)
	s := requestState(t, dir)
	live := admit(t, s, requestA, "web")
	start(t, live)
	if err := os.Chtimes(filepath.Join(dir, recordName(requestA)), time.Unix(0, 0), time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	other := admit(t, s, requestB, "other")
	start(t, other)
	if _, err := other.Finish(OutcomeSucceeded, "", nil, 1); err != nil {
		t.Fatal(err)
	}
	if stacklock.ExistsAt(s.dir, s.requestKey(requestB)) {
		t.Fatal("the finished request kept its lock")
	}
	if r := lookup(t, s, requestA); r.Phase != PhaseRunning {
		t.Fatalf("the live request was settled: %+v", r)
	}
}

// An unresolved request is never trimmed, however old.
func TestRequestJournalKeepsUnresolved(t *testing.T) {
	t.Parallel()
	dir := stateDir(t)
	s := requestState(t, dir)
	resources := []RequestResource{{Kind: "container", Name: "web", Verb: "create", State: "unknown"}}
	p := admit(t, s, requestA, "web")
	start(t, p)
	if _, err := p.Finish(OutcomeUnknown, "", resources, 1); err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1, 0)
	if err := os.Chtimes(filepath.Join(dir, recordName(requestA)), old, old); err != nil {
		t.Fatal(err)
	}
	// The stack is blocked, so others are written beside it.
	for n := range keptRequests + 1 {
		r := lookup(t, s, requestA)
		r.ID, r.Outcome = fmt.Sprintf("%032x", n+1), OutcomeSucceeded
		if err := s.writeRequest(r); err != nil {
			t.Fatal(err)
		}
	}
	s.trim("engine", "web")
	if r := lookup(t, s, requestA); len(r.Resources) != 1 {
		t.Fatal("an unresolved request was trimmed")
	}
}
