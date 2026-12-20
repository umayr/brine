package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/docker/docker/client"
)

// listEngine serves a Docker-compatible list, and Podman's own list when
// podman is set; a Docker engine answers 404 there.
func listEngine(t *testing.T, compat, podman string) (*DockerEngine, *atomic.Int64) {
	t.Helper()
	var libpod atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.41/containers/json":
			fmt.Fprint(w, compat)
		case "/v4.0.0/libpod/containers/json":
			libpod.Add(1)
			if podman == "" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, podman)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	// tcp, as a real engine's address is: the dialer the Podman list uses
	// does not take http.
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithVersion("1.41"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	return &DockerEngine{cli: cli}, &libpod
}

func healthOf(t *testing.T, list []ContainerInfo) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, c := range list {
		out[c.ID] = "-"
		if c.HealthStatus != nil {
			out[c.ID] = *c.HealthStatus
		}
	}
	return out
}

// Docker's list has no health field in this API version but puts it in
// Status. Docker is asked for Podman's list once, never again.
func TestDockerListHealthComesFromStatus(t *testing.T) {
	e, libpod := listEngine(t, `[
		{"Id":"sick","State":"running","Status":"Up 21 seconds (unhealthy)"},
		{"Id":"fine","State":"running","Status":"Up 2 hours (healthy)"},
		{"Id":"new","State":"running","Status":"Up 3 seconds (health: starting)"},
		{"Id":"none","State":"running","Status":"Up 4 days"},
		{"Id":"gone","State":"exited","Status":"Exited (1) 5 minutes ago"}]`, "")
	for range 2 {
		list, err := e.ListContainers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"sick": "unhealthy", "fine": "healthy", "new": "starting", "none": "-", "gone": "-"}
		if got := healthOf(t, list); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("health %v, want %v", got, want)
		}
	}
	if n := libpod.Load(); n != 1 {
		t.Errorf("asked Docker for Podman's list %d times", n)
	}
}

// Podman's compatible list says only "Up …"; its own list has the health.
func TestPodmanListHealthComesFromItsOwnList(t *testing.T) {
	e, _ := listEngine(t, `[
		{"Id":"sick","State":"running","Status":"Up 5 minutes"},
		{"Id":"fine","State":"running","Status":"Up 5 minutes"},
		{"Id":"plain","State":"running","Status":"Up 5 minutes"},
		{"Id":"gone","State":"exited","Status":"Exited (0) 1 hour ago"}]`,
		`[{"Id":"sick","Status":"unhealthy"},{"Id":"fine","Status":"healthy"},{"Id":"plain","Status":""},{"Id":"gone","Status":""}]`)
	list, err := e.ListContainers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"sick": "unhealthy", "fine": "healthy", "plain": "-", "gone": "-"}
	if got := healthOf(t, list); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("health %v, want %v", got, want)
	}
}

// A Podman list that fails leaves the health unknown, not healthy, and is
// asked again next time.
func TestPodmanListFailureLeavesHealthUnknown(t *testing.T) {
	e, libpod := listEngine(t, `[{"Id":"a","State":"running","Status":"Up 5 minutes"}]`, `not json`)
	for range 2 {
		list, err := e.ListContainers(context.Background())
		if err != nil || list[0].HealthStatus != nil {
			t.Fatalf("%v %+v", err, list)
		}
	}
	if libpod.Load() != 2 {
		t.Errorf("a failed Podman list was not asked again: %d", libpod.Load())
	}
}
