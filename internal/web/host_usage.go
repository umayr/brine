package web

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// CPU and memory of many containers at once, for the wide Dashboard and a
// host's page: one read for each host, however many stacks it has and however
// many pages ask. A page asks only while it is wide, open and visible.

const (
	// hostUsageContainers is how many of a host's containers are read at once.
	hostUsageContainers = 128
	// hostUsageShown is how many of them a host's page lists.
	hostUsageShown = 24
	// hostUsageTimeout ends a read; what it did not get is not available.
	hostUsageTimeout = 12 * time.Second
	// hostUsageFor is how long a reading is served again. It is longer than a
	// stack's, as there is more to read.
	hostUsageFor = 10 * time.Second
	// containersUnread is said of a host whose containers were not read.
	containersUnread = "The containers could not be read."
)

// hostSamples is one reading of a host: the containers asked for and, in the
// same order, what was read of the running ones.
type hostSamples struct {
	containers []engine.ContainerInfo
	samples    []*engine.ContainerMetrics
	// all is how many containers the host has, running or not.
	all int
	// note says why the containers could not be read.
	note string
}

func (s hostSamples) failed() bool { return s.note != "" }

// usageEngine is the engine that lists and measures a host's containers, or why
// there is none. reads is false where the engine lists but does not measure.
func (h *Handler) usageEngine(ctx context.Context, host string) (eng engine.Engine, reads bool, note string) {
	if host == hostdeploy.LocalHost {
		return h.Agent.Engine(), engine.Offers[engine.ContainerMetricsReader](h.Agent.Engine()), ""
	}
	if h.fleet == nil {
		return nil, false, "This host is no longer paired."
	}
	paired, ok := h.fleet.dir.Get(host)
	switch {
	case !ok:
		return nil, false, "This host is no longer paired."
	case !paired.Connected:
		return nil, false, hostDownText(paired)
	}
	// A host whose last read failed is asked again, and waited for only as
	// long as a page's first read waits: one that is back is measured now.
	if h.fleet.engines.Failing(host) {
		wait, cancel := context.WithTimeout(ctx, liveWait)
		defer cancel()
		if _, err := h.fleet.engines.Read(wait, host, kindContainers); err != nil {
			return nil, false, containersUnread
		}
	}
	eng = h.fleet.engines.Engine(host)
	return eng, remoteMetrics(paired, eng), ""
}

// readHostSamples reads the running containers that want keeps.
func readHostSamples(ctx context.Context, eng engine.Engine, reads bool, want func(engine.ContainerInfo) bool) hostSamples {
	// A host that does not answer holds the others' figures no longer than any
	// read of a host's containers may take.
	listCtx, cancel := context.WithTimeout(ctx, fleet.ReadTimeout)
	all, err := eng.ListContainers(listCtx)
	cancel()
	if err != nil {
		return hostSamples{note: containersUnread}
	}
	out := hostSamples{all: len(all)}
	out.containers = slices.DeleteFunc(slices.Clone(all), func(c engine.ContainerInfo) bool { return !want(c) })
	out.samples = make([]*engine.ContainerMetrics, len(out.containers))
	if reader, ok := eng.(engine.ContainerMetricsReader); ok && reads {
		out.samples = readSamples(ctx, reader, out.containers, hostUsageContainers)
	}
	return out
}

// usageFigures are a CPU and memory figure as pages write them; empty when not
// available.
func usageFigures(cpu *float64, memory *uint64) (string, string) {
	var c, m string
	if cpu != nil {
		c = fmt.Sprintf("%.1f%%", *cpu)
	}
	if memory != nil {
		m = strings.TrimSpace(hostBytes(*memory))
	}
	return c, m
}

// ---------------------------------------------------------------- a host's page

type busyContainer struct {
	Name, Stack, Href string
	CPU, Memory       string
	cpu               float64
	memory            uint64
}

type hostBusyView struct {
	Rows []busyContainer
	// All is how many containers the host has, and AllHref the list of them.
	All     int
	AllHref string
	// Unreported is set where the engine gives no CPU or memory at all.
	Unreported bool
	// Note says why the containers could not be read.
	Note string
}

// busiest are the running containers, most CPU first, then most memory; one
// with no figure comes after those with.
func busiest(host string, read hostSamples) []busyContainer {
	var out []busyContainer
	for i, c := range read.containers {
		if c.State != "running" {
			continue
		}
		b := busyContainer{Name: strings.TrimPrefix(c.Name, "/"), Stack: c.Stack, Href: "/containers/" + c.ID, cpu: -1}
		if host != hostdeploy.LocalHost {
			b.Href = "/hosts/" + host + b.Href
		}
		if m := read.samples[i]; m != nil {
			b.CPU, b.Memory = usageFigures(m.CPUPercent, m.MemoryUsage)
			if m.CPUPercent != nil {
				b.cpu = *m.CPUPercent
			}
			if m.MemoryUsage != nil {
				b.memory = *m.MemoryUsage
			}
		}
		out = append(out, b)
	}
	slices.SortStableFunc(out, func(a, b busyContainer) int {
		return cmp.Or(cmp.Compare(b.cpu, a.cpu), cmp.Compare(b.memory, a.memory), strings.Compare(a.Name, b.Name))
	})
	return out
}

