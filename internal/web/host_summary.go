package web

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// hostSnapshot is one read of a paired host's inventories for counts. A count it could not read is unknown, never 0: HasContainers and
// HasImages say which are known.
type hostSnapshot struct {
	Host          hosts.Host
	State         string // rows, disconnected, unavailable, timeout or failed
	Containers    []engine.ContainerInfo
	HasContainers bool
	Images        int
	HasImages     bool
}

// snapshot reads one host's containers and images for a count.
// A read newer than age is used as it is (0: always read).
func (a *hostsAccess) snapshot(ctx context.Context, host hosts.Host, age time.Duration) hostSnapshot {
	f := hostSnapshot{Host: host}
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
	go func() { defer wg.Done(); containers, cerr = a.engines.ReadWithin(ctx, host.ID, kindContainers, age) }()
	go func() { defer wg.Done(); images, ierr = a.engines.ReadWithin(ctx, host.ID, kindImages, age) }()
	wg.Wait()
	if cerr == nil {
		f.Containers, f.HasContainers = containers.([]engine.ContainerInfo), true
	}
	if ierr == nil {
		f.Images, f.HasImages = len(images.(fleet.ImagesRead).Images), true
	}
	if cerr == nil && ierr == nil {
		f.State = groupRows
		return f
	}
	err := cerr
	if err == nil {
		err = ierr
	}
	f.State = string(fleet.FailureOf(err))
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
		known[s.Host][in.at(s.Host, s.Name)] = true
	}
	for _, host := range in.Hosts {
		v := buildHostView(host)
		item := attentionItem{Title: host.Name, Href: v.Href, Action: "Open", At: host.LastSeen, Kind: capitalize(v.Words), Reason: v.Why}
		switch {
		case host.Refused != "":
			item.Sev, item.At = attentionErr, time.Time{}
		case !host.Connected:
			item.Sev, item.AtLabel = attentionUnknown, "last seen"
		case host.Description != nil && host.Description.GetEngine().GetId() == "":
			item.Sev, item.AtLabel = attentionErr, "last answered"
			if !v.EngineDown {
				item.Kind, item.Reason = "Engine unavailable", "The agent is connected but its container engine is not answering."
			}
		default:
			read := in.HostContainers[host.ID]
			if read.Why != "" {
				items = append(items, containersNotRead(host.Name, host.ID, read))
				continue
			}
			if read.State == fleet.Known && !in.StacksUnavailable {
				items = append(items, containerAttention(read.Containers, known[host.ID], containerPlace{
					Host: host.Name, Told: in.toldJobs, Ours: in.ours,
					Prefix: in.at(host.ID, ""), Title: in.title,
					Href: func(c engine.ContainerInfo) string { return "/hosts/" + host.ID + "/containers/" + c.ID },
				})...)
			}
			if disk := in.Disks[host.ID]; disk != nil {
				items = append(items, diskAttention(host.Name, host.ID, *disk))
			}
			continue
		}
		items = append(items, item)
	}
	if disk := in.Disks[hostdeploy.LocalHost]; disk != nil {
		items = append(items, diskAttention(in.Machine, hostdeploy.LocalHost, *disk))
	}
	return items
}

// containersNotRead is the item for a host whose containers are not known, as
// Brine's last read of them failed.
func containersNotRead(name, id string, read fleet.Reading) attentionItem {
	return attentionItem{Sev: attentionUnknown, Title: name, Kind: kindNotRead, Reason: readFailedReason[cmp.Or(read.Why, fleet.ReadFailed)],
		Href: "/containers?host=" + id, Action: "Open", At: read.FailedAt, AtLabel: "tried"}
}

func diskAttention(name, id string, disk fullDisk) attentionItem {
	return attentionItem{Sev: attentionErr, Title: name, Kind: capitalize(disk.words()), Reason: diskReason,
		Href: hostsPath + "/" + id, Action: "Open", At: disk.At, AtLabel: "read"}
}

