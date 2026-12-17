package web

import "net/http"

type dashboardData struct {
	pageData
	Stats                 dashboardStats
	Attention             []attentionItem
	AttentionLimit        int
	Summary               attentionSummary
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

// AttentionMore is how many queue items the panel leaves for the full list.
func (d dashboardData) AttentionMore() int {
	if n := len(d.Attention) - d.AttentionLimit; n > 0 {
		return n
	}
	return 0
}

// attentionPanelLimit is how many items the dashboard shows before "show all".
const attentionPanelLimit = 6

func (h *Handler) dashboard(w http.ResponseWriter, r *http.Request) {
	snap := h.readAttention(r)
	in := snap.Input
	data := dashboardData{
		pageData:              pageData{Page: "dashboard"},
		Attention:             snap.Items,
		AttentionLimit:        attentionPanelLimit,
		Summary:               summarizeAttention(snap.Items),
		Recent:                snap.Recent,
		StacksUnavailable:     in.StacksUnavailable,
		ContainersUnavailable: in.ContainersUnavailable,
		ImagesUnavailable:     in.ImagesUnavailable,
		Stats:                 dashboardStats{Stacks: len(snap.Stacks), Containers: len(snap.Containers), Images: len(snap.Images)},
	}
	for _, c := range snap.Containers {
		if c.State == "running" {
			data.Stats.Running++
		}
	}
	data.HostsOn = h.fleetOn(r)
	h.render(w, r, "dashboard.html", &data)
}
