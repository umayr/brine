package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The health check asks the address Brine wrote, whatever port it was given,
// and an address on every interface on loopback.
func TestHealthcheckAsksWhereBrineListens(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
	file := filepath.Join(t.TempDir(), "address")
	t.Setenv(HealthAddressFileEnv, file)
	ctx := context.Background()

	if err := Healthcheck(ctx, time.Second); err == nil {
		t.Error("healthy before Brine wrote where it listens")
	}
	for _, addr := range []string{server.Listener.Addr().String(), net.JoinHostPort("0.0.0.0", port)} {
		if err := writeHealthAddress(addr); err != nil {
			t.Fatal(err)
		}
		if err := Healthcheck(ctx, time.Second); err != nil {
			t.Errorf("%s: %v", addr, err)
		}
	}
	status = http.StatusServiceUnavailable
	if err := Healthcheck(ctx, time.Second); err == nil {
		t.Error("healthy on a 503")
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("address file: %v %v", info, err)
	}
}

// Outside the image nothing is written.
func TestHealthAddressNeedsTheEnvironment(t *testing.T) {
	t.Setenv(HealthAddressFileEnv, "")
	if err := writeHealthAddress("127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	if err := Healthcheck(context.Background(), time.Second); err == nil {
		t.Error("a health check without the address file passed")
	}
}
