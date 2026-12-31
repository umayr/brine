package web

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
)

// paletteLimit bounds each list so a very large inventory cannot bloat the payload.
const paletteLimit = 200

type palettePage struct {
	Label string   `json:"label"`
	Href  string   `json:"href"`
	Group string   `json:"group"`          // "page", "settings" or "host"
	Keys  []string `json:"keys,omitempty"` // "g" chord, e.g. ["g","s"]
	Also  string   `json:"also,omitempty"` // other words it is found by
}

type paletteStack struct {
	Name string `json:"name"`
	Href string `json:"href"`
	Also string `json:"also,omitempty"` // its services and addresses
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
	// Actions are what this person may run by typing it, each by pressing the
	// button of the page it belongs to, which makes its own checks.
	Actions []string `json:"actions"`
}

// palettePages is the fixed navigation catalogue.
func (h *homePages) palettePages() []palettePage {
	pages := []palettePage{
		{Label: "Dashboard", Href: "/", Group: "page", Keys: []string{"g", "d"}},
		{Label: "Stacks", Href: "/stacks", Group: "page", Keys: []string{"g", "s"}},
		{Label: "Containers", Href: "/containers", Group: "page", Keys: []string{"g", "c"}},
		{Label: "Images", Href: "/resources/images", Group: "page", Keys: []string{"g", "i"}, Also: "resources"},
		{Label: "Networks", Href: "/resources/networks", Group: "page", Also: "resources"},
		{Label: "Volumes", Href: "/resources/volumes", Group: "page", Also: "resources"},
		{Label: "Hosts", Href: hostsPath, Group: "page", Keys: []string{"g", "h"}},
	}
	// Activity needs an interactive session, so it is offered only when sign-in is on.
	if h.Auth.Enabled() {
		pages = append(pages, palettePage{Label: "Activity", Href: "/activity", Group: "page", Keys: []string{"g", "y"}})
	}
	pages = append(pages,
		palettePage{Label: "New stack", Href: "/stacks/new", Group: "page", Also: "app catalog compose"},
		palettePage{Label: "Repositories", Href: "/repositories", Group: "page"},
		palettePage{Label: "Building blocks", Href: "/recipes", Group: "page", Also: "recipes snippets"},
		palettePage{Label: "Runs", Href: "/runs", Group: "page"},
		palettePage{Label: "Settings", Href: "/settings", Group: "settings", Keys: []string{"g", ","}},
	)
	also := map[string]string{"/settings": "theme dark light accent", "/settings/registries": "registry login password", "/settings/tokens": "api key"}
	for _, group := range settingsMenu("", true, false).Groups {
		for _, page := range group.Pages {
			pages = append(pages, palettePage{Label: page.Label, Href: page.Href, Group: "settings", Also: also[page.Href]})
		}
	}
	return pages
}

// paletteActions are the actions offered to the request's person.
func (h *homePages) paletteActions(r *http.Request) []string {
	actions := []string{"logs"}
	may := mayOf(r)
	if may.CanRun() {
		actions = append(actions, "plan", "update", "restart", "stop", "start", "down", "emergency stop")
	}
	if may.CanOwn() {
		actions = append(actions, "teardown", "delete")
		if h.fleet != nil && auth.IsAccount(r) && h.hosts.pairingOffReason() == "" {
			actions = append(actions, "pair")
		}
	}
	return actions
}

// palette serves the command palette's data: names and apps' addresses. It reads stack names from
// the store and containers from this machine, read now, and from what Brine read
// last of each paired host. A source that fails marks its list unavailable instead of
// failing the request.
func (h *homePages) palette(w http.ResponseWriter, r *http.Request) {
	out := paletteResponse{
		Pages:       h.palettePages(),
		Stacks:      []paletteStack{},
		Containers:  []paletteContainer{},
		Unavailable: []string{},
		Actions:     h.paletteActions(r),
	}
	if h.fleetOn(r) {
		out.Pages = append(out.Pages, h.hosts.hostPalette(r.Context())...)
	}
	// A held person finds the pages open to them, their stacks and the
	// containers of those, which lead to their stack's page.
	held := auth.Held(r.Context())
	var theirs map[string]map[string]bool
	if held {
		theirs = h.theirNames(r.Context())
		out.Pages = slices.DeleteFunc(out.Pages, func(p palettePage) bool { return !auth.Opens(r.Context(), p.Href) })
	}
	if !mayOf(r).CanOwn() {
		out.Pages = slices.DeleteFunc(out.Pages, func(p palettePage) bool {
			return ownerPage(p.Href)
		})
	}

	observed := map[string][]engine.ContainerInfo{}
	add := func(on, host, href string, rows []engine.ContainerInfo) {
		at := cmp.Or(on, hostdeploy.LocalHost)
		if held {
			rows = theirContainers(theirs[at], rows)
		}
		for stack, list := range byStack(rows) {
			observed[on+"/"+stack] = append(observed[on+"/"+stack], list...)
		}
		for _, c := range rows[:min(len(rows), paletteLimit-len(out.Containers))] {
			leads := href + url.PathEscape(c.ID)
			if held {
				leads = stackHref(h.atOf(at, cmp.Or(c.Stack, c.Labels["dill.job-stack"])))
			}
			out.Containers = append(out.Containers, paletteContainer{Name: c.Name, Stack: c.Stack, Host: host, Href: leads})
		}
	}
	if !held || theirs[hostdeploy.LocalHost] != nil {
		if here, _ := h.engines.ReadContainers(r.Context(), hostdeploy.LocalHost); here.State == fleet.Known {
			add("", "", "/containers/", here.Containers)
		} else {
			out.Unavailable = append(out.Unavailable, "containers")
		}
	}
	if h.fleetOn(r) {
		names := h.hostNames(r.Context())
		for _, host := range h.fleet.dir.List() {
			if held && theirs[host.ID] == nil {
				continue
			}
			// What Brine read last; opening the palette asks no host.
			if last := h.engines.Containers(host.ID); host.Connected && host.Refused == "" && last.State == fleet.Known {
				add(host.ID, names[host.ID], "/hosts/"+host.ID+"/containers/", last.Containers)
			} else {
				out.Unavailable = append(out.Unavailable, "containers on "+names[host.ID])
			}
		}
	}

	if stacks, err := h.Stacks.List(); err != nil {
		out.Unavailable = append(out.Unavailable, "stacks")
	} else {
		if held {
			stacks = theirStacks(r.Context(), stacks)
		}
		sort.Slice(stacks, func(i, j int) bool { return stacks[i].Name < stacks[j].Name })
		for _, s := range stacks[:min(len(stacks), paletteLimit)] {
			containers := deploys.ServiceContainers(s.Name, observed[s.Host+"/"+s.Name])
			words := serviceNames(s.Name, containers)
			address := addressOf(s.Name, containers)
			words = append(words, cmp.Or(address.Text, address.Port))
			for _, app := range address.Apps {
				words = append(words, app.Text)
			}
			out.Stacks = append(out.Stacks, paletteStack{Name: h.label(s), Href: stackHref(h.at(s)), Also: strings.TrimSpace(strings.Join(words, " "))})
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
