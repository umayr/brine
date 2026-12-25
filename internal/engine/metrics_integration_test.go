//go:build integration

package engine

// Container readings of a real engine. It makes and removes containers of its
// own, so it runs only when asked, on a disposable engine:
//
//	BRINE_TEST_METRICS=1 DOCKER_HOST=unix://... go test -tags "$BUILD_TAGS,integration" -run RealContainerMetrics ./internal/engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
)

func TestRealContainerMetrics(t *testing.T) {
	if os.Getenv("BRINE_TEST_METRICS") == "" {
		t.Skip("set BRINE_TEST_METRICS on a disposable engine")
	}
	e, err := NewDockerEngineWithHost(os.Getenv("DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	const ref, limit = "docker.io/library/alpine:3.22", 64 << 20
	pull, err := e.cli.ImagePull(t.Context(), ref, image.PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, pull)
	_ = pull.Close()
	run := func(name, script string) string {
		t.Helper()
		made, err := e.cli.ContainerCreate(t.Context(), &container.Config{Image: ref, Cmd: []string{"sh", "-c", script}},
			&container.HostConfig{Resources: container.Resources{Memory: limit}}, nil, nil, "brine-test-metrics-"+name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = e.cli.ContainerRemove(context.Background(), made.ID, container.RemoveOptions{Force: true})
		})
		if err := e.cli.ContainerStart(t.Context(), made.ID, container.StartOptions{}); err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	// A core in use for some seconds, and then memory held by an idle process.
	busy := run("busy", "while :; do :; done")
	idle := run("idle", "held=$(head -c 20000000 /dev/zero | tr '\\0' a); while :; do sleep 300; done")
	time.Sleep(3 * time.Second)
	for name, want := range map[string]struct {
		id             string
		cpuMin, cpuMax float64
		memoryMin      uint64
	}{
		"busy": {busy, 50, 130, 1},
		"idle": {idle, 0, 5, 20_000_000},
	} {
		m, err := e.ReadContainerMetrics(t.Context(), want.id)
		if err != nil || m.CPUPercent == nil || m.MemoryUsage == nil || m.MemoryLimit == nil {
			t.Fatalf("%s: %+v %v", name, m, err)
		}
		t.Logf("%s: CPU %.1f%%, memory %d of %d", name, *m.CPUPercent, *m.MemoryUsage, *m.MemoryLimit)
		if *m.CPUPercent < want.cpuMin || *m.CPUPercent > want.cpuMax || *m.MemoryUsage < want.memoryMin || *m.MemoryUsage > limit || *m.MemoryLimit != limit {
			t.Errorf("%s: CPU %.1f%%, memory %d of %d", name, *m.CPUPercent, *m.MemoryUsage, *m.MemoryLimit)
		}
	}

	// What a stack's page asks at most, as it asks: 32 readings, eight at once.
	ids, began := make(chan string, 32), time.Now()
	for range 32 {
		ids <- busy
	}
	close(ids)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range ids {
				if m, err := e.ReadContainerMetrics(t.Context(), id); err != nil || m.CPUPercent == nil {
					t.Errorf("one of many: %+v %v", m, err)
				}
			}
		}()
	}
	wg.Wait()
	fmt.Printf("32 readings took %s\n", time.Since(began).Round(time.Millisecond))
}
