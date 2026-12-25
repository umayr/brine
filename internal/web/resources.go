package web

import (
	"net/http"

	"github.com/umayr/brine/internal/engine"
)

type resourceInventoryData struct {
	pageData
	Inventory engine.ResourceInventory
	// Net is Inventory's networks with what may be done to them.
	Net *networkList
	// Groups is empty unless hosts are paired; the page is then the plain one.
	Groups      []hostGroup
	HostChoices []scopeChoice
}

func (h *objectPages) resourceInventory(w http.ResponseWriter, r *http.Request) {
	// Do not cache observations about live engine resources or their usage.
	w.Header().Set("Cache-Control", "no-store")
	data := &resourceInventoryData{pageData: h.head(r, "resources")}
	if h.groupsOn(r) {
		groups, choices, ok := h.containers.groupsPage(w, r, kindResources)
		if !ok {
			return
		}
		data.Groups, data.HostChoices = groups, choices
		h.render(w, "resources/index.html", data)
		return
	}
	if reader, ok := h.Agent.Engine().(engine.ResourceInventoryReader); ok {
		data.Inventory = reader.ReadResourceInventory(r.Context())
	}
	data.Net = h.localNetworks(r, &data.Inventory)
	h.render(w, "resources/index.html", data)
}
