//go:build integration

package engine

// Timed logs against a real engine. It makes and removes one container, so it
// runs only when asked, on a disposable engine:
//
//	BRINE_TEST_LOGS=1 DOCKER_HOST=unix://... go test -tags "$BUILD_TAGS,integration" -run RealTimedLogs ./internal/engine

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
)

func TestRealTimedLogs(t *testing.T) {
	if os.Getenv("BRINE_TEST_LOGS") == "" {
		t.Skip("set BRINE_TEST_LOGS on a disposable engine")
	}
	e, err := NewDockerEngineWithHost(os.Getenv("DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	const ref, name = "docker.io/library/alpine:3.22", "brine-test-timed-logs"
	pull, err := e.cli.ImagePull(t.Context(), ref, image.PullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, pull)
	_ = pull.Close()
	made, err := e.cli.ContainerCreate(t.Context(), &container.Config{Image: ref, Cmd: []string{"sh", "-c",
		`echo one; echo two >&2; head -c 40000 /dev/zero | tr '\0' x; echo; sleep 2; echo three; sleep 300`}}, nil, nil, nil, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = e.cli.ContainerRemove(context.Background(), made.ID, container.RemoveOptions{Force: true})
	})
	if err := e.cli.ContainerStart(t.Context(), made.ID, container.StartOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(4 * time.Second)
	read := func(o LogOptions) []string {
		t.Helper()
		rc, err := e.ReadTimedLogs(t.Context(), made.ID, o)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		text, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
	}
	stamp := func(line string) time.Time {
		t.Helper()
		first, _, _ := strings.Cut(line, " ")
		at, err := time.Parse(time.RFC3339Nano, first)
		if err != nil {
			t.Fatalf("no time: %.80q", line)
		}
		return at
	}
	all := read(LogOptions{})
	if len(all) != 4 || !strings.HasSuffix(all[3], " three") {
		t.Fatalf("lines: %d %.200q", len(all), all)
	}
	for _, line := range all {
		stamp(line)
	}
	// Since the last line but one's time gives what followed it.
	last := stamp(all[3])
	if got := read(LogOptions{Since: last.Add(-time.Second), Tail: 100}); len(got) != 1 || !strings.HasSuffix(got[0], " three") {
		t.Fatalf("since: %.200q", got)
	}
	if got := read(LogOptions{Since: stamp(all[0]).Add(-time.Second), Until: last.Add(-time.Second)}); len(got) != 3 {
		t.Fatalf("until: %d", len(got))
	}
	if got := read(LogOptions{Tail: 1}); len(got) != 1 {
		t.Fatalf("tail: %d", len(got))
	}
}
