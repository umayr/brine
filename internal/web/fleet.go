package web

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// fleetHost is one read of a paired host's inventories for counts. A count it could not read is unknown, never 0: HasContainers and
// HasImages say which are known.
type fleetHost struct {
	Host          hosts.Host
	State         string // rows, disconnected, unavailable, timeout or failed
	Containers    []engine.ContainerInfo
	HasContainers bool
	Images        int
	HasImages     bool
}

// snapshot reads one host's containers and images for a count.
// A read newer than age is used as it is (0: always read).
func (e *hostEngines) snapshot(ctx context.Context, host hosts.Host, age time.Duration) fleetHost {
	f := fleetHost{Host: host}
	if host.Refused != "" {
		f.State = groupRefused
		return f
	}
	if !host.Connected {
		f.State = groupDisconnected
		return f
	}
	if host.Description != nil && host.Description.GetEngine().GetId() == "" {
		f.State = groupUnavailable
		return f
	}
	var wg sync.WaitGroup
	var cerr, ierr error
	var containers, images any
	wg.Add(2)
	go func() { defer wg.Done(); containers, cerr = e.readWithin(ctx, host.ID, kindContainers, age) }()
	go func() { defer wg.Done(); images, ierr = e.readWithin(ctx, host.ID, kindImages, age) }()
	wg.Wait()
	if cerr == nil {
		f.Containers, f.HasContainers = containers.([]engine.ContainerInfo), true
	}
	if ierr == nil {
		f.Images, f.HasImages = len(images.(imagesRead).images), true
	}
	if cerr == nil && ierr == nil {
		f.State = groupRows
		return f
	}
	err := cerr
	if err == nil {
		err = ierr
	}
	f.State = readState(err)
	return f
}

// hostAttention is one item for each host that is refused, disconnected, or
// connected with no engine, and the container problems of the others from
// Brine's newest read of them. It uses only what the directory knows and what
// pages and the background watcher have read: nothing here asks a host anything, so the pill and
// the lists never wait on one. A host whose containers were not read has no
// container items; hostsNotRead names it, and it is never said to be fine.
func hostAttention(in attentionInput) []attentionItem {
	var items []attentionItem
	known := map[string]map[string]bool{}
	for _, s := range in.Stacks {
		if s.Host == "" {
			continue
		}
		if known[s.Host] == nil {
			known[s.Host] = map[string]bool{}
		}
		known[s.Host][s.Name] = true
	}
	for _, host := range in.Hosts {
		item := attentionItem{Title: host.Name, Href: "/hosts/" + host.ID, Action: "Open", At: host.LastSeen}
		switch {
		case host.Refused != "":
			item.Sev, item.Kind = attentionErr, "Host refused"
			item.Reason = host.Refused + " Brine does not read or deploy to this host."
			item.At = time.Time{}
		case !host.Connected:
			item.Sev, item.Kind = attentionUnknown, "Host disconnected"
			item.Reason = "Brine has no connection to this host's agent, so its containers and images are not known."
			item.AtLabel = "last seen"
		case host.Description != nil && host.Description.GetEngine().GetId() == "":
			item.Sev, item.Kind = attentionErr, "Engine unavailable"
			item.Reason = "The agent is connected but its container engine is not answering."
			if why := host.Description.GetEngine().GetRefused(); why != "" {
				item.Reason = why + "."
			}
			item.AtLabel = "last answered"
		default:
			read := in.HostContainers[host.ID]
			if read.Failed != "" {
				item.Sev, item.Kind, item.At, item.AtLabel = attentionUnknown, "Containers not read", read.FailedAt, "tried"
				item.Href = "/containers?host=" + host.ID
				item.Reason = readFailedReason[read.Failed]
				items = append(items, item)
				continue
			}
			if read.Read && !in.StacksUnavailable {
				items = append(items, containerAttention(read.Rows, known[host.ID], containerPlace{
					Host: host.Name, Told: in.toldJobs, Ours: in.ours,
					Href: func(c engine.ContainerInfo) string { return "/hosts/" + host.ID + "/containers/" + c.ID },
				})...)
			}
			continue
		}
		items = append(items, item)
	}
	return items
}

// readFailedReason says why a host's containers are not known, by the state
// of Brine's newest read of them.
var readFailedReason = map[string]string{
	groupTimeout:     "Brine's last read of this host's containers timed out, so their problems are not known.",
	groupUnavailable: "The host's container engine did not answer Brine's last read, so its containers' problems are not known.",
	groupFailed:      "Brine's last read of this host's containers failed, so their problems are not known.",
}

