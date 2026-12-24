package web

import (
	"cmp"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

type dashboardData struct {
	pageData
	Stats                 dashboardStats
	Queue                 attentionQueue
	Recent                []recentAttempt
	StacksUnavailable     bool
	ContainersUnavailable bool
	ImagesUnavailable     bool
	// HostsOn is whether the owner sees paired hosts, whose counts load apart.
	// LocalShown is whether the filter covers Brine's own host.
	HostsOn, LocalShown bool
	// LocalName is what Brine's own machine is called.
	LocalName string
	// Load is the CPU, memory and engine disk of each host shown.
	Load []hostView
}

type dashboardStats struct {
	Stacks     int
	Containers int
	Running    int
	Images     int
}

// attentionPanelLimit is how many items the dashboard shows before "show all".
const attentionPanelLimit = 6

// attentionQueue is the queue as the Dashboard (View "dashboard", the first
// attentionPanelLimit items) or the Attention page ("page", all) shows it.
type attentionQueue struct {
	View        string
	Items       []attentionItem
	Summary     attentionSummary
	Limit, More int
	// NotRead names the paired hosts whose containers were not read, as
	// "alpha and beta". Reread asks the page to read them once, now.
	NotRead string
	Reread  bool
	// Host is the host filter, or "".
	Host string
}

func queueOf(snap attentionSnapshot, view string) attentionQueue {
	q := attentionQueue{View: view, Items: snap.Items, Summary: summarizeAttention(snap.Items), NotRead: andWords(snap.NotRead), Reread: snap.Reread}
	if view == "dashboard" {
		q.Limit = attentionPanelLimit
		q.More = max(len(q.Items)-q.Limit, 0)
	}
	return q
}

// andWords is "a", "a and b" or "a, b and c".
func andWords(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// attentionOn keeps the items of one host, and those that belong to no host,
// such as Brine's own backup. An item whose host is not known is kept: hiding
// it could make a problem look like none.
func attentionOn(items []attentionItem, scope hostScope, stacks []*store.Stack) []attentionItem {
	if scope.ID == "" {
		return items
	}
	of := map[string]string{}
	for _, s := range stacks {
		of[stackHref(s.Name)] = cmp.Or(s.Host, hostdeploy.LocalHost)
	}
	return slices.DeleteFunc(slices.Clone(items), func(item attentionItem) bool {
		u, err := url.Parse(item.Href)
		if err != nil {
			return false
		}
		id := ""
		parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
		switch {
		case parts[0] == "stacks" && len(parts) > 1:
			id = of["/stacks/"+parts[1]]
		case parts[0] == "hosts" && len(parts) > 1:
			id = parts[1]
		case parts[0] == "containers" && len(parts) > 1:
			id = hostdeploy.LocalHost
		case parts[0] == "containers":
			id = u.Query().Get("host")
		}
		return id != "" && !scope.Covers(id)
	})
}

// scopedQueue is the queue of the hosts the filter covers.
func (h *Handler) scopedQueue(snap attentionSnapshot, scope hostScope, view string) attentionQueue {
	snap.Items = attentionOn(snap.Items, scope, snap.Stacks)
	if scope.ID != "" {
		snap.NotRead = slices.DeleteFunc(slices.Clone(snap.NotRead), func(name string) bool { return name != scope.Name })
		snap.Reread = snap.Reread && scope.ID != hostdeploy.LocalHost
	}
	q := queueOf(snap, view)
	q.Host = scope.ID
	return q
}

// attentionHosts reads the paired hosts' containers once, for a Dashboard or
// Attention page someone opened, and answers the queue built with them. A
// read newer than attentionReread is used as it is, and a read already
// running is shared. It is never polled: the answer does not ask again.
func (h *Handler) attentionHosts(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
		return
	}
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	var wg sync.WaitGroup
	for _, host := range h.hosts.dir.List() {
		if host.Refused != "" || !host.Connected || (host.Description != nil && host.Description.GetEngine().GetId() == "") {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = h.hosts.engines.readWithin(r.Context(), host.ID, kindContainers, attentionReread)
		}()
	}
	wg.Wait()
	view := "page"
	if r.URL.Query().Get("view") == "dashboard" {
		view = "dashboard"
	}
	q := h.scopedQueue(h.readAttention(r), scope, view)
	q.Reread = false
	h.renderPartial(w, r, "attention-queue", q)
}

func (h *Handler) dashboard(w http.ResponseWriter, r *http.Request) {
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	snap := h.readAttention(r)
	in := snap.Input
	stacks := len(in.Unreadable)
	hostOf := map[string]string{}
	for _, s := range snap.Stacks {
		hostOf[s.Name] = cmp.Or(s.Host, hostdeploy.LocalHost)
		if scope.Covers(hostOf[s.Name]) {
			stacks++
		}
	}
	data := dashboardData{
		pageData:              pageData{Page: "dashboard"},
		Queue:                 h.scopedQueue(snap, scope, "dashboard"),
		Recent:                slices.DeleteFunc(slices.Clone(snap.Recent), func(a recentAttempt) bool { host := hostOf[a.Stack]; return host != "" && !scope.Covers(host) }),
		StacksUnavailable:     in.StacksUnavailable,
		ContainersUnavailable: in.ContainersUnavailable,
		ImagesUnavailable:     in.ImagesUnavailable,
		LocalShown:            scope.Covers(hostdeploy.LocalHost),
		LocalName:             h.machineName(r.Context()),
		Stats:                 dashboardStats{Stacks: stacks, Containers: len(snap.Containers), Images: len(snap.Images)},
	}
	for _, c := range snap.Containers {
		if c.State == "running" {
			data.Stats.Running++
		}
	}
	data.HostsOn = h.fleetOn(r) && scope.ID != hostdeploy.LocalHost
	data.Load = h.hostRows(r, scope, h.liveAllowed(r))
	h.render(w, r, "dashboard.html", &data)
}

// liveAllowed is whether r may be sent hosts' metrics, as the stream decides.
func (h *Handler) liveAllowed(r *http.Request) bool {
	return h.auth != nil && h.auth.Enabled() && auth.IsAccount(r)
}

// dashboardLoad is the Dashboard's host rows alone, which the page reads again
// while it is visible.
func (h *Handler) dashboardLoad(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, ok := h.scoped(w, r)
	if !ok {
		return
	}
	h.renderPartial(w, r, "dashboard-load", h.hostRows(r, scope, h.liveAllowed(r)))
}
