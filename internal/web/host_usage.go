package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

// CPU and memory of many containers at once, for a host's page: one read for each host, however many stacks it has and however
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
	eng = h.fleet.engines.Engine(host)
	return eng, remoteMetrics(paired, eng), ""
}

// readHostSamples reads the running containers that want keeps.
func readHostSamples(ctx context.Context, eng engine.Engine, reads bool, want func(engine.ContainerInfo) bool) hostSamples {
	all, err := eng.ListContainers(ctx)
	if err != nil {
		return hostSamples{note: "The containers could not be read."}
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