// hostUsagePart is the busiest containers of a host's page.
func (h *hostPages) hostUsagePart(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "host")
	if !h.hostPageAllowed(w, r, id) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := h.hostDirectory(r.Context()).Get(id); !ok {
		http.NotFound(w, r)
		return
	}
	view := hostBusyView{AllHref: "/containers?host=" + id}
	eng, reads, note := h.usageEngine(r.Context(), id)
	if view.Note = note; eng != nil {
		read, ok := h.stacks.hostUsage.read(r.Context(), id+"\x00all", hostUsageFor, hostUsageTimeout, func(ctx context.Context) hostSamples {
			return readHostSamples(ctx, eng, reads, func(engine.ContainerInfo) bool { return true })
		})
		if !ok {
			return
		}
		view.Note, view.All, view.Unreported = read.note, read.all, !reads
		view.Rows = busiest(id, read)
		view.Rows = view.Rows[:min(len(view.Rows), hostUsageShown)]
	}
	h.render(w, "host-usage", view)
}

// ---------------------------------------------------------------- the Dashboard

// stackFigures are one stack's CPU and memory. Running is false for a stack
// with nothing running, which has no figures; a figure that is empty while it
// runs is not available.
type stackFigures struct {
	Host    string `json:"host"`
	Stack   string `json:"stack"`
	Running bool   `json:"running"`
	CPU     string `json:"cpu"`
	Memory  string `json:"memory"`
}

// figuresOf sums a stack's services. A sum that lacks a running container is
// not shown as a total.
func figuresOf(services []serviceUsage) (f stackFigures) {
	var cpu *float64
	var memory *uint64
	noCPU, noMemory := false, false
	for _, s := range services {
		if s.Running == 0 {
			continue
		}
		f.Running = true
		if s.CPUPercent == nil {
			noCPU = true
		} else {
			cpu = add(cpu, *s.CPUPercent)
		}
		if s.MemoryBytes == nil {
			noMemory = true
		} else {
			memory = add(memory, *s.MemoryBytes)
		}
	}
	if noCPU {
		cpu = nil
	}
	if noMemory {
		memory = nil
	}
	f.CPU, f.Memory = usageFigures(cpu, memory)
	return f
}

// stacksUsage answers the CPU and memory of every stack the Dashboard shows.
// A paired host's are for the same readers as its pages.
func (h *homePages) stacksUsage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	all, err := h.Stacks.List()
	if err != nil {
		http.Error(w, "Stacks could not be read", http.StatusInternalServerError)
		return
	}
	paired := h.fleet != nil && auth.IsAccount(r)
	on := map[string][]*store.Stack{}
	for _, s := range all {
		host := cmp.Or(s.Host, hostdeploy.LocalHost)
		if scope.Covers(host) && (host == hostdeploy.LocalHost || paired) {
			on[host] = append(on[host], s)
		}
	}
	out := []stackFigures{}
	type answer struct {
		host string
		read hostSamples
		ok   bool
	}
	answers := make(chan answer, len(on))
	for host, stacks := range on {
		names := map[string]bool{}
		for _, s := range stacks {
			names[s.Name] = true
		}
		go func() {
			eng, reads, note := h.usageEngine(r.Context(), host)
			if eng == nil {
				answers <- answer{host, hostSamples{note: note}, true}
				return
			}
			key := host + "\x00" + strings.Join(slices.Sorted(maps.Keys(names)), ",")
			read, ok := h.stacks.hostUsage.read(r.Context(), key, hostUsageFor, hostUsageTimeout, func(ctx context.Context) hostSamples {
				return readHostSamples(ctx, eng, reads, func(c engine.ContainerInfo) bool { return names[c.Stack] })
			})
			answers <- answer{host, read, ok}
		}()
	}
	for range on {
		a := <-answers
		if !a.ok {
			return // the page has left
		}
		for _, s := range on[a.host] {
			f := stackFigures{Running: true} // unread: not available, never nothing
			if a.read.note == "" {
				// deploys.ServiceContainers keeps samples' order only if they
				// travel together.
				byID := map[string]*engine.ContainerMetrics{}
				var mine []engine.ContainerInfo
				for i, c := range a.read.containers {
					if c.Stack == s.Name {
						mine, byID[c.ID] = append(mine, c), a.read.samples[i]
					}
				}
				mine = deploys.ServiceContainers(s.Name, mine)
				samples := make([]*engine.ContainerMetrics, len(mine))
				for i, c := range mine {
					samples[i] = byID[c.ID]
				}
				f = figuresOf(sumUsage(s.Name, mine, samples))
			}
			f.Host, f.Stack = a.host, s.Name
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b stackFigures) int {
		return cmp.Or(strings.Compare(a.Stack, b.Stack), strings.Compare(a.Host, b.Host))
	})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"stacks": out})
}
