package web

import (
	"net/http"
	"strings"
	"sync"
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
	HostsOn bool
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

// attentionHosts reads the paired hosts' containers once, for a Dashboard or
// Attention page someone opened, and answers the queue built with them. A
// read newer than attentionReread is used as it is, and a read already
// running is shared. It is never polled: the answer does not ask again.
func (h *Handler) attentionHosts(w http.ResponseWriter, r *http.Request) {
	if !h.hostsReadAllowed(w, r) {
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
	q := queueOf(h.readAttention(r), view)
	q.Reread = false
	h.renderPartial(w, r, "attention-queue", q)
}

func (h *Handler) dashboard(w http.ResponseWriter, r *http.Request) {
	snap := h.readAttention(r)
	in := snap.Input
	data := dashboardData{
		pageData:              pageData{Page: "dashboard"},
		Queue:                 queueOf(snap, "dashboard"),
		Recent:                snap.Recent,
		StacksUnavailable:     in.StacksUnavailable,
		ContainersUnavailable: in.ContainersUnavailable,
		ImagesUnavailable:     in.ImagesUnavailable,
		Stats:                 dashboardStats{Stacks: len(snap.Stacks) + len(in.Unreadable), Containers: len(snap.Containers), Images: len(snap.Images)},
	}
	for _, c := range snap.Containers {
		if c.State == "running" {
			data.Stats.Running++
		}
	}
	data.HostsOn = h.fleetOn(r)
	h.render(w, r, "dashboard.html", &data)
}
