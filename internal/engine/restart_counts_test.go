package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
}

func TestReadRestartCountsCacheIsNotWipedByASubset(t *testing.T) {
	e, inspects := restartEngine(t, func(id string) string {
		return fmt.Sprintf(`{"Id":%q,"State":{"Status":"running"},"RestartCount":4}`, id)
	})
	a := []ContainerInfo{{ID: "a1", State: "running"}, {ID: "a2", State: "running"}}
	b := []ContainerInfo{{ID: "b1", State: "running"}}
	e.ReadRestartCounts(context.Background(), a)
	e.ReadRestartCounts(context.Background(), b)
	before := inspects.Load()
	got := e.ReadRestartCounts(context.Background(), a)
	if inspects.Load() != before || got["a1"] != 4 || got["a2"] != 4 {
		t.Fatalf("subset B wiped subset A: %d new inspects, %v", inspects.Load()-before, got)
	}
}

func TestReadRestartCountsTrimsByAgeAndSize(t *testing.T) {
	e, _ := restartEngine(t, func(id string) string {
		return fmt.Sprintf(`{"Id":%q,"State":{"Status":"running"},"RestartCount":1}`, id)
	})
	e.restartCache = map[string]restartSample{"old": {count: 1, at: time.Now().Add(-2 * restartMaxAge)}}
	e.ReadRestartCounts(context.Background(), []ContainerInfo{{ID: "x", State: "running"}})
	if _, ok := e.restartCache["old"]; ok {
		t.Fatal("an entry past the age limit must be dropped")
	}
	e.restartCache = map[string]restartSample{}
	for i := range restartMaxEntries + 10 {
		e.restartCache[fmt.Sprintf("c%d", i)] = restartSample{count: 1, at: time.Now()}
	}
	e.ReadRestartCounts(context.Background(), nil)
	if len(e.restartCache) > restartMaxEntries {
		t.Fatalf("cache grew to %d", len(e.restartCache))
	}
}

func TestReadRestartCountsServesLastKnownWhileRefreshingOldestFirst(t *testing.T) {
	e, inspects := restartEngine(t, func(id string) string {
		return fmt.Sprintf(`{"Id":%q,"State":{"Status":"running"},"RestartCount":9}`, id)
	})
	n := restartMaxInspects + 10
	var list []ContainerInfo
	e.restartCache = map[string]restartSample{}
	for i := range n {
		id := fmt.Sprintf("c%03d", i)
		list = append(list, ContainerInfo{ID: id, State: "running"})
		// Every value is past the TTL; c000 is the oldest.
		e.restartCache[id] = restartSample{count: 3, at: time.Now().Add(-restartCacheTTL - time.Duration(n-i)*time.Second)}
	}
	got := e.ReadRestartCounts(context.Background(), list)
	if len(got) != n {
		t.Fatalf("rows flickered: %d of %d have a count", len(got), n)
	}
	last := fmt.Sprintf("c%03d", n-1)
	if inspects.Load() != restartMaxInspects || got["c000"] != 9 || got[last] != 3 {
		t.Fatalf("oldest must refresh first, newest keep the last known value: inspects=%d first=%d last=%d", inspects.Load(), got["c000"], got[last])
	}
}

func TestReadRestartCountsCapsInspectsPerCall(t *testing.T) {
	e, inspects := restartEngine(t, func(id string) string {
		return fmt.Sprintf(`{"Id":%q,"State":{"Status":"running"},"RestartCount":1}`, id)
	})
	var list []ContainerInfo
	for i := range restartMaxInspects + 20 {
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

// A count is read again as soon as the status shows a start or an end it was
// not read after, and in any case after restartHold. A status that does not say
// is as before.
func TestReadRestartCountsKeepsACountUntilANewStart(t *testing.T) {
	const minute = time.Minute
	for _, c := range []struct {
		state, status string
		age           time.Duration // of the cached count
		again         bool
	}{
		// Nothing has happened since it was read.
		{"running", "Up 2 hours", 40 * time.Second, false},
		{"running", "Up About an hour (healthy)", 2 * minute, false},
		{"running", "Up 3 days (unhealthy)", restartHold - time.Second, false},
		{"running", "Up 2 minutes", minute, false},
		{"paused", "Up 2 weeks (Paused)", minute, false},
		{"exited", "Exited (1) 5 months ago", minute, false},
		// The limit.
		{"running", "Up 2 years", restartHold, true},
		{"exited", "Exited (0) 2 days ago", restartHold, true},
		// It started, or ended, after it was read.
		{"running", "Up 2 minutes", 150 * time.Second, true},
		{"exited", "Exited (1) 2 minutes ago", 150 * time.Second, true},
		// Between restarts, or only just started: at once, however new the count.
		{"running", "Up 3 seconds", time.Second, true},
		{"running", "Up About a minute", time.Second, true},
		{"restarting", "Restarting (1) 2 seconds ago", time.Second, true},
		{"stopped", "Exited (1) 3 seconds ago", time.Second, true},
		// A status that does not say since when.
		{"exited", "Exited (1) 3 seconds ago", restartCacheTTL, true},
		{"running", "running", restartCacheTTL, true},
		{"running", "", restartCacheTTL, true},
		{"created", "Created", restartCacheTTL, true},
		{"running", "running", restartCacheTTL - time.Second, false},
	} {
		e, inspects := restartEngine(t, func(id string) string {
			return fmt.Sprintf(`{"Id":%q,"State":{"Status":"running"},"RestartCount":8}`, id)
		})
		e.restartCache = map[string]restartSample{"a": {count: 3, at: time.Now().Add(-c.age)}}
		got := e.ReadRestartCounts(context.Background(), []ContainerInfo{{ID: "a", State: c.state, Status: c.status}})
		want := uint64(3)
		if c.again {
			want = 8
		}
		if got["a"] != want || (inspects.Load() == 1) != c.again {
			t.Errorf("%s %q read %v ago: count %d, %d inspects", c.state, c.status, c.age, got["a"], inspects.Load())
		}
	}
}
