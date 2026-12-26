package server

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/testutil"
)

// With its port taken Brine ends before it is made.
func TestATakenPortIsSaid(t *testing.T) {
	t.Parallel()
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	cfg := config.Default()
	_, cfg.Port, _ = net.SplitHostPort(taken.Addr().String())
	if _, err := Listen(cfg); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatal(err)
	}
}

// Nothing works in the background before Run.
func TestAServerThatIsOnlyMadeDoesNothing(t *testing.T) {
	t.Parallel()
	if s := webhookServer(t); len(s.workers.started) != 0 {
		t.Fatal(s.workers.started)
	}
}

// A live page that is open does not hold a stopping Brine up, and a request that
// changes something still ends by itself.
func TestStoppingEndsLivePagesAndNotChanges(t *testing.T) {
	t.Parallel()
	s := webhookServer(t)
	reached := make(chan struct{}, 2)
	s.router = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		reached <- struct{}{}
		if r.Method == http.MethodPost {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(2 * time.Second):
			}
			_, _ = w.Write([]byte("done"))
			return
		}
		<-r.Context().Done()
	})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ran := make(chan error, 1)
	go func() { ran <- s.Run(ctx, listener) }()
	url := "http://" + listener.Addr().String()
	page, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer page.Body.Close()
	change, err := http.Post(url, "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer change.Body.Close()
	<-reached
	<-reached
	began := time.Now()
	stop()
	if said, _ := bufio.NewReader(change.Body).ReadString(0); said != "done" {
		t.Errorf("the change was cut off: %q", said)
	}
	select {
	case err := <-ran:
		if err != nil || time.Since(began) > 8*time.Second {
			t.Errorf("stopped after %s: %v", time.Since(began), err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Brine did not stop")
	}
}

// A stopping server runs its drain first, before HTTP shuts down, and returns
// once the drain has.
func TestRunDrainsBeforeHTTPShutsDown(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	drained := make(chan struct{})
	s := newServer(t, Deps{Drain: func() time.Time { close(drained); <-release; return time.Now().Add(time.Second) }})
	ctx, stop := context.WithCancel(context.Background())
	ran := make(chan error, 1)
	go func() { ran <- runServer(ctx, s) }()
	stop()
	select {
	case <-drained:
	case err := <-ran:
		t.Fatalf("run returned without draining: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the drain was not called")
	}
	select {
	case err := <-ran:
		t.Fatalf("run returned while draining: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-ran:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after the drain")
	}
}

// A worker that does not end keeps Brine answering only until the time the drain
// gave, and not at all in a Brine without its own agent.
func TestAStuckWorkerKeepsBrineAnsweringOnlyUntilTheDrainsDeadline(t *testing.T) {
	t.Parallel()
	for name, drain := range map[string]func() time.Time{
		"deadline passed": func() time.Time { return time.Now().Add(-time.Second) },
		"no drain":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, Deps{Drain: drain})
			release := make(chan struct{})
			s.workers.start("a stuck worker", func(context.Context) { <-release })
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(context.Background())
			ran := make(chan error, 1)
			go func() { ran <- s.Run(ctx, listener) }()
			stop()
			testutil.Eventually(t, "Brine no longer answers", func() bool {
				conn, err := net.Dial("tcp", listener.Addr().String())
				if err == nil {
					conn.Close()
				}
				return err != nil
			})
			close(release)
			select {
			case err := <-ran:
				if err != nil {
					t.Fatalf("run: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("run did not return")
			}
		})
	}
}
