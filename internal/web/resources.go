package web

import (
	"net/http"

	"github.com/umayr/brine/internal/engine"
)

type resourceInventoryData struct {
	pageData
	Inventory engine.ResourceInventory
}

func (h *Handler) resourceInventory(w http.ResponseWriter, r *http.Request) {
	// Do not cache observations about live engine resources or their usage.
	w.Header().Set("Cache-Control", "no-store")
	data := &resourceInventoryData{pageData: pageData{Page: "resources"}}
	if h.agent != nil {
		if reader, ok := h.agent.Engine().(engine.ResourceInventoryReader); ok {
			data.Inventory = reader.ReadResourceInventory(r.Context())
		}
	}
	h.render(w, r, "resources/index.html", data)
}
