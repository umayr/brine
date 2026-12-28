package engine

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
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
	restartCacheTTL       = 30 * time.Second // of a count whose container's Status does not say since when it is as it is
	restartHold           = 3 * time.Minute  // of one whose Status shows no start or end since it was read
	restartMaxInspects    = 32               // uncached inspects per call; the rest stay unknown until a later call
	restartInspectWorkers = 8
	restartCallTimeout    = 2 * time.Second
	restartMaxAge         = 5 * time.Minute // a last known count older than this is no longer shown
	restartMaxEntries     = 2048
)

type restartSample struct {
	count  uint64
	memory *int64 // the memory limit the same inspect told, 0 for none
	at     time.Time
}

// memoryLimitReader is an engine that knows the memory limits of the containers
// whose restart counts it read.
type memoryLimitReader interface {
	memoryLimits(containers []ContainerInfo) map[string]int64
}

func (e *DockerEngine) memoryLimits(containers []ContainerInfo) map[string]int64 {
	out := map[string]int64{}
	if e == nil {
		return out
	}
	e.restartMu.Lock()
	defer e.restartMu.Unlock()
	for _, c := range containers {
		if s := e.restartCache[c.ID]; s.memory != nil {
			out[c.ID] = *s.memory
		}
	}
	return out
}

func (g *LifecycleGuard) memoryLimits(containers []ContainerInfo) map[string]int64 {
	if g == nil {
		return nil
	}
	if r, ok := g.Engine.(memoryLimitReader); ok {
		return r.memoryLimits(containers)
	}
	return nil
}

// AttachRestartCounts sets RestartCount on the containers whose count the
// engine could read, and MemoryLimit where the same read told it. Engines
// without the capability (remote targets) leave every count nil.
func AttachRestartCounts(ctx context.Context, eng Engine, containers []ContainerInfo) {
	reader, ok := eng.(RestartCountReader)
	if !ok || len(containers) == 0 {
		return
	}
	counts := reader.ReadRestartCounts(ctx, containers)
	// A remote engine's containers came with their limits.
	if known, ok := eng.(memoryLimitReader); ok {
		limits := known.memoryLimits(containers)
		for i := range containers {
			if n, ok := limits[containers[i].ID]; ok {
				containers[i].MemoryLimit = &n
			}
		}
	}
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
	// One that has only just started may have restarted since it was last
	// counted.
	return c.State == "restarting" || strings.HasPrefix(c.Status, "Restarting") || c.State == "running" && startedRecently(c.Status) || c.State == "stopped"
}

// unchangedFor says that a list's Status shows the container started, or ended,
// at least age ago, so that a count read age ago still holds. go-units words it
// "3 minutes", "About an hour" or "2 days". Anything else is not known to.
func unchangedFor(status string, age time.Duration) bool {
	since, ok := strings.CutPrefix(status, "Up ")
	if !ok && strings.HasPrefix(status, "Exited (") {
		_, since, ok = strings.Cut(status, ") ")
	}
	if !ok {
		return false
	}
	if strings.HasPrefix(since, "About an hour") {
		return true
	}
	words := strings.Fields(since)
	if len(words) < 2 {
		return false
	}
	n, err := strconv.Atoi(words[0])
	if err != nil {
		return false
	}
	switch words[1] {
	case "minutes":
		return time.Duration(n)*time.Minute >= age
	case "hours", "days", "weeks", "months", "years":
		return true
	}
	return false
}

// ReadRestartCounts serves fresh counts from a cache, always refreshes
// restarting containers, and inspects at most restartMaxInspects containers per
// call in parallel: restarting first, then never-read, then the oldest samples.
// A container that could not be refreshed keeps its last known value until it
// is older than restartMaxAge, so rows do not flicker to "not reported". The
// cache is keyed by container and shared by every caller; it is trimmed by age
// and size, never by which containers one caller asked about. It never fails
// the caller: containers with no usable value are omitted.
func (e *DockerEngine) ReadRestartCounts(ctx context.Context, containers []ContainerInfo) map[string]uint64 {
	if e == nil || e.cli == nil {
		return nil
	}
	now := time.Now()
	out := make(map[string]uint64, len(containers))
	type candidate struct {
		id   string
		rank int // 0 restarting, 1 never read, 2 stale
		at   time.Time
	}
	var todo []candidate
	e.restartMu.Lock()
	if e.restartCache == nil {
		e.restartCache = map[string]restartSample{}
	}
	for id, s := range e.restartCache {
		if now.Sub(s.at) > restartMaxAge {
			delete(e.restartCache, id)
		}
	}
	for len(e.restartCache) > restartMaxEntries {
		oldest, first := "", true
		for id, s := range e.restartCache {
			if first || s.at.Before(e.restartCache[oldest].at) {
				oldest, first = id, false
			}
		}
		delete(e.restartCache, oldest)
	}
	for _, c := range containers {
		if c.ID == "" {
			continue
		}
		s, cached := e.restartCache[c.ID]
		if cached {
			out[c.ID] = s.count // last known value, replaced below on a successful refresh
		}
		switch {
		case restarting(c):
			todo = append(todo, candidate{c.ID, 0, s.at})
		case !cached:
			todo = append(todo, candidate{c.ID, 1, time.Time{}})
		case now.Sub(s.at) >= restartHold || now.Sub(s.at) >= restartCacheTTL && !unchangedFor(c.Status, now.Sub(s.at)):
			todo = append(todo, candidate{c.ID, 2, s.at})
		}
	}
	e.restartMu.Unlock()
	sort.SliceStable(todo, func(i, j int) bool {
		if todo[i].rank != todo[j].rank {
			return todo[i].rank < todo[j].rank
		}
		return todo[i].at.Before(todo[j].at)
	})
	if len(todo) > restartMaxInspects {
		todo = todo[:restartMaxInspects]
	}
	ctx, cancel := context.WithTimeout(ctx, restartCallTimeout)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex
	ids := make(chan string)
	for w := 0; w < min(restartInspectWorkers, len(todo)); w++ {
		wg.Go(func() {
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
				var memory *int64
				if inspected.HostConfig != nil {
					memory = new(inspected.HostConfig.Memory)
				}
				mu.Lock()
				out[id] = *body.Count
				mu.Unlock()
				e.restartMu.Lock()
				e.restartCache[id] = restartSample{count: *body.Count, memory: memory, at: time.Now()}
				e.restartMu.Unlock()
			}
		})
	}
	for _, c := range todo {
		ids <- c.id
	}
	close(ids)
	wg.Wait()
	return out
}
