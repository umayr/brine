package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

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
// not asked again until the backoff has passed.
func TestPodmanListFailureLeavesHealthUnknown(t *testing.T) {
	e, libpod := listEngine(t, `[{"Id":"a","State":"running","Status":"Up 5 minutes"}]`, `not json`)
	for range 2 {
		list, err := e.ListContainers(context.Background())
		if err != nil || list[0].HealthStatus != nil {
			t.Fatalf("%v %+v", err, list)
		}
	}
	if libpod.Load() != 1 {
		t.Errorf("a failed Podman list was asked again within the backoff: %d", libpod.Load())
	}
	e.podmanAskAfter.Store(time.Now().Add(-time.Second).UnixNano())
	_, _ = e.ListContainers(context.Background())
	if libpod.Load() != 2 {
		t.Errorf("not asked again after the backoff: %d", libpod.Load())
	}
}

// A Podman list that stalls leaves the health unknown and never holds up the
// list that already answered, even for a caller with no deadline.
func TestStalledPodmanListDoesNotHoldTheList(t *testing.T) {
	defer func(d time.Duration) { podmanHealthTimeout = d }(podmanHealthTimeout)
	podmanHealthTimeout = 200 * time.Millisecond
	release := make(chan struct{})
	defer close(release)
	var libpod atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.41/containers/json":
			fmt.Fprint(w, `[{"Id":"a","State":"running","Status":"Up 5 minutes"}]`)
		case "/v4.0.0/libpod/containers/json":
			libpod.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
	}))
	defer server.Close()
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithVersion("1.41"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	e := &DockerEngine{cli: cli}
	start := time.Now()
	list, err := e.ListContainers(context.Background())
	if err != nil || len(list) != 1 || list[0].HealthStatus != nil {
		t.Fatalf("%v %+v", err, list)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the list waited %v for a stalled Podman list", took)
	}
	// The next list, within the backoff, does not ask and does not wait.
	start = time.Now()
	list, err = e.ListContainers(context.Background())
	if err != nil || list[0].HealthStatus != nil || libpod.Load() != 1 {
		t.Fatalf("after a stall: %v %+v, %d Podman lists", err, list, libpod.Load())
	}
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Errorf("the list after a stall took %v", took)
	}
}

// An engine that had no Podman list is asked again after a while: an address
// can come to serve another engine.
func TestNotPodmanIsForgottenAfterAWhile(t *testing.T) {
	e, libpod := listEngine(t, `[{"Id":"a","State":"running","Status":"Up 5 minutes"}]`, "")
	ctx := context.Background()
	_, _ = e.ListContainers(ctx)
	_, _ = e.ListContainers(ctx)
	if libpod.Load() != 1 {
		t.Fatalf("asked %d times", libpod.Load())
	}
	if after := time.Unix(0, e.podmanAskAfter.Load()); time.Until(after) < notPodmanFor-time.Minute {
		t.Errorf("Docker is asked again in %v, not about notPodmanFor", time.Until(after))
	}
	e.podmanAskAfter.Store(time.Now().Add(-time.Second).UnixNano())
	_, _ = e.ListContainers(ctx)
	if libpod.Load() != 2 {
		t.Errorf("not asked again after notPodmanFor: %d", libpod.Load())
	}
}
