package projectstaging

import (
	"context"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// blockingStageServer serves a local staging receiver whose upload blocks
// until release is closed.
func blockingStageServer(t *testing.T) (sock string, entered, release chan struct{}) {
	t.Helper()
	sock = filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	entered, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/health":
			io.WriteString(w, `{"api_version":"v1","capabilities":["health","status","snapshot-staging"]}`)
		case "/v1/status":
			io.WriteString(w, `{"stack":"stack","engine":"docker","containers":[]}`)
		case "/v1/snapshots":
			_, _ = io.ReadAll(r.Body)
			once.Do(func() { close(entered) })
			<-release
			w.WriteHeader(201)
			io.WriteString(w, `{"status":"staged","stage_id":"0123456789abcdef0123456789abcdef"}`)
		default:
			w.WriteHeader(404)
		}
	})}
	go server.Serve(l)
	t.Cleanup(func() { _ = server.Close() })
	return sock, entered, release
}

// The trusted caller, not Sender, enforces this writer-excluding lease.
func TestCallerLeaseCoversSubmission(t *testing.T) {
	sock, entered, release := blockingStageServer(t)
	s, current := safetySender(t, sock, time.Minute)
	var lock sync.RWMutex
	lock.RLock()
	id, token := approved(t, s)
	lock.RUnlock()
	result := make(chan error, 1)
	go func() {
		lock.RLock()
		defer lock.RUnlock()
		_, e := s.Stage(context.Background(), "session", id, token)
		result <- e
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("submission not reached")
	}
	attempted := make(chan struct{})
	changed := make(chan struct{})
	go func() { close(attempted); lock.Lock(); current.Stack = "new"; lock.Unlock(); close(changed) }()
	<-attempted
	select {
	case <-changed:
		t.Fatal("writer passed held lease")
	default:
	}
	close(release)
	if e := <-result; e != nil {
		t.Fatal(e)
	}
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("writer blocked after stage")
	}
}
