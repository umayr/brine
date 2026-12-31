package web

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
)

// The host filter is ?host=<id>, "local" for Brine's own machine. The
// Dashboard, Stacks, Containers and Hosts pages honour it, and their links to
// each other keep it.

type scopeChoice struct {
	ID, Name       string
	Here, Selected bool
}

// hostScope is the filter of one request. Choices is empty with one host, where
// there is nothing to filter and ID is always empty.
type hostScope struct {
	ID, Name string
	Choices  []scopeChoice
}

// Covers is whether something on this host is shown.
func (s hostScope) Covers(id string) bool { return s.ID == "" || s.ID == id }

// scopeOf reads the filter. known is false for a host that is not paired, or
// that this account may not see.
func (h *Handler) scopeOf(r *http.Request) (s hostScope, known bool) {
	want := r.URL.Query().Get("host")
	if !h.fleetOn(r) {
		return s, want == "" || want == localGroupID
	}
	names := h.hostNames(r.Context())
	// A held person chooses among the hosts their stacks are on; another is not
	// there.
	held := auth.Held(r.Context())
	var theirs map[string]map[string]bool
	if held {
		theirs = h.theirNames(r.Context())
	}
	s.Choices = []scopeChoice{{Name: "All hosts"}}
	if !held || theirs[localGroupID] != nil {
		s.Choices = append(s.Choices, scopeChoice{ID: localGroupID, Name: names[localGroupID], Here: h.marksHere()})
	}
	for _, host := range h.fleet.dir.List() {
		if held && theirs[host.ID] == nil {
			continue
		}
		s.Choices = append(s.Choices, scopeChoice{ID: host.ID, Name: names[host.ID]})
	}
	for i := range s.Choices {
		if s.Choices[i].ID == want {
			s.Choices[i].Selected, known = true, true
			if want != "" {
				s.ID, s.Name = want, s.Choices[i].Name
			}
		}
	}
	return s, known
}

// scoped is the filter of a page or fragment, or an answer that says the host
// is not there: an unknown host never gives an empty list that looks fine.
func (h *Handler) scoped(w http.ResponseWriter, r *http.Request) (hostScope, bool) {
	s, known := h.scopeOf(r)
	if known {
		return s, true
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Header.Get("HX-Request") != "" || strings.HasPrefix(r.URL.Path, "/web/") {
		http.Error(w, "Host not found", http.StatusNotFound)
		return s, false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	h.render(w, "refused.html", h.missingHost(r, missingHostPage(r.URL.Path), r.URL.Path))
	return s, false
}

// Section is the menu entry of the page: "resources" for each of its tabs.
func (p pageData) Section() string {
	section, _, _ := strings.Cut(p.Page, "/")
	return section
}

func missingHostPage(path string) string {
	if page := strings.TrimPrefix(path, "/"); page != "" {
		return page
	}
	return "dashboard"
}

// missingHost says that a host is not paired; back is the page without it.
func (h *Handler) missingHost(r *http.Request, page, back string) *refusedData {
	return &refusedData{pageData: h.head(r, page), Title: "Host not found", Why: "It was never added, or was removed.", Back: back, BackTo: "All hosts"}
}

// At is a link to one of the filtered pages that keeps the filter.
func (p pageData) At(path string) string {
	if p.Scope.ID == "" {
		return path
	}
	return path + "?host=" + url.QueryEscape(p.Scope.ID)
}

// Scoped is this page filtered to the host id, or unfiltered with "".
func (p pageData) Scoped(id string) string {
	path := "/"
	if p.Page != "dashboard" {
		path += p.Page
	}
	if id == "" {
		return path
	}
	return path + "?host=" + url.QueryEscape(id)
}

// ShowsEngine is whether a word about Brine's own engine is about what the
// page shows: no other host is shown beside it.
func (p pageData) ShowsEngine() bool {
	return len(p.Scope.Choices) == 0 || p.Scope.ID == hostdeploy.LocalHost
}
