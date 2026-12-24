package web

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/umayr/brine/internal/metricshistory"
)

// A host that does not answer keeps the last CPU, memory and engine disk Brine
// saw of it, with when it saw them: from a page's live feed, or from the
// recorded history when that is on. Nothing here asks a host anything.

const (
	// lastLoadSpan is how far back the history is searched.
	lastLoadSpan = 24 * time.Hour
	// lastLoadFor is how long one search is reused, as the pages that show it
	// are read again every few seconds.
	lastLoadFor = 30 * time.Second
)

// hostLast is what was last known of a silent host. An empty value was not
// reported.
type hostLast struct {
	CPU, Memory, Disk *meterView
	At                hostStamp
}

type loadSample struct {
	cpu, memory, disk *float64 // ratios
	at                time.Time
}

type sampleCache struct {
	mu       sync.Mutex
	live     map[string]loadSample
	recorded map[string]recordedSample
}

type recordedSample struct {
	sample loadSample
	read   time.Time
}

func usedRatio(total, available *uint64) *float64 {
	if total == nil || available == nil || *total == 0 || *available > *total {
		return nil
	}
	v := 1 - float64(*available)/float64(*total)
	return &v
}

// noteSample keeps the newest sample a page's live feed relayed.
func (h *Handler) noteSample(ev hostEvent) {
	s := loadSample{cpu: ev.CPU, memory: usedRatio(ev.MemoryTotal, ev.MemoryAvailable), disk: usedRatio(ev.DiskTotal, ev.DiskAvailable), at: time.UnixMilli(ev.ServerReceivedMS)}
	h.lastSamples.mu.Lock()
	defer h.lastSamples.mu.Unlock()
	if h.lastSamples.live == nil {
		h.lastSamples.live = map[string]loadSample{}
	}
	// The first sample has no CPU share, which needs two.
	if prior := h.lastSamples.live[ev.Host]; s.cpu == nil && s.at.Sub(prior.at) < time.Minute {
		s.cpu = prior.cpu
	}
	h.lastSamples.live[ev.Host] = s
}

// recordedLast is the newest step of the history that has a value.
func (h *Handler) recordedLast(ctx context.Context, id string) loadSample {
	if h.metricsHistory == nil {
		return loadSample{}
	}
	h.lastSamples.mu.Lock()
	defer h.lastSamples.mu.Unlock()
	if c, ok := h.lastSamples.recorded[id]; ok && time.Since(c.read) < lastLoadFor {
		return c.sample
	}
	var out loadSample
	to := time.Now().Truncate(metricshistory.Interval).Add(metricshistory.Interval)
	points, err := h.metricsHistory.Read(ctx, id, to.Add(-lastLoadSpan), to, metricshistory.Interval)
	if err != nil {
		return out
	}
	for i := len(points) - 1; i >= 0; i-- {
		if p := points[i]; p.CPU != nil || p.Memory != nil || p.Disk != nil {
			out = loadSample{cpu: p.CPU, memory: p.Memory, disk: p.Disk, at: p.Start}
			break
		}
	}
	if h.lastSamples.recorded == nil {
		h.lastSamples.recorded = map[string]recordedSample{}
	}
	h.lastSamples.recorded[id] = recordedSample{out, time.Now()}
	return out
}

// lastMeter draws a share that was last reported, or nothing when it was not.
func lastMeter(what string, v *float64) *meterView {
	if v == nil {
		return nil
	}
	// As the live cells write it.
	text := fmt.Sprintf("%.0f%%", *v*100)
	if p := *v * 100; p > 0 && p < 10 {
		text = fmt.Sprintf("%.1f%%", p)
	}
	m := meter(*v*100, what+" "+text+", last reported", text, true)
	return &m
}

// lastLoad is the newer of the two, or nil when nothing was ever seen.
func (h *Handler) lastLoad(ctx context.Context, id string) *hostLast {
	recorded := h.recordedLast(ctx, id)
	h.lastSamples.mu.Lock()
	s := h.lastSamples.live[id]
	h.lastSamples.mu.Unlock()
	if recorded.at.After(s.at) {
		s = recorded
	}
	if s.cpu == nil && s.memory == nil && s.disk == nil {
		return nil
	}
	at, _ := hostStampOf(s.at)
	return &hostLast{CPU: lastMeter("CPU", s.cpu), Memory: lastMeter("Memory", s.memory), Disk: lastMeter("Engine disk", s.disk), At: at}
}
