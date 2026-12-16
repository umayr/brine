package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/docker/docker/client"
)

func restartEngine(t *testing.T, handler func(id string) string) (*DockerEngine, *atomic.Int64) {
	t.Helper()
	var inspects atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 2 || parts[len(parts)-1] != "json" {
			http.Error(w, "secret", http.StatusInternalServerError)
			return
		}
		inspects.Add(1)
		id := parts[len(parts)-2]
		body := handler(id)
		if body == "" {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	cli, err := client.NewClientWithOpts(client.WithHost(server.URL), client.WithVersion("1.41"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })
	return &DockerEngine{cli: cli}, &inspects
}

func TestReadRestartCountsDistinguishesZeroFromUnknown(t *testing.T) {
	e, _ := restartEngine(t, func(id string) string {
		switch id {
		case "zero":
			return `{"Id":"zero","State":{"Status":"running"},"RestartCount":0}`
		case "seven":
			return `{"Id":"seven","State":{"Status":"running"},"RestartCount":7}`
		case "nofield":
			return `{"Id":"nofield","State":{"Status":"running"}}`
		}
		return "" // inspect fails
	})
	list := []ContainerInfo{{ID: "zero"}, {ID: "seven"}, {ID: "nofield"}, {ID: "missing"}}
	AttachRestartCounts(context.Background(), &LifecycleGuard{Engine: e}, list)
	if list[0].RestartCount == nil || *list[0].RestartCount != 0 {
		t.Fatalf("a reported zero must stay zero: %v", list[0].RestartCount)
	}
	if list[1].RestartCount == nil || *list[1].RestartCount != 7 {
		t.Fatalf("seven: %v", list[1].RestartCount)
	}
	if list[2].RestartCount != nil || list[3].RestartCount != nil {
		t.Fatal("a missing field or failed inspect must stay unknown, not 0")
	}
}

type listOnlyEngine struct{ Engine }

func TestAttachRestartCountsLeavesUnsupportedEnginesUnknown(t *testing.T) {
	list := []ContainerInfo{{ID: "a"}, {ID: "b"}}
	AttachRestartCounts(context.Background(), listOnlyEngine{}, list)
	AttachRestartCounts(context.Background(), &LifecycleGuard{Engine: listOnlyEngine{}}, list)
	AttachRestartCounts(context.Background(), nil, list)
	if list[0].RestartCount != nil || list[1].RestartCount != nil {
		t.Fatal("an engine that does not report restarts must leave every count unknown")
	}
}

func TestReadRestartCountsCachesAndRefreshesRestarting(t *testing.T) {
	e, inspects := restartEngine(t, func(id string) string {
		return fmt.Sprintf(`{"Id":%q,"State":{"Status":"running"},"RestartCount":2}`, id)
	})
	list := []ContainerInfo{{ID: "a", State: "running"}, {ID: "b", State: "restarting", Status: "Restarting (1) 2 seconds ago"}}
	e.ReadRestartCounts(context.Background(), list)
	if inspects.Load() != 2 {
		t.Fatalf("first read: %d inspects", inspects.Load())
	}
	got := e.ReadRestartCounts(context.Background(), list)
	if inspects.Load() != 3 {
		t.Fatalf("second read should re-inspect only the restarting container, total %d", inspects.Load())
	}
	if got["a"] != 2 || got["b"] != 2 {
		t.Fatalf("cached count lost: %v", got)
	}
	// A container that left the inventory is forgotten.
	e.ReadRestartCounts(context.Background(), list[:1])
	e.restartMu.Lock()
	_, kept := e.restartCache["b"]
	e.restartMu.Unlock()
	if kept {
		t.Fatal("cache kept a container that is gone")
	}
}

func TestReadRestartCountsCapsInspectsPerCall(t *testing.T) {
	e, inspects := restartEngine(t, func(id string) string {
		return fmt.Sprintf(`{"Id":%q,"State":{"Status":"running"},"RestartCount":1}`, id)
	})
	var list []ContainerInfo
	for i := 0; i < restartMaxInspects+20; i++ {
		list = append(list, ContainerInfo{ID: fmt.Sprintf("c%03d", i), State: "running"})
	}
	got := e.ReadRestartCounts(context.Background(), list)
	if inspects.Load() != restartMaxInspects || len(got) != restartMaxInspects {
		t.Fatalf("inspects=%d counts=%d, want cap %d", inspects.Load(), len(got), restartMaxInspects)
	}
	// The next call picks up the rest instead of repeating the first batch.
	got = e.ReadRestartCounts(context.Background(), list)
	if len(got) != len(list) || inspects.Load() != int64(len(list)) {
		t.Fatalf("second call: %d counts, %d inspects in total, want %d each", len(got), inspects.Load(), len(list))
	}
}
