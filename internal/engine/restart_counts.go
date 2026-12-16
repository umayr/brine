package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// RestartCountReader is an optional read-only capability. The Docker list API
// does not return restart counts, so each count costs one inspect call.
type RestartCountReader interface {
	// ReadRestartCounts returns counts keyed by container ID. A missing key
	// means unknown; it never means zero.
	ReadRestartCounts(ctx context.Context, containers []ContainerInfo) map[string]uint64
}

const (
	restartCacheTTL       = 30 * time.Second // counts only change when a container restarts
	restartMaxInspects    = 32               // uncached inspects per call; the rest stay unknown until a later call
	restartInspectWorkers = 8
	restartCallTimeout    = 2 * time.Second
)

type restartSample struct {
	count uint64
	at    time.Time
}

// AttachRestartCounts sets RestartCount on the containers whose count the
// engine could read. Engines without the capability (remote targets) leave
// every count nil.
func AttachRestartCounts(ctx context.Context, eng Engine, containers []ContainerInfo) {
	reader, ok := eng.(RestartCountReader)
	if !ok || len(containers) == 0 {
		return
	}
	counts := reader.ReadRestartCounts(ctx, containers)
	for i := range containers {
		if n, ok := counts[containers[i].ID]; ok {
			n := n
			containers[i].RestartCount = &n
		}
	}
}

func (g *LifecycleGuard) ReadRestartCounts(ctx context.Context, containers []ContainerInfo) map[string]uint64 {
	if g == nil {
		return nil
	}
	if r, ok := g.Engine.(RestartCountReader); ok {
		return r.ReadRestartCounts(ctx, containers)
	}
	return nil
}

func restarting(c ContainerInfo) bool {
	return c.State == "restarting" || strings.HasPrefix(c.Status, "Restarting")
}

// ReadRestartCounts serves recent counts from a short cache, always refreshes
// restarting containers, and inspects at most restartMaxInspects containers per
// call in parallel. It never fails the caller: unread containers are omitted.
func (e *DockerEngine) ReadRestartCounts(ctx context.Context, containers []ContainerInfo) map[string]uint64 {
	if e == nil || e.cli == nil {
		return nil
	}
	now := time.Now()
	out := make(map[string]uint64, len(containers))
	var todo []string
	e.restartMu.Lock()
	if e.restartCache == nil {
		e.restartCache = map[string]restartSample{}
	}
	live := make(map[string]bool, len(containers))
	for _, c := range containers {
		live[c.ID] = true
	}
	for id := range e.restartCache {
		if !live[id] {
			delete(e.restartCache, id)
		}
	}
	for _, c := range containers {
		if c.ID == "" {
			continue
		}
		if s, ok := e.restartCache[c.ID]; ok && !restarting(c) && now.Sub(s.at) < restartCacheTTL {
			out[c.ID] = s.count
			continue
		}
		todo = append(todo, c.ID)
	}
	e.restartMu.Unlock()
	if len(todo) > restartMaxInspects {
		todo = todo[:restartMaxInspects]
	}
	ctx, cancel := context.WithTimeout(ctx, restartCallTimeout)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	ids := make(chan string)
	for w := 0; w < min(restartInspectWorkers, len(todo)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range ids {
				inspected, raw, err := e.cli.ContainerInspectWithRaw(ctx, id, false)
				if err != nil || inspected.ContainerJSONBase == nil || !strings.HasPrefix(inspected.ID, id) {
					continue
				}
				var body struct {
					Count *uint64 `json:"RestartCount"`
				}
				if json.Unmarshal(raw, &body) != nil || body.Count == nil {
					continue
				}
				mu.Lock()
				out[id] = *body.Count
				mu.Unlock()
				e.restartMu.Lock()
				e.restartCache[id] = restartSample{count: *body.Count, at: time.Now()}
				e.restartMu.Unlock()
			}
		}()
	}
	for _, id := range todo {
		ids <- id
	}
	close(ids)
	wg.Wait()
	return out
}