// hostsNotRead is the connected, usable hosts whose containers Brine has no
// current read of, and whether any host's read is older than attentionReread,
// so that a page someone opens reads them once.
func hostsNotRead(in attentionInput, now time.Time) (names []string, reread bool) {
	for _, host := range in.Hosts {
		if host.Refused != "" || !host.Connected || (host.Description != nil && host.Description.GetEngine().GetId() == "") {
			continue
		}
		read := in.HostContainers[host.ID]
		if read.Failed == "" && !read.Read {
			names = append(names, host.Name)
		}
		if !read.Read || now.Sub(read.At) >= attentionReread {
			reread = true
		}
	}
	return names, reread
}

// attentionReread is how old a host's container read may be before the
// Dashboard or the Attention page, opened by someone, reads it again.
const attentionReread = time.Minute

// ---------------------------------------------------------------- host summary

// hostSummary is the row of links on a host's page. A count that was not read is
// "—", never 0.
type hostSummary struct {
	ID                                     string
	Containers, Images, Resources          string
	ContainersKnown, ImagesKnown, ResKnown bool
	Note                                   string
}

func plural(n int, one, many string) string {
	if n == 1 {
		return strconv.Itoa(n) + " " + one
	}
	return strconv.Itoa(n) + " " + many
}

// containersSummary is "14 running · 2 stopped · 1 unhealthy". Containers that
// are neither (restarting, unknown) are counted as "other", not dropped.
func containersSummary(list []engine.ContainerInfo) string {
	var running, stopped, unhealthy, other int
	for _, c := range list {
		switch k := classifyContainer(c); {
		case k.Class == "unhealthy":
			running++
			unhealthy++
		case k.Class == "running":
			running++
		case k.Group == "stopped":
			stopped++
		default:
			other++
		}
	}
	text := strconv.Itoa(running) + " running · " + strconv.Itoa(stopped) + " stopped"
	if unhealthy > 0 {
		text += " · " + strconv.Itoa(unhealthy) + " unhealthy"
	}
	if other > 0 {
		text += " · " + strconv.Itoa(other) + " other"
	}
	return text
}

// hostSummaryPage reads a host's three inventories once, when its page opens.
func (h *hostPages) hostSummaryPage(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	host, ok := h.containers.remoteHost(w, r, "host")
	if !ok {
		return
	}
	s := hostSummary{ID: host.ID, Containers: "—", Images: "—", Resources: "—"}
	if !host.Connected {
		s.Note = h.hostName(host.ID) + " is disconnected, so nothing was counted."
		h.render(w, "host-summary", s)
		return
	}
	snap := h.fleet.engines.snapshot(r.Context(), host, 0)
	if snap.HasContainers {
		s.Containers, s.ContainersKnown = containersSummary(h.containers.marked(host.ID, h.containers.brineStacks(), snap.Containers)), true
	}
	if snap.HasImages {
		s.Images, s.ImagesKnown = plural(snap.Images, "image", "images"), true
	}
	if snap.State != groupUnavailable {
		if v, err := h.fleet.engines.read(r.Context(), host.ID, kindResources); err == nil {
			inv := v.(engine.ResourceInventory)
			if inv.Networks != nil && inv.Volumes != nil {
				s.Resources, s.ResKnown = plural(len(inv.Networks), "network", "networks")+" · "+plural(len(inv.Volumes), "volume", "volumes"), true
			}
		}
	}
	if !s.ContainersKnown || !s.ImagesKnown {
		s.Note = h.hostName(host.ID) + " did not give every count. A dash means not read, not zero."
	}
	h.render(w, "host-summary", s)
}

// hostPalette is the palette's entry for each paired host and each inventory.
func (h *hostPages) hostPalette(ctx context.Context) []palettePage {
	names := h.hostNames(ctx)
	out := []palettePage{{Label: names[hostdeploy.LocalHost], Href: hostsPath + "/" + hostdeploy.LocalHost, Group: "host"}}
	for _, host := range h.fleet.dir.List() {
		name := names[host.ID]
		out = append(out,
			palettePage{Label: name, Href: hostsPath + "/" + host.ID, Group: "host"},
			palettePage{Label: "Containers on " + name, Href: "/containers?host=" + host.ID, Group: "page"},
			palettePage{Label: "Images on " + name, Href: "/images?host=" + host.ID, Group: "page"},
			palettePage{Label: "Networks & volumes on " + name, Href: "/resources?host=" + host.ID, Group: "page"})
	}
	return out
}
