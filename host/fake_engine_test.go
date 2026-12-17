//go:build linux || darwin

package host_test

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeEngine answers what Docker and Podman are asked about themselves.
type fakeEngine struct {
	Socket string // unix:///...

	mu                            sync.Mutex
	daemonID, graphRoot, hostname string
	rootless                      bool
	uid                           int
}

func (f *fakeEngine) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	// A socket path has to be short.
	dir, err := os.MkdirTemp("", "d")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeEngine{Socket: "unix://" + path, daemonID: "DAEMON:ONE", graphRoot: "/var/lib/containers/storage", hostname: "one", uid: 1000}
	server := &http.Server{Handler: http.HandlerFunc(f.serve)}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return f
}

func (f *fakeEngine) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Api-Version", "1.45")
	w.Header().Set("Libpod-Api-Version", "5.5.0")
	w.Header().Set("Content-Type", "application/json")
	reply := func(v any) { json.NewEncoder(w).Encode(v) }
	switch {
	case strings.HasSuffix(r.URL.Path, "/_ping"):
		w.Write([]byte("OK"))
	case strings.HasSuffix(r.URL.Path, "/libpod/info"):
		reply(map[string]any{
			"host": map[string]any{
				"hostname":   f.hostname,
				"security":   map[string]any{"rootless": f.rootless},
				"idMappings": map[string]any{"uidmap": []map[string]int{{"container_id": 0, "host_id": f.uid, "size": 1}}},
			},
			"store": map[string]any{"graphRoot": f.graphRoot},
		})
	case strings.HasSuffix(r.URL.Path, "/info"):
		options := []string{"name=seccomp"}
		if f.rootless {
			options = append(options, "name=rootless")
		}
		reply(map[string]any{"ID": f.daemonID, "OSType": "linux", "SecurityOptions": options,
			"host": map[string]any{"security": map[string]any{"rootless": f.rootless}}})
	default:
		http.NotFound(w, r)
	}
}
