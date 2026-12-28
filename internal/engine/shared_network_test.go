package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/docker/docker/client"
)

// sharing is one container: its state, when it last started and what its last
// start failed with, and whose network it shares.
type sharing struct{ state, started, failed, of string }

// sharingEngine answers as Docker, or as Podman, whose list says no mode.
type sharingEngine struct {
	mu         sync.Mutex
	podman     bool
	containers map[string]sharing
	inspected  []string
}

func (f *sharingEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	mode := func(c sharing) string {
		if c.of != "" {
			return "container:" + c.of
		}
		return "bridge"
	}
	switch path := r.URL.Path; {
	case path == "/v1.41/containers/json":
		var rows []string
		for _, id := range slices.Sorted(maps.Keys(f.containers)) {
			c, host := f.containers[id], "null"
			if !f.podman {
				host = fmt.Sprintf(`{"NetworkMode":%q}`, mode(c))
			}
			rows = append(rows, fmt.Sprintf(`{"Id":%q,"Names":["/%s"],"State":%q,"Status":"Up 1 hour (healthy)","HostConfig":%s}`, id, id, c.state, host))
		}
		fmt.Fprintf(w, "[%s]", strings.Join(rows, ","))
	default:
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1.41/containers/"), "/json")
		c, ok := f.containers[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		f.inspected = append(f.inspected, id)
		state, _ := json.Marshal(map[string]any{"Status": c.state, "Running": c.state == "running", "StartedAt": c.started, "Error": c.failed})
		fmt.Fprintf(w, `{"Id":%q,"Name":"/%s","Config":{},"NetworkSettings":{},"HostConfig":{"NetworkMode":%q},"State":%s}`, id, id, mode(c), state)
	}
}

func (f *sharingEngine) open(t *testing.T) *DockerEngine {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithVersion("1.41"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	return &DockerEngine{cli: cli}
}

func TestWhatLostTheNetworkItShares(t *testing.T) {
	t.Parallel()
	const early, late = "2026-01-01T10:00:00.5Z", "2026-01-01T10:00:00.9Z"
	const docker = "cannot join network namespace of a non running container: container vpn is exited"
	for _, podman := range []bool{false, true} {
		f := &sharingEngine{podman: podman, containers: map[string]sharing{
			"vpn":      {state: "running", started: early},
			"after":    {state: "running", started: late, of: "vpn"},
			"older":    {state: "running", started: "2026-01-01T10:00:00.1Z", of: "vpn"},
			"failed":   {state: "exited", failed: docker, of: "vpn"},
			"podman":   {state: "exited", failed: "starting some containers: internal libpod error", of: "vpn"},
			"created":  {state: "created", failed: "cannot join network namespace of container: Container vpn is restarting", of: "vpn"},
			"stopped":  {state: "exited", of: "vpn"},
			"other":    {state: "exited", failed: "exec: no such file", of: "vpn"},
			"off":      {state: "exited"},
			"down":     {state: "exited"},
			"waits":    {state: "exited", failed: docker, of: "down"},
			"runs":     {state: "running", started: late, of: "down"},
			"orphan":   {state: "running", started: late, of: "gone"},
			"ordinary": {state: "running", started: late},
		}}
		list, err := f.open(t).ListContainers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, c := range list {
			if c.CutOff != "" {
				got[c.ID] = c.CutOff
			}
		}
		want := map[string]string{"older": CutOffDue, "failed": CutOffDue, "podman": CutOffDue, "created": CutOffDue,
			"waits": CutOffOwnerDown, "runs": CutOffOwnerDown, "orphan": CutOffOwnerDown}
		if !maps.Equal(got, want) {
			t.Errorf("podman=%v: %v, want %v", podman, got, want)
		}
	}
}

// A stack whose containers have networks of their own costs no read, and
// Podman's, which does not list the mode, is asked once for each.
func TestNetworkModesAreReadOnce(t *testing.T) {
	t.Parallel()
	for podman, want := range map[bool]int{false: 0, true: 2} {
		f := &sharingEngine{podman: podman, containers: map[string]sharing{"a": {state: "running"}, "b": {state: "exited"}}}
		e := f.open(t)
		for range 3 {
			if _, err := e.ListContainers(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if len(f.inspected) != want {
			t.Errorf("podman=%v: inspected %v", podman, f.inspected)
		}
	}
}
