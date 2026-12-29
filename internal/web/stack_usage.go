package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// CPU and memory of one stack's services, read only when asked: a page asks
// while it is open and visible. A reading takes the engine a second or two per
// container, so the number and time are bounded and every page that asks at
// once shares one read.

const (
	// usageContainers is how many of a stack's containers are read.
	usageContainers = 32
	usageParallel   = 8
	// usageTimeout ends a read; what it did not get is not available.
	usageTimeout = 6 * time.Second
	// usageFor is how long a reading is served again.
	usageFor = engine.SharedFor
)

// serviceUsage is one service's share. CPU and Memory are empty when they are
// not available: a sum that lacks a running container is not shown as a total.
type serviceUsage struct {
	Service string
	// Containers is how many the service has, Running how many of them run.
	Containers, Running int
	CPU, Memory         string
	// MemoryExact is Memory to the byte.
	MemoryExact string
	// The meters are nil when there is no share to draw: no reading, or memory
	// without a limit.
	CPUMeter, MemoryMeter *meterView
	// CPUPercent is of one core. MemoryBytes and MemoryLimit are sums.
	CPUPercent               *float64
	MemoryBytes, MemoryLimit *uint64
}

type stackUsageView struct {
	Services []serviceUsage
	// Note says why readings are not available.
	Note string
}

func (v stackUsageView) failed() bool { return v.Note != "" }

// usageReading is what a cache of readings holds; a failed one is not kept.
type usageReading interface{ failed() bool }

type usageRead[V usageReading] struct {
	done    chan struct{}
	changes uint64
	view    V
	at      time.Time
}

type usageCache[V usageReading] struct {
	mu sync.Mutex
	by map[string]*usageRead[V]
}

// read shares one read per key, gives it timeout, and serves it again for ttl.
func (c *usageCache[V]) read(ctx context.Context, key string, ttl, timeout time.Duration, fn func(context.Context) V) (V, bool) {
	c.mu.Lock()
	call := c.by[key]
	if call != nil && call.changes != engine.Changes() {
		call = nil
	}
	if call != nil {
		select {
		case <-call.done:
			// A failed read is not kept.
			if call.view.failed() || time.Since(call.at) >= ttl {
				call = nil
			}
		default:
		}
	}
	if call == nil {
		call = &usageRead[V]{done: make(chan struct{}), changes: engine.Changes()}
		if c.by == nil {
			c.by = map[string]*usageRead[V]{}
		}
		for k, old := range c.by {
			select {
			case <-old.done:
				if time.Since(old.at) >= ttl {
					delete(c.by, k)
				}
			default:
			}
		}
		c.by[key] = call
		go func() {
			// Not the first asker's request: others wait for this read too.
			bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
			defer cancel()
			view := fn(bounded)
			c.mu.Lock()
			call.view, call.at = view, time.Now()
			close(call.done)
			c.mu.Unlock()
		}()
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		return call.view, true
	case <-ctx.Done():
		var none V
		return none, false
	}
}

func (h *stackPages) stackUsage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	stack, err := h.Stacks.Get(id)
	if err != nil {
		http.Error(w, "Stack not found", http.StatusNotFound)
		return
	}
	host := hostdeploy.LocalHost
	var eng engine.Engine
	note, unreported := "", false
	if stack.Host != "" {
		// A paired host's readings are for the same readers as its pages.
		if !h.hostsReadAllowed(w, r) {
			return
		}
		host = stack.Host
		if paired, ok := h.fleet.dir.Get(host); !ok {
			note = "This stack's host is no longer paired."
		} else if !paired.Connected {
			note = hostDownText(paired)
		} else if eng = h.fleet.engines.Engine(host); !remoteMetrics(paired, eng) {
			eng, note, unreported = nil, "The agent on "+h.hostName(host)+" has not described itself yet.", true
		}
	} else if h.containers.hasContainerMetrics() {
		eng = h.Agent.Engine()
	} else {
		note, unreported = "The engine on "+h.machineName(r.Context())+" does not report container readings.", true
	}
	view := stackUsageView{Note: note}
	if unreported && h.hasNoContainers(r.Context(), stack) {
		view.Note = ""
	}
	if eng != nil {
		got, ok := h.usage.read(r.Context(), name+"\x00"+host, usageFor, usageTimeout, func(ctx context.Context) stackUsageView {
			read, err := h.engines.ReadContainers(ctx, host)
			return readStackUsage(ctx, name, read.Containers, err, eng)
		})
		if !ok {
			return
		}
		view = got
	}
	h.render(w, "stack-usage", view)
}

