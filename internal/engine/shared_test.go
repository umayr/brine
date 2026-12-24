package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/docker/docker/client"
)

func TestShare(t *testing.T) {
	var reads Reads
	var n atomic.Int32
	release := make(chan struct{})
	slow := func(ctx context.Context) (int, error) {
		v := int(n.Add(1))
		<-release
		return v, ctx.Err()
	}
	// The first to ask leaves; the others still get the read.
	left, leave := context.WithCancel(context.Background())
	gone := make(chan error)
	go func() {
		_, err := Share(&reads, left, "k", slow)
		gone <- err
	}()
	for n.Load() == 0 {
	}
	leave()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the one who left: %v", err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, err := Share(&reads, context.Background(), "k", slow); v != 1 || err != nil {
				t.Errorf("shared read: %d %v", v, err)
			}
		}()
	}
	close(release)
	wg.Wait()
	next := func(context.Context) (int, error) { return int(n.Add(1)), nil }
	if v, _ := Share(&reads, context.Background(), "k", next); v != 1 {
		t.Errorf("not served again: %d", v)
	}
	Changed()
	if v, _ := Share(&reads, context.Background(), "k", next); v != 2 {
		t.Errorf("answered from before a change: %d", v)
	}
	Changed()
	if _, err := Share(&reads, context.Background(), "k", func(context.Context) (int, error) { return 0, errors.New("down") }); err == nil {
		t.Fatal("no error")
	}
	if v, err := Share(&reads, context.Background(), "k", next); v != 3 || err != nil {
		t.Errorf("a failed read was kept: %d %v", v, err)
	}
}

// A read that was running when something changed does not answer whoever asks
// after.
func TestShareDoesNotJoinAReadFromBeforeAChange(t *testing.T) {
	var reads Reads
	started, release := make(chan struct{}), make(chan struct{})
	old := make(chan string)
	go func() {
		v, _ := Share(&reads, context.Background(), "k", func(context.Context) (string, error) {
			close(started)
			<-release
			return "before", nil
		})
		old <- v
	}()
	<-started
	Changed()
	after := func(context.Context) (string, error) { return "after", nil }
	if v, _ := Share(&reads, context.Background(), "k", after); v != "after" {
		t.Errorf("joined the old read: %s", v)
	}
	close(release)
	<-old
	if v, _ := Share(&reads, context.Background(), "k", after); v != "after" {
		t.Errorf("the old read replaced the new: %s", v)
	}
}

func TestDockerReadsAreSharedOnlyWhenAskedFor(t *testing.T) {
	var lists atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.41/containers/json":
			lists.Add(1)
			fmt.Fprint(w, "[]")
		case "/v1.41/containers/a/stop":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+server.Listener.Addr().String()), client.WithVersion("1.41"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	// Podman's list is not there, so it is not asked for again.
	e := &DockerEngine{cli: cli}
	read := func(ctx context.Context, want int32) {
		t.Helper()
		if _, err := e.ListContainers(ctx); err != nil {
			t.Fatal(err)
		}
		if got := lists.Load(); got != want {
			t.Errorf("%d reads, want %d", got, want)
		}
	}
	shared := SharedRead(context.Background())
	read(shared, 1)
	read(shared, 1)
	read(context.Background(), 2)
	if err := e.StopContainer(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	read(shared, 3)
}
