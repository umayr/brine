package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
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
	Href  string `json:"href"`
}

type paletteResponse struct {
	Pages      []palettePage      `json:"pages"`
	Stacks     []paletteStack     `json:"stacks"`
	Containers []paletteContainer `json:"containers"`
	// Unavailable names the lists that could not be read ("stacks", "containers").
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
		palettePage{"Appearance", "/settings", "Settings", nil},
		palettePage{"Live Updates", "/settings/live-updates", "Settings", nil},
		palettePage{"Log settings", "/settings/logs", "Settings", nil},
		palettePage{"General", "/settings/general", "Settings", nil},
		palettePage{"API tokens", "/settings/tokens", "Settings", nil},
		palettePage{"Agents", "/settings/agents", "Settings", nil},
		palettePage{"Secrets", "/settings/secrets", "Settings", nil},
		palettePage{"Source History", "/settings/source-history", "Settings", nil},
		palettePage{"Metrics History", "/settings/metrics-history", "Settings", nil},
		palettePage{"Alerts", "/settings/alerts", "Settings", nil},
		palettePage{"Webhooks", "/settings/webhooks", "Settings", nil},
		palettePage{"Audit log", "/settings/audit", "Settings", nil},
		palettePage{"Backup", "/settings/backup", "Settings", nil},
		palettePage{"Variables", "/variables", "Settings", nil},
	)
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
	if h.auth.OIDCEnabled() {
		pages = append(pages, palettePage{"People", "/settings/people", "Settings", nil})
	}
	return pages
}

// palette serves the command palette's data. It reads only: stack names from the
// store and container names from the engine listing. Either source failing marks
// that list unavailable instead of failing the request.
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

	var containersErr error
	type count struct{ running, total int }
	counts := map[string]*count{}
	if h.agent != nil {
		containers, err := h.agent.Engine().ListContainers(r.Context())
		containersErr = err
		if err == nil {
			for _, c := range containers {
				if c.Stack != "" {
					n := counts[c.Stack]
					if n == nil {
						n = &count{}
						counts[c.Stack] = n
					}
					n.total++
					if c.State == "running" {
						n.running++
					}
				}
				if len(out.Containers) < paletteLimit {
					out.Containers = append(out.Containers, paletteContainer{Name: c.Name, Stack: c.Stack, Href: "/containers/" + url.PathEscape(c.ID)})
				}
			}
		}
	}
	if h.agent == nil || containersErr != nil {
		out.Unavailable = append(out.Unavailable, "containers")
	}

	if h.store == nil {
		out.Unavailable = append(out.Unavailable, "stacks")
	} else if stacks, err := h.store.List(); err != nil {
		out.Unavailable = append(out.Unavailable, "stacks")
	} else {
		sort.Slice(stacks, func(i, j int) bool { return stacks[i].Name < stacks[j].Name })
		for _, s := range stacks {
			if len(out.Stacks) >= paletteLimit {
				break
			}
			state := "unavailable"
			if h.agent != nil && containersErr == nil {
				switch n := counts[s.Name]; {
				case n == nil || n.total == 0:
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
