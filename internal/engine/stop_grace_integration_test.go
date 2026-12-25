//go:build integration

package engine

// Stop and restart against a real engine. It makes and removes one container, so
// it runs only when asked, on a disposable engine:
//
//	BRINE_TEST_STOP=1 DOCKER_HOST=unix://... go test -tags "$BUILD_TAGS,integration" -run RealStopGrace ./internal/engine

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
)

// A container that needs longer than the engine's 10 seconds, and was given it,
// ends by itself.
func TestRealStopGrace(t *testing.T) {
	if os.Getenv("BRINE_TEST_STOP") == "" {
		t.Skip("set BRINE_TEST_STOP on a disposable engine")
	}
	e, err := NewDockerEngineWithHost(os.Getenv("DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	const ref, name = "docker.io/library/alpine:3.22", "brine-test-stop-grace"
	pull, err := e.cli.ImagePull(t.Context(), ref, image.PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, pull)
	_ = pull.Close()
	grace := 40
	made, err := e.cli.ContainerCreate(t.Context(), &container.Config{Image: ref, StopTimeout: &grace, Cmd: []string{"sh", "-c",
		`trap 'sleep 13; echo saved; exit 0' TERM; while :; do sleep 0.2; done`}}, nil, nil, nil, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = e.cli.ContainerRemove(context.Background(), made.ID, container.RemoveOptions{Force: true})
	})
	if err := e.StartContainer(t.Context(), made.ID); err != nil {
		t.Fatal(err)
	}
	info, err := e.InspectContainer(t.Context(), made.ID)
	if err != nil || info.StopGrace != 40*time.Second {
		t.Fatalf("grace %v, %v", info.StopGrace, err)
	}
	time.Sleep(time.Second)
	if err := e.RestartContainer(t.Context(), made.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if err := e.StopContainer(t.Context(), made.ID); err != nil {
		t.Fatal(err)
	}
	after, err := e.cli.ContainerInspect(t.Context(), made.ID)
	if err != nil || after.State.ExitCode != 0 {
		t.Fatalf("killed before it was done: exit %d, %v", after.State.ExitCode, err)
	}
	logs, err := e.ContainerLogs(t.Context(), made.ID, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	if text, _ := io.ReadAll(logs); string(text) != "saved\nsaved\n" {
		t.Fatalf("one of the two ends was not its own: %q", text)
	}
}
