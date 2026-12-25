package server

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// With its port taken Brine ends before anything works in the background.
func TestATakenPortStartsNothing(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	s := webhookServer(t)
	_, s.cfg.Port, _ = net.SplitHostPort(taken.Addr().String())
	if err := s.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatal(err)
	}
	if s.webhooks != nil {
		t.Error("the webhook worker was started")
	}
}

// A live page that is open does not hold a stopping Brine up, and a request that
// changes something still ends by itself.
func TestStoppingEndsLivePagesAndNotChanges(t *testing.T) {
	where := filepath.Join(t.TempDir(), "address")
	t.Setenv(HealthAddressFileEnv, where)
	s := webhookServer(t)
	s.cfg.Port = "0"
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
	ran := make(chan error, 1)
	go func() { ran <- s.Run(ctx) }()
	var address []byte
	for deadline := time.Now().Add(20 * time.Second); len(address) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		address, _ = os.ReadFile(where)
	}
	url := "http://" + strings.TrimSpace(string(address))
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
