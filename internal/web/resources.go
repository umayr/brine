package web

import (
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

// The lists of the Resources page that resourceList serves; images have their own.
const (
	listNetworks = "networks"
	listVolumes  = "volumes"
)

type resourceListData struct {
	pageData
	List, Title string
	// Net is this machine's networks and volumes, with what may be done to them.
	Net *networkList
	// Groups is empty unless hosts are paired; the page is then the plain one.
	Groups []hostGroup
}

// resources opens the first tab, keeping the host filter.
func (h *objectPages) resources(w http.ResponseWriter, r *http.Request) {
	to := "/resources/images"
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (h *objectPages) networkPage(w http.ResponseWriter, r *http.Request) {
	h.resourceList(w, r, listNetworks)
}

func (h *objectPages) volumePage(w http.ResponseWriter, r *http.Request) {
	h.resourceList(w, r, listVolumes)
}

func (h *objectPages) resourceList(w http.ResponseWriter, r *http.Request, list string) {
	// Do not cache observations about live engine resources or their usage.
	w.Header().Set("Cache-Control", "no-store")
	data := &resourceListData{pageData: h.head(r, "resources/"+list), List: list, Title: strings.ToUpper(list[:1]) + list[1:]}
	if h.fleetOn(r) {
		groups, ok := h.containers.groupsPage(w, r, kindResources)
		if !ok {
			return
		}
		for i := range groups {
			groups[i].List = list
		}
		data.Groups = groups
		h.render(w, "resources/index.html", data)
		return
	}
	// A read that fails leaves no list, which is said to be not readable.
	var inventory engine.ResourceInventory
	if val, err := h.engines.Read(r.Context(), hostdeploy.LocalHost, kindResources); err == nil {
		inventory = val.(engine.ResourceInventory)
	}
	data.Net = h.localNetworks(r, &inventory, false)
	h.render(w, "resources/index.html", data)
}
