package orchestrator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Podman gets the login in the pull's header alone, never in its address, and
// a pull without one sends none.
func TestPodmanPullSendsTheLoginInItsHeader(t *testing.T) {
	t.Setenv("REGISTRY_AUTH_FILE", t.TempDir()+"/none.json")
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	var address, header string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Libpod-API-Version", "5.0.0")
		if strings.HasSuffix(r.URL.Path, "/images/pull") {
			address, header = r.URL.String(), r.Header.Get("X-Registry-Auth")
			w.Write([]byte(`{"images":["x"]}`))
		}
	}))
	defer server.Close()
	engine, err := NewPodmanEngine(context.Background(), "tcp://"+server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	const password = "recognisable-7c21"
	if err := engine.PullImage(context.Background(), "ghcr.io/acme/web:1", PullOptions{Login: &Login{"ghcr.io", "reader", password}}, io.Discard); err != nil {
		t.Fatal(err)
	}
	var got struct{ Username, Password string }
	raw, _ := base64.URLEncoding.DecodeString(header)
	json.Unmarshal(raw, &got)
	if got.Username != "reader" || got.Password != password || strings.Contains(address, "reader") || strings.Contains(address, password) {
		t.Fatal(address, string(raw))
	}
	if err := engine.PullImage(context.Background(), "ghcr.io/acme/web:1", PullOptions{}, io.Discard); err != nil || header != "e30=" { // {}
		t.Fatal(err, header)
	}
}
