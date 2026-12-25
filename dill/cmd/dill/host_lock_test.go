//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// markerEngine is an engine that reports state markers and its identity.
type markerEngine struct {
	enginetest.Empty
	markers  []orchestrator.StateMarker
	listErr  error
	daemonID string
}

func (e *markerEngine) StateMarkers(context.Context) ([]orchestrator.StateMarker, error) {
	return e.markers, e.listErr
}
func (e *markerEngine) EnsureStateMarker(context.Context, orchestrator.StateMarker) error {
	return errors.New("the CLI never leaves a marker")
}
func (e *markerEngine) Identity(context.Context) (string, string, uint32, error) {
	return e.daemonID, "", 0, nil
}

// agentFolder is a state folder as the host package leaves it, and its marker.
func agentFolder(t *testing.T) (string, orchestrator.StateMarker) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := coordination.Open(openContext(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	return dir, orchestrator.NewStateMarker(dir, os.Geteuid(), state.MarkerToken())
}

func captureHostLockOutput(t *testing.T) *syncBuffer {
	t.Helper()
	out := &syncBuffer{}
	previous := hostLockOutput
	hostLockOutput = out
	t.Cleanup(func() { hostLockOutput = previous })
	return out
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func openContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

const testRequest = "0123456789abcdef0123456789abcdef"

// admitApply records a host Apply of stack app as the host package does.
func admitApply(t *testing.T, dir string) (*coordination.State, *coordination.PendingRequest) {
	t.Helper()
	state, err := coordination.Open(openContext(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { state.Close() })
	pending, _, err := state.Admit(context.Background(), testRequest, "print", "docker:D1", "app", "up")
	if err != nil || pending == nil {
		t.Fatal(pending, err)
	}
	return state, pending
}

func TestHostLockWithoutMarkerChangesNothing(t *testing.T) {
	ctx := context.Background()
	release, err := lockHostStack(ctx, commandOptions{}, &markerEngine{daemonID: "D1"}, "docker", "app")
	if err != nil {
		t.Fatal(err)
	}
	release()
	// An engine adapter without markers, such as a test double, is the same.
	release, err = lockHostStack(ctx, commandOptions{}, struct{ orchestrator.Engine }{}, "docker", "app")
	if err != nil {
		t.Fatal(err)
	}
	release()
	// A failed look is not taken as "no marker".
	if _, err := lockHostStack(ctx, commandOptions{}, &markerEngine{listErr: errors.New("down")}, "docker", "app"); err == nil {
		t.Fatal("went ahead without knowing whether a marker exists")
	}
}

func TestHostLockSharesTheApplyLock(t *testing.T) {
	ctx := context.Background()
	out := captureHostLockOutput(t)
	dir, marker := agentFolder(t)
	engine := &markerEngine{markers: []orchestrator.StateMarker{marker}, daemonID: "D1"}
	release, err := lockHostStack(ctx, commandOptions{Timeout: time.Second}, engine, "docker", "app")
	if err != nil {
		t.Fatal(err)
	}
	_, pending := admitApply(t, dir)
	if err := pending.Lock(ctx); !errors.Is(err, coordination.ErrStackBusy) {
		t.Fatal("a host Apply took the stack while the CLI held it:", err)
	}
	release()
	if err := pending.Lock(ctx); err != nil {
		t.Fatal(err)
	}
	pending.Close()
	// Another stack, and the same stack on another engine, never wait.
	for _, other := range []struct{ daemon, stack string }{{"D1", "other"}, {"D2", "app"}} {
		engine.daemonID = other.daemon
		release, err := lockHostStack(ctx, commandOptions{Timeout: time.Second}, engine, "docker", other.stack)
		if err != nil {
			t.Fatal(other, err)
		}
		release()
	}
	if out.String() != "" {
		t.Fatal(out.String())
	}
	// Dry runs and operation mode take no lock.
	if release, err := lockHostStack(ctx, commandOptions{DryRun: true}, &markerEngine{listErr: errors.New("not asked")}, "docker", "app"); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
}

func TestHostLockWaitsForApply(t *testing.T) {
	ctx := context.Background()
	out := captureHostLockOutput(t)
	dir, marker := agentFolder(t)
	_, pending := admitApply(t, dir)
	if err := pending.Lock(ctx); err != nil {
		t.Fatal(err)
	}
	engine := &markerEngine{markers: []orchestrator.StateMarker{marker}, daemonID: "D1"}
	done := make(chan error, 1)
	go func() {
		release, err := lockHostStack(ctx, commandOptions{Timeout: 10 * time.Second}, engine, "docker", "app")
		if err == nil {
			release()
		}
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(out.String(), "Waiting for another deploy of stack app") {
		if time.Now().After(deadline) {
			t.Fatal("no waiting note:", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatal("went ahead during an Apply:", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := pending.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := pending.Finish(coordination.OutcomeSucceeded, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	pending.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// It gives up at the command's timeout.
	state, err := coordination.Open(openContext(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	second, _, err := state.Admit(ctx, "fedcba9876543210fedcba9876543210", "print", "docker:D1", "app", "up")
	if err != nil || second == nil {
		t.Fatal(second, err)
	}
	if err := second.Lock(ctx); err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if _, err := lockHostStack(ctx, commandOptions{Timeout: 100 * time.Millisecond}, engine, "docker", "app"); err == nil || !strings.Contains(err.Error(), "gave up after 100ms") {
		t.Fatal(err)
	}
}

func TestHostLockWarnsAboutAnUnknownOutcome(t *testing.T) {
	ctx := context.Background()
	out := captureHostLockOutput(t)
	dir, marker := agentFolder(t)
	_, pending := admitApply(t, dir)
	if err := pending.Lock(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pending.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := pending.Finish(coordination.OutcomeUnknown, "", nil, 0); err != nil {
		t.Fatal(err)
	}
	pending.Close()
	engine := &markerEngine{markers: []orchestrator.StateMarker{marker}, daemonID: "D1"}
	release, err := lockHostStack(ctx, commandOptions{Timeout: time.Second}, engine, "docker", "app")
	if err != nil {
		t.Fatal("refused a stack Brine is blocked on:", err)
	}
	release()
	if !strings.Contains(out.String(), "request "+testRequest+") ended with an unknown outcome") {
		t.Fatal(out.String())
	}
}

func TestHostLockRefusals(t *testing.T) {
	ctx := context.Background()
	dir, marker := agentFolder(t)
	other, otherMarker := agentFolder(t)
	elsewhere := marker
	elsewhere.Token = otherMarker.Token // the same path on another machine
	missing := orchestrator.NewStateMarker(filepath.Join(dir, "gone"), 990, "token")
	empty := t.TempDir()
	if err := os.Chmod(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		markers []orchestrator.StateMarker
		want    []string
	}{
		"several folders":    {[]orchestrator.StateMarker{marker, otherMarker}, []string{"several folders", marker.Name, other, "docker volume rm"}},
		"missing folder":     {[]orchestrator.StateMarker{missing}, []string{"does not exist here", "uid 990", "docker volume rm " + missing.Name}},
		"another folder":     {[]orchestrator.StateMarker{elsewhere}, []string{"not the one the marker names"}},
		"folder not a state": {[]orchestrator.StateMarker{orchestrator.NewStateMarker(empty, os.Geteuid(), "token")}, []string{"cannot be opened"}},
	} {
		t.Run(name, func(t *testing.T) {
			engine := &markerEngine{markers: tc.markers, daemonID: "D1"}
			_, err := lockHostStack(ctx, commandOptions{Timeout: time.Second}, engine, "docker", "app")
			if err == nil {
				t.Fatal("went ahead")
			}
			for _, want := range append(tc.want, "refusing to change stack app") {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("%q lacks %q", err, want)
				}
			}
		})
	}
	// Opening an empty folder created nothing in it.
	if entries, err := os.ReadDir(empty); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

// markedFake is the test engine with a state marker and a record of changes.
type markedFake struct {
	*fakeEngine
	marker  orchestrator.StateMarker
	changes []string
}

func (e *markedFake) StateMarkers(context.Context) ([]orchestrator.StateMarker, error) {
	return []orchestrator.StateMarker{e.marker}, nil
}
func (e *markedFake) EnsureStateMarker(context.Context, orchestrator.StateMarker) error { return nil }
func (e *markedFake) Identity(context.Context) (string, string, uint32, error) {
	return "D1", "", 0, nil
}
func (e *markedFake) change(what string) { e.changes = append(e.changes, what) }
func (e *markedFake) PullImage(ctx context.Context, image string, w io.Writer) error {
	e.change("pull " + image)
	return nil
}
func (e *markedFake) StartService(ctx context.Context, name string, svc *config.Service, stack string) (string, error) {
	e.change("create " + name)
	return e.fakeEngine.StartService(ctx, name, svc, stack)
}
func (e *markedFake) ProbeService(context.Context, string, *config.Service, string) error {
	e.change("probe")
	return nil
}
func (e *markedFake) RemoveProbes(context.Context, string) error {
	e.change("remove probes")
	return nil
}
func (e *markedFake) StopService(context.Context, string) error { e.change("stop"); return nil }
func (e *markedFake) StartExisting(context.Context, string) error {
	e.change("start")
	return nil
}
func (e *markedFake) RemoveService(ctx context.Context, name string) error {
	e.change("remove " + name)
	return e.fakeEngine.RemoveService(ctx, name)
}
func (e *markedFake) EnsureNetwork(context.Context, string) error { e.change("network"); return nil }
func (e *markedFake) EnsureVolume(context.Context, string, string) error {
	e.change("volume")
	return nil
}
func (e *markedFake) RemoveImage(context.Context, string, bool) error {
	e.change("remove image")
	return nil
}
func (e *markedFake) RemoveVolume(context.Context, string, string, bool) error {
	e.change("remove volume")
	return nil
}

// TestCommandsRefuseBeforeChanging runs every command that changes a stack
// against an engine whose marker names a folder this user cannot use.
func TestCommandsRefuseBeforeChanging(t *testing.T) {
	cfg := testConfig()
	cfg.Jobs = map[string]*config.Job{"seed": {Image: "busybox", Command: []string{"true"}, Trigger: "manual"}}
	for _, args := range [][]string{
		{"up"}, {"up", "web"}, {"down"}, {"down", "web"}, {"teardown"}, {"stop"}, {"stop", "web"},
		{"start"}, {"restart"}, {"rm"}, {"job", "seed"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			engine := newFakeEngine()
			engine.statuses["app_web"] = &orchestrator.ContainerStatus{State: "exited"}
			marked := &markedFake{fakeEngine: engine, marker: orchestrator.NewStateMarker("/nonexistent/dill-state", 990, "token")}
			withTestRuntime(t, marked, cfg, func() {
				_, _, err := captureCommand(t, "", func() error {
					return run(append([]string{"--yes", "--quiet", "--timeout", "1s"}, args...))
				})
				if err == nil || !strings.Contains(err.Error(), "refusing to change stack app") {
					t.Fatal(err)
				}
			})
			if len(marked.changes) != 0 {
				t.Fatal("changed the engine before refusing:", marked.changes)
			}
		})
	}
	// With a folder this user can open, the command goes ahead under the lock.
	_, marker := agentFolder(t)
	engine := newFakeEngine()
	engine.statuses["app_web"] = &orchestrator.ContainerStatus{State: "running"}
	marked := &markedFake{fakeEngine: engine, marker: marker}
	withTestRuntime(t, marked, cfg, func() {
		if _, _, err := captureCommand(t, "", func() error { return run([]string{"--yes", "--quiet", "stop"}) }); err != nil {
			t.Fatal(err)
		}
	})
	if len(marked.changes) == 0 {
		t.Fatal("stop changed nothing")
	}
}

// A stack whose interrupted update also replaced bound files is not recovered
// here: the previous containers would start on the new files.
func TestRecoverLeavesKeptFilesToTheHost(t *testing.T) {
	dir, marker := agentFolder(t)
	sum := sha256.Sum256([]byte("app"))
	kept := filepath.Join(dir, "bindkept", hex.EncodeToString(sum[:16]))
	if err := os.MkdirAll(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kept, "record.json"), []byte(`{"version":1,"stack":"app"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	marked := &markedFake{fakeEngine: newFakeEngine(), marker: marker}
	withTestRuntime(t, marked, testConfig(), func() {
		_, _, err := captureCommand(t, "", func() error { return run([]string{"--yes", "--quiet", "recover", "--previous"}) })
		if err == nil || !strings.Contains(err.Error(), "bound files") {
			t.Fatal(err)
		}
	})
	if len(marked.changes) != 0 {
		t.Fatal("changed the engine:", marked.changes)
	}
}
