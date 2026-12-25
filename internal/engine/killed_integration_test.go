//go:build integration

package engine

// What real engines say of containers that ended in each way, and what Brine
// makes of it. It makes and removes its own containers on a disposable engine:
//
//	BRINE_TEST_KILLED=docker DOCKER_HOST=unix://... go test -tags "$BUILD_TAGS,integration" -run RealKilled -v ./internal/engine
//
// BRINE_TEST_KILLED_KILL is the command that kills a process of the engine's
// machine from outside the engine, given its ID; "kill -9" by default.
// BRINE_TEST_KILLED_RESTART restarts the engine. Without it that part is left out.

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
)

func TestRealKilled(t *testing.T) {
	kind := os.Getenv("BRINE_TEST_KILLED")
	if kind == "" {
		t.Skip("set BRINE_TEST_KILLED to docker or podman, on a disposable engine")
	}
	open := func() *DockerEngine {
		e, err := NewDockerEngineWithHost(os.Getenv("DOCKER_HOST"))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	const ref, prefix = "docker.io/library/busybox:1.36", "brine-killed-"
	if pull, err := e.cli.ImagePull(t.Context(), ref, image.PullOptions{}); err == nil {
		_, _ = io.Copy(io.Discard, pull)
		_ = pull.Close()
	}
	policies := []container.RestartPolicyMode{"no", "on-failure", "unless-stopped", "always"}
	// each does one thing for the four policies at the same time.
	each := func(do func(policy container.RestartPolicyMode)) {
		var all sync.WaitGroup
		for _, policy := range policies {
			all.Go(func() { do(policy) })
		}
		all.Wait()
		if t.Failed() {
			t.FailNow()
		}
	}
	ids := map[string]string{}
	var mu sync.Mutex
	run := func(name string, policy container.RestartPolicyMode, script string, memory int64) {
		made, err := e.cli.ContainerCreate(t.Context(), &container.Config{Image: ref, Cmd: []string{"sh", "-c", script}},
			&container.HostConfig{RestartPolicy: container.RestartPolicy{Name: policy}, Resources: container.Resources{Memory: memory, MemorySwap: memory}}, nil, nil, prefix+name)
		if err != nil {
			t.Error(name, err)
			return
		}
		t.Cleanup(func() {
			_ = e.cli.ContainerRemove(context.Background(), made.ID, container.RemoveOptions{Force: true})
		})
		if err := e.cli.ContainerStart(t.Context(), made.ID, container.StartOptions{}); err != nil {
			t.Error(name, err)
		}
		mu.Lock()
		defer mu.Unlock()
		ids[name] = made.ID
	}
	outside := func(id string) error {
		c, err := e.cli.ContainerInspect(t.Context(), id)
		if err != nil {
			return err
		}
		out, err := exec.Command("sh", "-c", cmp.Or(os.Getenv("BRINE_TEST_KILLED_KILL"), "kill -9")+fmt.Sprintf(" %d", c.State.Pid)).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	second := 1
	stop := func(id string) error {
		return e.cli.ContainerStop(t.Context(), id, container.StopOptions{Timeout: &second})
	}
	const obeys, ignores = "trap 'exit 0' TERM; while :; do sleep 0.2; done", "trap '' TERM HUP; while :; do sleep 0.2; done"
	cases := []struct {
		name, script string
		memory       int64
		act          func(id string) error
		// crash is an end that must never read as a stop.
		crash bool
	}{
		{name: "stop-obeyed", script: obeys, act: stop},
		{name: "stop-killed", script: ignores, act: stop},
		{name: "kill", script: ignores, act: func(id string) error { return e.cli.ContainerKill(t.Context(), id, "KILL") }},
		// Podman starts a loop again without a pause, so these are slow ones.
		{name: "exits-1", script: "sleep 4; exit 1", crash: true},
		{name: "exits-137", script: "sleep 4; exit 137", crash: true},
		// /dev/shm is 64 MB, which is all it can take where no limit holds.
		{name: "memory", script: "sleep 4; exec dd if=/dev/zero of=/dev/shm/fill bs=1M", memory: 16 << 20, crash: true},
		{name: "outside", script: ignores, act: outside, crash: true},
		// The case Brine cannot see: a signal sent through the engine, which
		// the program survived, and later a kill from outside.
		{name: "reload-outside", script: ignores, act: func(id string) error {
			if err := e.cli.ContainerKill(t.Context(), id, "HUP"); err != nil {
				return err
			}
			time.Sleep(time.Second)
			return outside(id)
		}},
	}
	for _, c := range cases {
		each(func(policy container.RestartPolicyMode) { run(c.name+"."+string(policy), policy, c.script, c.memory) })
	}
	each(func(policy container.RestartPolicyMode) { run("runs."+string(policy), policy, ignores, 0) })
	for _, c := range cases {
		if c.act == nil {
			continue
		}
		each(func(policy container.RestartPolicyMode) {
			name := c.name + "." + string(policy)
			if err := c.act(ids[name]); err != nil {
				t.Error(name, err)
			}
		})
	}
	time.Sleep(6 * time.Second)

	look := func(what string, e *DockerEngine) map[string]ContainerInfo {
		t.Helper()
		list, err := e.ListContainers(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(list, func(a, b ContainerInfo) int { return strings.Compare(a.Name, b.Name) })
		seen := map[string]ContainerInfo{}
		t.Log("== " + what)
		for _, c := range list {
			name, ours := strings.CutPrefix(c.Name, prefix)
			if !ours {
				continue
			}
			seen[name] = c
			raw, err := e.cli.ContainerInspect(t.Context(), c.ID)
			if err != nil {
				t.Fatal(err)
			}
			byUser := "-"
			if response, err := e.podmanGet(t.Context(), "containers/"+c.ID+"/json"); err == nil {
				body, _ := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if response.StatusCode == 200 {
					byUser = fmt.Sprint(strings.Contains(strings.ReplaceAll(string(body), " ", ""), `"StoppedByUser":true`))
				}
			}
			t.Logf("%-28s | %-10s | %-34s | oom=%-5v error=%q by user=%-5s | killed=%q", name, c.State, c.Status, raw.State.OOMKilled, raw.State.Error, byUser, c.Killed)
		}
		return seen
	}
	judge := func(seen map[string]ContainerInfo, mayForget bool) {
		t.Helper()
		for _, c := range cases {
			for _, policy := range policies {
				name := c.name + "." + string(policy)
				got := seen[name]
				code, _ := ExitCode(got.Status)
				switch {
				case c.crash && got.Killed == KilledByStop:
					t.Errorf("%s: a crash reads as a stop", name)
				case c.name == "stop-killed" || c.name == "kill":
					want := KilledByStop
					if kind == "docker" && (policy == "no" || policy == "on-failure") {
						want = ""
					}
					if got.State == "exited" && code == 137 && got.Killed != want && !(mayForget && got.Killed == "") {
						t.Errorf("%s: %q, want %q", name, got.Killed, want)
					}
				}
			}
		}
	}
	judge(look("after each end", e), false)

	restart := os.Getenv("BRINE_TEST_KILLED_RESTART")
	if restart == "" {
		return
	}
	// What loops says nothing more, and is a load on the machine.
	for _, c := range cases {
		if c.crash && c.act == nil {
			for _, policy := range policies[1:] {
				if err := e.cli.ContainerRemove(t.Context(), ids[c.name+"."+string(policy)], container.RemoveOptions{Force: true}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if out, err := exec.Command("sh", "-c", restart).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	time.Sleep(8 * time.Second)
	// Podman 5 forgets with the machine's start who stopped what.
	judge(look("after the engine's restart, read before", e), false)
	fresh := look("after the engine's restart, read anew", open())
	judge(fresh, kind == "podman")
	for _, policy := range policies {
		if c := fresh["runs."+string(policy)]; c.Killed == KilledByStop {
			t.Errorf("%s ran before the restart, and reads as stopped: %s", c.Name, c.Status)
		}
	}
}
