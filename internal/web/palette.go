package web

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/brine/internal/engine"
)

// paletteLimit bounds each list so a very large inventory cannot bloat the payload.
const paletteLimit = 200

type palettePage struct {
	Label string   `json:"label"`
	Href  string   `json:"href"`
	Group string   `json:"group"`          // "Go to" or "Settings"
	Keys  []string `json:"keys,omitempty"` // "g" chord, e.g. ["g","s"]
}

type paletteStack struct {
	Name  string `json:"name"`
	State string `json:"state"` // running, mixed, not running, none observed, unavailable
	Href  string `json:"href"`
}

type paletteContainer struct {
	Name  string `json:"name"`
	Stack string `json:"stack"`
	// Host names the paired host it runs on, and is empty for this machine.
	Host string `json:"host,omitempty"`
	Href string `json:"href"`
}

type paletteResponse struct {
	Pages      []palettePage      `json:"pages"`
	Stacks     []paletteStack     `json:"stacks"`
	Containers []paletteContainer `json:"containers"`
	// Unavailable names the lists that could not be read ("stacks",
	// "containers", "containers on <host>").
	// A list in it is empty because it is unknown, not because nothing exists.
	Unavailable []string `json:"unavailable"`
}

// palettePages is the fixed navigation catalogue.
func (h *Handler) palettePages() []palettePage {
	pages := []palettePage{
		{"Dashboard", "/", "Go to", []string{"g", "d"}},
		{"Stacks", "/stacks", "Go to", []string{"g", "s"}},
		{"Containers", "/containers", "Go to", []string{"g", "c"}},
		{"Images", "/images", "Go to", []string{"g", "i"}},
		{hostsLabel, hostsPath, "Go to", []string{"g", "h"}},
	}
	pages = append(pages,
		palettePage{"New stack", "/stacks/new", "Go to", nil},
		palettePage{"Repositories", "/repositories", "Go to", nil},
		palettePage{"Recipes", "/recipes", "Go to", nil},
		palettePage{"Networks & volumes", "/resources", "Go to", nil},
		palettePage{"Runs", "/runs", "Go to", nil},
		palettePage{"Settings", "/settings", "Settings", []string{"g", ","}},
	)
	for _, group := range settingsMenu("", true, h.auth.OIDCEnabled(), false).Groups {
		for _, page := range group.Pages {
			pages = append(pages, palettePage{page.Label, page.Href, "Settings", nil})
		}
	}
	// Activity needs an interactive session, so it is offered only when sign-in is on.
	if h.auth != nil && h.auth.Enabled() {
		at := 0
		for i, p := range pages {
			if p.Label == hostsLabel {
				at = i + 1
			}
		}
		pages = append(pages[:at], append([]palettePage{{"Activity", "/activity", "Go to", []string{"g", "y"}}}, pages[at:]...)...)
	}
	return pages
}

// palette serves the command palette's data. It reads only: stack names from the
// store and container names from the engine listing and from what Brine read last
// of each paired host. A source that fails marks its list unavailable instead of
// failing the request.
func (h *Handler) palette(w http.ResponseWriter, r *http.Request) {
	out := paletteResponse{
		Pages:       h.palettePages(),
		Stacks:      []paletteStack{},
		Containers:  []paletteContainer{},
		Unavailable: []string{},
	}
	if h.fleetOn(r) {
		out.Pages = append(out.Pages, h.hostPalette(r.Context())...)
	}
	if !mayOf(r).CanOwn() {
		out.Pages = slices.DeleteFunc(out.Pages, func(p palettePage) bool {
			return ownerPage(p.Href)
		})
	}

	// What runs, by host and then stack. A host that is not in it was not read.
	type count struct{ running, total int }
	counts := map[string]map[string]count{}
	add := func(host, name, href string, rows []engine.ContainerInfo) {
		counts[host] = map[string]count{}
		for _, c := range rows {
			n := counts[host][c.Stack]
			n.total++
			if c.State == "running" {
				n.running++
			}
			counts[host][c.Stack] = n
			if len(out.Containers) < paletteLimit {
				out.Containers = append(out.Containers, paletteContainer{Name: c.Name, Stack: c.Stack, Host: name, Href: href + url.PathEscape(c.ID)})
			}
		}
	}
	read := false
	if h.agent != nil {
		if rows, err := h.agent.Engine().ListContainers(r.Context()); err == nil {
			add(localGroupID, "", "/containers/", rows)
			read = true
		}
	}
	if !read {
		out.Unavailable = append(out.Unavailable, "containers")
	}
	if h.fleetOn(r) {
		names := h.hostNames(r.Context())
		for _, host := range h.hosts.dir.List() {
			// What Brine read last; opening the palette asks no host.
			if last := h.hosts.engines.lastContainers(host); host.Connected && host.Refused == "" && last.Read {
				add(host.ID, names[host.ID], "/hosts/"+host.ID+"/containers/", last.Rows)
			} else {
				out.Unavailable = append(out.Unavailable, "containers on "+names[host.ID])
			}
		}
	}

	if h.store == nil {
		out.Unavailable = append(out.Unavailable, "stacks")
	} else if stacks, err := h.store.List(); err != nil {
		out.Unavailable = append(out.Unavailable, "stacks")
	} else {
		sort.Slice(stacks, func(i, j int) bool { return stacks[i].Name < stacks[j].Name })
		for _, s := range stacks[:min(len(stacks), paletteLimit)] {
			state := "unavailable"
			if on, ok := counts[cmp.Or(s.Host, localGroupID)]; ok {
				switch n := on[s.Name]; {
				case n.total == 0:
					state = "none observed"
				case n.running == n.total:
					state = "running"
				case n.running > 0:
					state = "mixed"
				default:
					state = "not running"
				}
			}
			out.Stacks = append(out.Stacks, paletteStack{Name: s.Name, State: state, Href: "/stacks/" + url.PathEscape(s.Name)})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}

// ownerPage reports whether a palette entry is for a page only an owner opens.
func ownerPage(href string) bool {
	if href == "/settings/live-updates" || href == "/settings/logs" || href == "/settings/tokens" {
		return false
	}
	return href == "/stacks/new" || href == "/repositories" || href == "/recipes" || href == "/variables" || strings.HasPrefix(href, "/settings/")
}