// hasNoContainers is whether the stack's host was read and lists none of its.
func (h *stackPages) hasNoContainers(ctx context.Context, stack *store.Stack) bool {
	if stack.Host != "" {
		on := h.readHost(ctx, stack.Host, usageFor)
		return on.known && len(on.by[stack.Name]) == 0
	}
	read, err := h.engines.ReadContainers(ctx, hostdeploy.LocalHost)
	return err == nil && !slices.ContainsFunc(read.Containers, func(c engine.ContainerInfo) bool { return c.Stack == stack.Name })
}

// readStackUsage reads the running containers of one stack, and no others. all
// are its host's containers, or err why they were not read.
func readStackUsage(ctx context.Context, name string, all []engine.ContainerInfo, err error, eng engine.Engine) stackUsageView {
	var view stackUsageView
	reader, ok := eng.(engine.ContainerMetricsReader)
	if err != nil || !ok {
		view.Note = "The stack's containers could not be read."
		return view
	}
	mine := deploys.ServiceContainers(name, slices.DeleteFunc(all, func(c engine.ContainerInfo) bool { return c.Stack != name }))
	view.Services = sumUsage(name, mine, readSamples(ctx, reader, mine, usageContainers))
	return view
}

// readSamples reads the running ones of containers, at most limit of them and
// usageParallel at once. What was not read is nil.
func readSamples(ctx context.Context, reader engine.ContainerMetricsReader, containers []engine.ContainerInfo, limit int) []*engine.ContainerMetrics {
	samples := make([]*engine.ContainerMetrics, len(containers))
	var wg sync.WaitGroup
	slots := make(chan struct{}, usageParallel)
	asked := 0
	for i, c := range containers {
		if c.State != "running" || asked == limit {
			continue
		}
		asked++
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				return
			}
			if m, err := reader.ReadContainerMetrics(ctx, c.ID); err == nil {
				samples[i] = &m
			}
		})
	}
	wg.Wait()
	return samples
}

// sumUsage adds the containers of each service. containers are in service order.
func sumUsage(stack string, containers []engine.ContainerInfo, samples []*engine.ContainerMetrics) []serviceUsage {
	var out []serviceUsage
	var cpuMissing, memoryMissing, limitMissing []bool
	for i, c := range containers {
		service := deploys.ServiceOf(c, stack)
		if len(out) == 0 || out[len(out)-1].Service != service {
			out = append(out, serviceUsage{Service: service})
			cpuMissing, memoryMissing = append(cpuMissing, false), append(memoryMissing, false)
			limitMissing = append(limitMissing, false)
		}
		n := len(out) - 1
		u := &out[n]
		u.Containers++
		if c.State != "running" {
			continue
		}
		u.Running++
		m := samples[i]
		if m == nil || m.CPUPercent == nil {
			cpuMissing[n] = true
		} else {
			u.CPUPercent = add(u.CPUPercent, *m.CPUPercent)
		}
		if m == nil || m.MemoryUsage == nil {
			memoryMissing[n] = true
		} else {
			u.MemoryBytes = add(u.MemoryBytes, *m.MemoryUsage)
			if m.MemoryLimit == nil {
				limitMissing[n] = true
			} else {
				u.MemoryLimit = add(u.MemoryLimit, *m.MemoryLimit)
			}
		}
	}
	for i := range out {
		u := &out[i]
		if cpuMissing[i] {
			u.CPUPercent = nil
		}
		if limitMissing[i] {
			u.MemoryLimit = nil
		}
		if memoryMissing[i] {
			u.MemoryBytes, u.MemoryLimit = nil, nil
		}
		if u.CPUPercent != nil {
			u.CPU = fmt.Sprintf("%.1f%%", *u.CPUPercent)
			m := meter(*u.CPUPercent, u.Service+" CPU "+u.CPU+" of one core", u.CPU, false)
			u.CPUMeter = &m
		}
		if u.MemoryBytes != nil {
			u.Memory = strings.TrimSpace(hostBytes(*u.MemoryBytes))
			u.MemoryExact = fmt.Sprintf("%d B", *u.MemoryBytes)
			if u.MemoryLimit != nil && *u.MemoryLimit > 0 {
				m := meter(100*float64(*u.MemoryBytes)/float64(*u.MemoryLimit), u.Service+" memory "+u.Memory+" of "+strings.TrimSpace(hostBytes(*u.MemoryLimit)), u.Memory, false)
				u.MemoryMeter = &m
			}
		}
	}
	return out
}

// serviceMark is one container's mark, by the rule of the stack's row.
func serviceMark(c engine.ContainerInfo) string {
	switch state, level, _ := containerSays(c); {
	case level != "":
		return level
	case state == "run":
		return levelOK
	}
	return levelOff
}

func add[T float64 | uint64](sum *T, v T) *T {
	if sum != nil {
		v += *sum
	}
	return &v
}
