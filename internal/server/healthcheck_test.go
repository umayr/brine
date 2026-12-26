package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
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
		testutil.OK(t, writeHealthAddress(addr))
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
	testutil.OK(t, writeHealthAddress("127.0.0.1:1"))
	if err := Healthcheck(context.Background(), time.Second); err == nil {
		t.Error("a health check without the address file passed")
	}
}

// A redirect is not Brine's 200, even to a page that answers 200, and an
// address that is not a literal IP is refused without resolving it.
func TestHealthcheckTakesOnlyBrinesOwnAnswer(t *testing.T) {
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer healthy.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, healthy.URL+"/api/health", http.StatusFound)
	}))
	defer redirect.Close()
	file := filepath.Join(t.TempDir(), "address")
	t.Setenv(HealthAddressFileEnv, file)
	testutil.OK(t, writeHealthAddress(redirect.Listener.Addr().String()))
	if err := Healthcheck(context.Background(), time.Second); err == nil {
		t.Error("a redirect counted as healthy")
	}
	_, port, _ := net.SplitHostPort(healthy.Listener.Addr().String())
	for _, host := range []string{"localhost", "brine.invalid"} {
		testutil.OK(t, writeHealthAddress(net.JoinHostPort(host, port)))
		if err := Healthcheck(context.Background(), time.Second); err == nil || !strings.Contains(err.Error(), "not an IP address") {
			t.Errorf("%s: %v", host, err)
		}
	}
}

// Go reports a wildcard bind as [::] even where only IPv4 serves (IPv6
// disabled): the check asks IPv4 loopback first, and IPv6 loopback when that
// does not answer.
func TestHealthcheckOnAWildcardTriesBothLoopbacks(t *testing.T) {
	file := filepath.Join(t.TempDir(), "address")
	t.Setenv(HealthAddressFileEnv, file)
	for _, network := range []string{"127.0.0.1", "[::1]"} {
		listener, err := net.Listen("tcp", network+":0")
		if err != nil {
			t.Logf("%s: %v", network, err)
			continue
		}
		if network == "[::1]" { // where IPv4 has something else on this port, that answers
			_, port, _ := net.SplitHostPort(listener.Addr().String())
			other, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
			if err != nil {
				listener.Close()
				t.Skip("another program has the port on IPv4")
			}
			other.Close()
		}
		server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})}}
		server.Start()
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		for _, wildcard := range []string{"::", "0.0.0.0"} {
			testutil.OK(t, writeHealthAddress(net.JoinHostPort(wildcard, port)))
			if err := Healthcheck(context.Background(), time.Second); err != nil {
				t.Errorf("Brine on %s, address %s: %v", network, wildcard, err)
			}
		}
		server.Close()
	}
}
