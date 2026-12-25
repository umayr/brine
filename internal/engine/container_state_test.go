package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/client"
)

// A crash loop is "running" for a moment after each restart: the list and the
// inspect both say restarting, so the word does not change between reads.
func TestCrashLoopIsNeverRunning(t *testing.T) {
	started := time.Now().Add(-3 * time.Second).UTC().Format(time.RFC3339Nano)
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	containers := map[string]struct {
		status, started string
		restarts        int
	}{
		"loop":      {"Up 3 seconds", started, 4},
		"fresh":     {"Up 3 seconds", started, 0},
		"recovered": {"Up About an hour", old, 4},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1.41/containers/json" {
			var rows []string
			for id, c := range containers {
				rows = append(rows, fmt.Sprintf(`{"Id":%q,"Names":["/%s"],"State":"running","Status":%q}`, id, id, c.status))
			}
			fmt.Fprintf(w, "[%s]", strings.Join(rows, ","))
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1.41/containers/"), "/json")
		c, ok := containers[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"Id":%q,"Name":"/%s","RestartCount":%d,"State":{"Status":"running","StartedAt":%q},"Config":{},"NetworkSettings":{}}`, id, id, c.restarts, c.started)
	}))
	t.Cleanup(server.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithVersion("1.41"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	eng := &DockerEngine{cli: cli}
	want := map[string]string{"loop": "restarting", "fresh": "running", "recovered": "running"}
	list, err := eng.ListContainers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list {
		if c.State != want[c.ID] {
			t.Errorf("list %s: state %q, want %q", c.ID, c.State, want[c.ID])
		}
		info, err := eng.InspectContainer(context.Background(), c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if info.State != want[c.ID] {
			t.Errorf("inspect %s: state %q, want %q", c.ID, info.State, want[c.ID])
		}
	}
}

// Podman says stopped from the end of a process until it has cleaned up.
func TestPodmansStoppedIsExitedOrRestarting(t *testing.T) {
	two, none := uint64(2), uint64(0)
	for _, c := range []struct {
		status string
		count  *uint64
		want   string
	}{
		{"Exited (1) Less than a second ago", &two, "restarting"},
		{"Exited (1) 3 hours ago", &two, "exited"},
		{"Exited (1) 2 seconds ago", &none, "exited"},
		{"Exited (1) 2 seconds ago", nil, "exited"},
	} {
		got := ContainerInfo{State: "stopped", Status: c.status, RestartCount: c.count}
		settleState(&got)
		if got.State != c.want {
			t.Errorf("%q: %s, want %s", c.status, got.State, c.want)
		}
	}
}
