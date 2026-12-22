//go:build integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// forgetMarker removes, when the test ends, the state marker host.Open left
// for the folder state. A marker that names a deleted folder makes every later
// dill command on the engine refuse.
func forgetMarker(t *testing.T, engine, state string) {
	t.Helper()
	name := orchestrator.NewStateMarker(state, 0, "").Name
	t.Cleanup(func() {
		if out, err := runEngineRaw(t, engine, "volume", "rm", name); err != nil && !strings.Contains(strings.ToLower(out), "no such volume") {
			t.Errorf("remove state marker %s: %v\n%s", name, err, out)
		}
	})
}

func stateMarkers(t *testing.T, engine string) []string {
	t.Helper()
	out := runEngine(t, engine, "volume", "ls", "-q", "--filter", "label="+orchestrator.StateMarkerLabel)
	return strings.Fields(out)
}

// syncOutput collects a command's output while it runs.
type syncOutput struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *syncOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}
func (o *syncOutput) String() string { o.mu.Lock(); defer o.mu.Unlock(); return o.buf.String() }

// The dill CLI shares a stack's lock with host.Apply once host.Open has left
// its state marker on the engine, and behaves as before without one.
func TestCLISharesHostLock(t *testing.T) {
	env := integrationEnv(t)
	if markers := stateMarkers(t, env.engine); len(markers) != 0 {
		t.Skipf("the engine already has state markers %v; run on an engine of its own", markers)
	}
	f := newApplyFixture(t)
	const value = "lock-value"
	f.recipe(map[string]string{"web": sleeper("")})
	cli := func(stack, entry string, args ...string) *exec.Cmd {
		cmd := exec.Command(f.bin, append([]string{"--engine", f.env, "-f", filepath.Join(f.root, entry), "-p", stack, "--timeout", "2m"}, args...)...)
		cmd.Env = append(os.Environ(), "VALUE="+value)
		return cmd
	}

	// Without a marker the CLI takes no lock and says nothing about one.
	if err := runEngineCleanup(t, f.env, orchestrator.NewStateMarker(f.options.StateDir, 0, "").Name); err != nil {
		t.Fatal(err)
	}
	if markers := stateMarkers(t, f.env); len(markers) != 0 {
		t.Fatal("marker left after removal:", markers)
	}
	out, err := cli(f.stack, "main.pkl", "up").CombinedOutput()
	if err != nil || strings.Contains(string(out), "Waiting for another deploy") || strings.Contains(string(out), "refusing") {
		t.Fatalf("up without a marker: %v\n%s", err, out)
	}

	// Opening the host leaves the marker again, naming its folder.
	reopened, err := host.Open(f.ctx, f.options)
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	reopened.Close()
	markers := stateMarkers(t, f.env)
	if len(markers) != 1 || runEngine(t, f.env, "volume", "inspect", "--format", `{{index .Labels "dill.state-dir"}}`, markers[0]) != f.options.StateDir {
		t.Fatal(markers)
	}
	if out, err := cli(f.stack, "main.pkl", "up").CombinedOutput(); err != nil || strings.Contains(string(out), "Waiting") {
		t.Fatalf("up with a marker and no Apply: %v\n%s", err, out)
	}

	// While Apply holds the stack, up waits for it, and goes ahead after.
	r := f.request()
	r.Recipe.Variables = map[string]string{"VALUE": value}
	f.recipe(map[string]string{"web": sleeper(`labels { ["round"] = "two" }`)})
	reviewed := f.plan(r)
	locked, release := make(chan struct{}), make(chan struct{})
	host.InjectApplyHook(func(point string) {
		if point == "locked" {
			close(locked)
			<-release
		}
	})
	defer host.InjectApplyHook(nil)
	type applied struct {
		res host.Result
		err error
		at  time.Time
	}
	done := make(chan applied, 1)
	go func() {
		res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: reviewed.Digest}, nil)
		done <- applied{res, err, time.Now()}
	}()
	select {
	case <-locked:
	case <-time.After(time.Minute):
		t.Fatal("Apply never took the lock")
	}
	host.InjectApplyHook(nil)
	var output syncOutput
	waiting := cli(f.stack, "main.pkl", "up")
	waiting.Stdout, waiting.Stderr = &output, &output
	if err := waiting.Start(); err != nil {
		close(release)
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- waiting.Wait() }()
	deadline := time.Now().Add(time.Minute)
	for !strings.Contains(output.String(), "Waiting for another deploy of stack "+f.stack) {
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("up did not say it waits:\n", output.String())
		}
		select {
		case err := <-exited:
			close(release)
			t.Fatalf("up ran during an Apply: %v\n%s", err, output.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
	select {
	case err := <-exited:
		close(release)
		t.Fatalf("up ran during an Apply: %v\n%s", err, output.String())
	case <-time.After(2 * time.Second):
	}
	close(release)
	result := <-done
	if result.err != nil || result.res.Outcome != host.OutcomeSucceeded {
		t.Fatal(result.err, failureDetail(result.err), result.res)
	}
	if err := <-exited; err != nil {
		t.Fatalf("up after the Apply: %v\n%s", err, output.String())
	}
	t.Logf("CLI output while an Apply held the stack:\n%s", output.String())

	// While the CLI deploys a stack, Apply declines it as busy.
	slow := f.stack + "-slow"
	cleanupStack(t, f.bin, "", slow)
	body := `image = "` + applyImage + `"; pullPolicy = "missing"; command = List("sh", "-c", "sleep 8; touch /tmp/ready; trap 'exit 0' TERM; while true; do sleep 1; done"); healthcheck { test = new ShellTest { script = "test -f /tmp/ready" }; interval = 1.s; timeout = 1.s; retries = 60 }`
	text := "amends \"dill.pkl\"\nconfig { engine = \"" + f.env + "\"; services {\n[\"app\"] { " + body + " }\n} }\n"
	if err := os.WriteFile(filepath.Join(f.root, "slow.pkl"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	slowRequest := host.Request{Action: host.Up, Stack: slow, Recipe: &host.Recipe{Root: f.root, Entrypoint: "slow.pkl"}, Timeout: time.Minute}
	slowPlan := f.plan(slowRequest)
	deploying := cli(slow, "slow.pkl", "up")
	var deployOut syncOutput
	deploying.Stdout, deploying.Stderr = &deployOut, &deployOut
	if err := deploying.Start(); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(time.Minute)
	for stackContainerNames(t, f.env, slow) == "" {
		if time.Now().After(deadline) {
			deploying.Process.Kill()
			t.Fatal("the CLI deploy never created its container:\n", deployOut.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: slowRequest, Digest: slowPlan.Digest}, nil)
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != host.ReasonStackBusy || res.Outcome != host.OutcomeDeclined {
		deploying.Process.Kill()
		t.Fatal("Apply during a CLI deploy:", err, failureDetail(err), res)
	}
	if err := deploying.Wait(); err != nil {
		t.Fatalf("CLI deploy: %v\n%s", err, deployOut.String())
	}

	// A second folder's marker makes the CLI refuse, and say why.
	second := f.options
	second.StateDir = t.TempDir()
	if err := os.Chmod(second.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	other, err := host.Open(f.ctx, second)
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	forgetMarker(t, f.env, second.StateDir)
	other.Close()
	out, err = cli(f.stack, "main.pkl", "stop").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "refusing to change stack "+f.stack) || !strings.Contains(string(out), "several folders") {
		t.Fatalf("stop with two markers: %v\n%s", err, out)
	}
	t.Logf("refusal: %s", strings.TrimSpace(string(out)))
	if state := containerState(t, f.env, f.stack+"_web"); state != "running" {
		t.Fatal("a refused stop changed the container:", state)
	}
	if err := runEngineCleanup(t, f.env, orchestrator.NewStateMarker(second.StateDir, 0, "").Name); err != nil {
		t.Fatal(err)
	}
}

func runEngineCleanup(t *testing.T, engine, volume string) error {
	t.Helper()
	if out, err := runEngineRaw(t, engine, "volume", "rm", volume); err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

// TestHostLockAgentChild stands in for a host agent in a separate process or
// container. It opens the host at DILL_LOCK_STATE and applies main.pkl of
// DILL_LOCK_ROOT to the stack DILL_LOCK_STACK. It holds the stack's lock until
// the file DILL_LOCK_RELEASE exists, printing "locked" once it holds it. It
// was used to check, on a real engine, a dill CLI on the host and one inside
// the agent's container, with the state folder mounted at the same path.
func TestHostLockAgentChild(t *testing.T) {
	state := os.Getenv("DILL_LOCK_STATE")
	if state == "" {
		t.Skip("runs only as a stand-in host agent")
	}
	engine := os.Getenv("DILL_TEST_ENGINE")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	h, err := host.Open(ctx, host.Options{Engine: host.EngineKind(engine), Socket: hostSocket(engine), StateDir: state,
		SecretsDir: "/run/dill/secrets", PklPath: os.Getenv("DILL_PKL_PATH"), PklCacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	defer h.Close()
	r := host.Request{Action: host.Up, Stack: os.Getenv("DILL_LOCK_STACK"), Recipe: &host.Recipe{Root: os.Getenv("DILL_LOCK_ROOT"), Entrypoint: "main.pkl"}, Timeout: time.Minute}
	p, err := h.Plan(ctx, r)
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	release := os.Getenv("DILL_LOCK_RELEASE")
	host.InjectApplyHook(func(point string) {
		if point != "locked" {
			return
		}
		fmt.Println("locked")
		for {
			if _, err := os.Stat(release); err == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	res, err := h.Apply(ctx, host.ApplyRequest{RequestID: fmt.Sprintf("%032x", time.Now().UnixNano()), Request: r, Digest: p.Digest}, nil)
	fmt.Println("outcome:", res.Outcome, failureDetail(err))
}