// readFailedReason says why a host's containers are not known, by the state
// of Brine's newest read of them.
var readFailedReason = map[fleet.Failure]string{
	fleet.TimedOut:   "Brine's last read of this host's containers timed out, so their problems are not known.",
	fleet.EngineDown: "The host's container engine did not answer Brine's last read, so its containers' problems are not known.",
	fleet.ReadFailed: "Brine's last read of this host's containers failed, so their problems are not known.",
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
		if read.Why == "" && read.State != fleet.Known {
			names = append(names, host.Name)
		}
		if read.State != fleet.Known || now.Sub(read.At) >= attentionReread {
			reread = true
		}
	}
	return names, reread
}

// attentionReread is how old a host's container read may be before the
// Dashboard or the Attention page, opened by someone, reads it again.
const attentionReread = time.Minute

// ---------------------------------------------------------------- host summary

// hostSummary is the row of links on a host's page. A count that was not
// asked for is empty.
type hostSummary struct {
	ID, Containers, Images, Networks, Volumes string
	// Unlimited says how many running containers have no memory limit.
	Unlimited string
}

// unlimitedSummary is that, or "" when every running container has one. One
// whose limit is not known is counted as such, never as limited.
func unlimitedSummary(list []engine.ContainerInfo) string {
	var running, none, unknown int
	for _, c := range list {
		if c.State != "running" {
			continue
		}
		running++
		switch {
		case c.MemoryLimit == nil:
			unknown++
		case c.Unlimited():
			none++
		}
	}
	switch {
	case unknown == 0 && none == 0:
		return ""
	case unknown == 0:
		return fmt.Sprintf("%d of %s no memory limit", none, plural(running, "container has", "containers have"))
	case none == 0:
		return fmt.Sprintf("Memory limit not known of %d of %s", unknown, plural(running, "container", "containers"))
	}
	return fmt.Sprintf("%d of %d containers have no memory limit, %d not known", none, running, unknown)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return strconv.Itoa(n) + " " + one
	}
	return strconv.Itoa(n) + " " + many
}

// containersSummary is "14 running, 2 stopped, 1 unhealthy". Containers that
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
	var out []string
	for _, n := range []struct {
		count int
		words string
	}{{running, "running"}, {stopped, "stopped"}, {unhealthy, "unhealthy"}, {other, "other"}} {
		if n.count > 0 {
			out = append(out, strconv.Itoa(n.count)+" "+n.words)
		}
	}
	return cmp.Or(strings.Join(out, ", "), "0")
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
	s := hostSummary{ID: host.ID}
	if !host.Connected {
		// The page says so already.
		h.render(w, "host-summary", s)
		return
	}
	s.Containers, s.Images, s.Networks, s.Volumes = "not read", "not read", "not read", "not read"
	snap := h.fleet.snapshot(r.Context(), host, 0)
	if snap.HasContainers {
		s.Containers = containersSummary(h.containers.marked(host.ID, h.containers.brineStacks(), snap.Containers))
		s.Unlimited = unlimitedSummary(snap.Containers)
	}
	if snap.HasImages {
		s.Images = strconv.Itoa(snap.Images)
	}
	if snap.State != groupUnavailable {
		if v, err := h.fleet.engines.Read(r.Context(), host.ID, kindResources); err == nil {
			if inv := v.(engine.ResourceInventory); inv.Networks != nil && inv.Volumes != nil {
				s.Networks, s.Volumes = strconv.Itoa(len(inv.Networks)), strconv.Itoa(len(inv.Volumes))
			}
		}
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
			palettePage{Label: "Images on " + name, Href: "/resources/images?host=" + host.ID, Group: "page"},
			palettePage{Label: "Networks on " + name, Href: "/resources/networks?host=" + host.ID, Group: "page"},
			palettePage{Label: "Volumes on " + name, Href: "/resources/volumes?host=" + host.ID, Group: "page"})
	}
	return out
}
