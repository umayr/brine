package orchestrator_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// An image is read by ID once for an engine, whatever the number of its
// containers. A read that failed is not kept, and a pull or a removal of an
// image has the next one asked for again.
func TestDockerReadsAnImageByIDOnce(t *testing.T) {
	var reads atomic.Int32
	var status atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Api-Version", "1.45")
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch path := r.URL.Path; {
		case strings.HasSuffix(path, "/_ping"):
		case strings.HasSuffix(path, "/images/create"):
		case r.Method == http.MethodDelete:
			reply([]any{})
		case strings.Contains(path, "/images/"):
			reads.Add(1)
			if code := int(status.Load()); code != 0 {
				w.WriteHeader(code)
				reply(map[string]string{"message": "no"})
				return
			}
			reply(map[string]any{"Id": imageID, "Os": "linux", "Architecture": "arm64", "Config": map[string]any{"User": "hc"}})
		case strings.Contains(path, "/containers/"):
			reply(map[string]any{"Id": "c1", "Name": "/web", "Image": imageID, "Config": map[string]any{}, "HostConfig": map[string]any{}, "NetworkSettings": map[string]any{}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, path)
		}
	}))
	t.Cleanup(server.Close)
	engine, err := orchestrator.NewDockerEngineAt("tcp://" + server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	inspect := func(wantReads int32, platform string) {
		t.Helper()
		live, err := engine.InspectConfig(ctx, "web")
		if err != nil {
			t.Fatal(err)
		}
		if live.Platform != platform || reads.Load() != wantReads {
			t.Fatalf("platform %q after %d reads, want %q after %d", live.Platform, reads.Load(), platform, wantReads)
		}
	}

	status.Store(http.StatusInternalServerError)
	if _, err := engine.InspectConfig(ctx, "web"); err == nil {
		t.Fatal("a failed image read passed")
	}
	// A missing image leaves what it supplies unknown, and is looked for again.
	status.Store(http.StatusNotFound)
	inspect(2, "")
	status.Store(0)
	inspect(3, "linux/arm64")
	inspect(3, "linux/arm64")

	if err := engine.PullImage(ctx, "app:1", orchestrator.PullOptions{}, io.Discard); err != nil {
		t.Fatal(err)
	}
	inspect(4, "linux/arm64")
	if err := engine.RemoveImage(ctx, "app:1", false); err != nil {
		t.Fatal(err)
	}
	inspect(5, "linux/arm64")
}
