//go:build integration

package integration

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type cancellationOutput struct {
	mu       sync.Mutex
	buffer   bytes.Buffer
	waiting  chan struct{}
	waitSeen bool
	marker   string // defaults to the readiness wait
}

func (o *cancellationOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, err := o.buffer.Write(p)
	marker := o.marker
	if marker == "" {
		marker = "waiting ("
	}
	if !o.waitSeen && strings.Contains(o.buffer.String(), marker) {
		o.waitSeen = true
		close(o.waiting)
	}
	return n, err
}
func (o *cancellationOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buffer.String()
}

// Exercise the same timeout and signal-driven rollback on Docker and Podman.
// Waiting progress proves StartService succeeded and the container was
// registered for rollback before cancellation is delivered.
func TestDillCancelledUpRollsBack(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	// Pull outside the deadline so the timeout exercises readiness rollback,
	// rather than cancelling an in-flight image pull or container creation.
	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	for _, mode := range []string{"timeout", "SIGTERM"} {
		t.Run(mode, func(t *testing.T) {
			stack := fmt.Sprintf("dill-cancel-%s-%d", env.engine, time.Now().UnixNano())
			cfg := filepath.Join(t.TempDir(), "compose.pkl")
			body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  services {
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      pullPolicy = "missing"
      command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
      healthcheck {
        test = new ShellTest { script = "false" }
        interval = 30.s
        timeout = 1.s
        retries = 10
        startPeriod = 60.s
      }
    }
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, env.engine)
			if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			cleanupStack(t, bin, cfg, stack)
			t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "network", "rm", stack) })
			timeout := "30s"
			if mode == "timeout" {
				timeout = "15s"
			}
			cmd := exec.Command(bin, "-f", cfg, "up", "--timeout", timeout)
			output := &cancellationOutput{waiting: make(chan struct{})}
			cmd.Stdout, cmd.Stderr = output, output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			finished := make(chan struct{})
			go func() { done <- cmd.Wait(); close(finished) }()
			t.Cleanup(func() {
				select {
				case <-finished:
					return
				default:
					_ = cmd.Process.Kill()
					<-finished
				}
			})
			if mode == "SIGTERM" {
				select {
				case <-output.waiting:
				case err := <-done:
					t.Fatalf("up ended before readiness wait: %v\n%s", err, output.String())
				case <-time.After(30 * time.Second):
					t.Fatalf("up never reached readiness wait\n%s", output.String())
				}
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatalf("cancelled deployment succeeded\n%s", output.String())
				}
			case <-time.After(30 * time.Second):
				t.Fatalf("up did not exit after cancellation\n%s", output.String())
			}
			select {
			case <-output.waiting:
			default:
				t.Fatalf("cancelled before readiness wait\n%s", output.String())
			}
			if !strings.Contains(output.String(), "left in place: app") {
				t.Fatalf("the error does not say what was left\n%s", output.String())
			}
			if state := containerState(t, env.engine, stack+"_app"); state != "running" {
				t.Fatalf("the new container is %s\n%s", state, output.String())
			}
		})
	}
}

// commandFixture writes a one-service stack running script.
func commandFixture(t *testing.T, engine, root, bin, name, script, extra string) (cfg, container string) {
	t.Helper()
	stack := fmt.Sprintf("dill-%s-%s-%d", name, engine, time.Now().UnixNano())
	cfg = filepath.Join(t.TempDir(), "compose.pkl")
	body := fmt.Sprintf(`amends %q
config {
  name = %q
  engine = %q
  services {
    ["app"] {
      image = "docker.io/library/busybox:1.36"
      pullPolicy = "missing"
      command = List("sh", "-c", %q)
      %s
    }
  }
}
`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, engine, script, extra)
	if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanupStack(t, bin, cfg, stack)
	return cfg, stack + "_app"
}

// startAndTerminate runs dill, waits until its output contains marker, sends
// SIGTERM and returns the process error.
func startAndTerminate(t *testing.T, bin, marker string, args ...string) (*exec.Cmd, error) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	output := &cancellationOutput{waiting: make(chan struct{}), marker: marker}
	cmd.Stdout, cmd.Stderr = output, output
	// An engine client that outlives Dill must not hang Wait on the pipes.
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-output.waiting:
	case err := <-done:
		t.Fatalf("dill ended before %q: %v\n%s", marker, err, output.String())
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("dill never printed %q\n%s", marker, output.String())
	}
	time.Sleep(time.Second) // what the marker announces has begun by then
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		return cmd, err
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("dill did not exit after SIGTERM\n%s", output.String())
		return nil, nil
	}
}

// The documented outcomes of cancelling exec, logs, stop and restart, on both
// engines: docs/capabilities.md, "Cancellation".
func TestDillCancelledCommands(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	id := func(container string) string {
		return runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", container)
	}
	running := func(container string) bool {
		return runEngine(t, env.engine, "inspect", "--format", "{{.State.Running}}", container) == "true"
	}

	// The process ignores TERM, so a stop takes the whole grace period.
	cfg, container := commandFixture(t, env.engine, root, bin, "cancelcmd",
		"trap '' TERM; echo booted; while true; do sleep 1; done", "stopGracePeriod = 10.s")
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	original := id(container)
	unchanged := func(wantRunning bool) {
		t.Helper()
		if got := id(container); got != original {
			t.Fatalf("container was replaced: %s", got)
		}
		if running(container) != wantRunning {
			t.Fatalf("running = %v, want %v", !wantRunning, wantRunning)
		}
	}

	t.Run("exec SIGTERM", func(t *testing.T) {
		cmd, err := startAndTerminate(t, bin, "started", "-f", cfg, "exec", "app", "sh", "-c", "echo started; exec sleep 300")
		if err == nil || cmd.ProcessState.ExitCode() != 1 {
			t.Fatalf("exec after SIGTERM: %v", err)
		}
		if out, err := exec.Command("pgrep", "-f", "exec -i "+original).CombinedOutput(); err == nil {
			t.Fatalf("engine client left running: %s", out)
		}
		unchanged(true)
		runDill(t, true, bin, "-f", cfg, "exec", "app", "true")
	})

	t.Run("logs SIGTERM", func(t *testing.T) {
		if _, err := startAndTerminate(t, bin, "booted", "-f", cfg, "logs", "--follow", "app"); err == nil {
			t.Fatal("terminated logs succeeded")
		}
		unchanged(true)
	})

	t.Run("restart deadline", func(t *testing.T) {
		// The deadline covers starting. What was stopped is started all the same.
		out, err := exec.Command(bin, "-f", cfg, "restart", "--timeout", "1ns", "app").CombinedOutput()
		if err == nil {
			t.Fatalf("restart past its deadline succeeded\n%s", out)
		}
		unchanged(true)
	})

	t.Run("stop SIGTERM", func(t *testing.T) {
		// The stop that has begun is finished, and it was the only one.
		if _, err := startAndTerminate(t, bin, "stopping", "-f", cfg, "stop"); err != nil {
			t.Fatal(err)
		}
		unchanged(false)
	})
}

// A down that is interrupted finishes the container it is at and leaves the
// next one running. Running it again removes the rest.
func TestDillCancelledDown(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	const script = "trap '' TERM; while true; do sleep 1; done"
	cfg, app := commandFixture(t, env.engine, root, bin, "canceldown", script, fmt.Sprintf(`stopGracePeriod = 5.s
    }
    ["later"] {
      image = "docker.io/library/busybox:1.36"
      command = List("sh", "-c", %q)
      stopGracePeriod = 5.s
      dependsOn { new Dependency { service = "app" } }`, script))
	later := strings.TrimSuffix(app, "app") + "later"
	runDill(t, true, bin, "-f", cfg, "--timeout", testTimeout(), "up")
	cmd, err := startAndTerminate(t, bin, "removing", "-f", cfg, "down")
	if err == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("down after SIGTERM: %v", err)
	}
	if out, err := runEngineRaw(t, env.engine, "inspect", "--type", "container", later); err == nil {
		t.Fatalf("the container it was at is still there: %s", out)
	}
	if state := containerState(t, env.engine, app); state != "running" {
		t.Fatalf("the next container is %s", state)
	}
	runDill(t, true, bin, "-f", cfg, "down")
	if _, err := runEngineRaw(t, env.engine, "inspect", "--type", "container", app); err == nil {
		t.Fatal("down again left the container")
	}
}

// An explicit --engine-socket is the only engine used by lifecycle, logs, exec,
// top and cp, whatever the ambient selectors say, and never falls back to them.
func TestDillEndpointSelection(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	socket := os.Getenv("PODMAN_SOCKET")
	if env.engine == "docker" {
		if socket = os.Getenv("DOCKER_HOST"); socket == "" {
			socket = "unix:///var/run/docker.sock"
		}
	}
	if !strings.HasPrefix(socket, "unix:///") {
		t.Skip("needs the engine's unix socket")
	}
	runEngine(t, env.engine, "pull", "docker.io/library/busybox:1.36")
	cfg, container := commandFixture(t, env.engine, root, bin, "endpoint",
		"trap 'exit 0' TERM; echo booted; while true; do sleep 1; done", "")
	bogus := "unix://" + filepath.Join(t.TempDir(), "missing.sock")
	ambient := func(endpoint string, args ...string) (string, error) {
		cmd := exec.Command(bin, append([]string{"-f", cfg}, args...)...)
		cmd.Env = append(os.Environ(), "DOCKER_HOST="+endpoint, "PODMAN_SOCKET="+endpoint, "CONTAINER_HOST="+endpoint, "DILL_ENGINE_SOCKET="+endpoint)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	file := filepath.Join(t.TempDir(), "in.txt")
	if err := os.WriteFile(file, []byte("copied\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"up"}, {"logs", "app"}, {"exec", "app", "true"}, {"top", "app"}, {"cp", file, "app:/tmp/in.txt"},
		{"restart"}, {"stop"}, {"start"},
	} {
		args = append([]string{args[0], "--engine-socket", socket}, args[1:]...)
		if out, err := ambient(bogus, args...); err != nil {
			t.Fatalf("%v with the selected socket: %v\n%s", args, err, out)
		}
	}
	for _, args := range [][]string{{"logs", "app"}, {"exec", "app", "true"}, {"top", "app"}, {"cp", file, "app:/tmp/other.txt"}, {"restart"}, {"stop"}, {"down"}} {
		args = append([]string{args[0], "--engine-socket", bogus}, args[1:]...)
		if out, err := ambient(socket, args...); err == nil {
			t.Fatalf("%v fell back from a missing socket\n%s", args, out)
		}
	}
	if got := runEngine(t, env.engine, "inspect", "--format", "{{.State.Running}}", container); got != "true" {
		t.Fatalf("a rejected command changed the container: running=%s", got)
	}
}
