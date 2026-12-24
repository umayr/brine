package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

// What takes up a host's disk. The engine's call for it is slow, so it is made
// only when a person opens or refreshes the view, never on a timer.

type diskPageData struct {
	pageData
	HostID      string
	HostChoices []scopeChoice
	Crumbs      []Crumb
}

type diskUsageData struct {
	may
	HostID, HostName string
	// Problem says why there are no numbers, or why nothing was sent.
	Problem string
	Usage   *hostdeploy.DiskUsage
	// Ours and Others are what can be removed; the second is not chosen unasked.
	Ours, Others []hostdeploy.UnusedImage
	// Removal is what was just done, and Last the record of the one before.
	Removal, Last *hostdeploy.Removal
}

// diskHost is the host a disk request names, this machine when it names none.
// It reports false once it has answered.
func (h *Handler) diskHost(w http.ResponseWriter, r *http.Request, id string) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if id == "" || id == hostdeploy.LocalHost {
		return hostdeploy.LocalHost, true
	}
	if !h.hostsReadAllowed(w, r) {
		return "", false
	}
	if _, ok := h.hosts.dir.Get(id); !ok {
		http.Error(w, "Host not found", http.StatusNotFound)
		return "", false
	}
	return id, true
}

func (h *Handler) diskPage(w http.ResponseWriter, r *http.Request) {
	id, ok := h.diskHost(w, r, r.URL.Query().Get("host"))
	if !ok {
		return
	}
	data := &diskPageData{pageData: pageData{Page: "images"}, HostID: id}
	images := pageData{Scope: hostScope{ID: r.URL.Query().Get("host")}}.At("/images")
	data.Crumbs = []Crumb{{Label: "Images", Href: images}, {Label: "Disk usage"}}
	if h.groupsOn(r) {
		names := h.hostNames(r.Context())
		data.HostChoices = []scopeChoice{{ID: hostdeploy.LocalHost, Name: names[hostdeploy.LocalHost], Selected: id == hostdeploy.LocalHost}}
		for _, host := range h.hosts.dir.List() {
			data.HostChoices = append(data.HostChoices, scopeChoice{ID: host.ID, Name: names[host.ID], Selected: id == host.ID})
		}
	}
	h.render(w, r, "images/disk.html", data)
}

func (h *Handler) diskData(r *http.Request, id string) *diskUsageData {
	data := &diskUsageData{may: mayOf(r), HostID: id, HostName: h.hostNames(r.Context())[id]}
	if h.hostDeploy == nil {
		data.Problem = "Disk usage needs Brine's own agent, which is not running."
		return data
	}
	last, err := h.hostDeploy.Store.LastRemoval(id)
	if err != nil {
		data.Problem = "The record of earlier removals cannot be read."
	}
	data.Last = last
	return data
}

// diskProblem words why a host gave no answer. The error itself is not shown.
func diskProblem(ctx context.Context, name string, err error) string {
	switch {
	case errors.Is(err, hostdeploy.ErrDiskUnsupported):
		return name + "'s agent is older and cannot report disk usage. Update the agent."
	case errors.Is(err, hosts.ErrNotConnected):
		return name + " is not connected, so its disk usage is unknown."
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return name + " did not answer in time, so its disk usage is unknown."
	}
	return name + " could not report its disk usage, so it is unknown."
}

func (h *Handler) diskRead(r *http.Request, data *diskUsageData) {
	usage, err := h.hostDeploy.DiskUsage(r.Context(), data.HostID)
	if err != nil {
		data.Problem = diskProblem(r.Context(), data.HostName, err)
		return
	}
	data.Usage = usage
	data.Ours, data.Others = usage.Removable()
}

func (h *Handler) diskUsage(w http.ResponseWriter, r *http.Request) {
	id, ok := h.diskHost(w, r, r.URL.Query().Get("host"))
	if !ok {
		return
	}
	data := h.diskData(r, id)
	if h.hostDeploy != nil {
		h.diskRead(r, data)
	}
	h.renderPartial(w, r, "disk-usage", data)
}

// diskRemove removes the images chosen in a review. The role table lets only the
// owner reach it, as deleting a stack.
func (h *Handler) diskRemove(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	id, ok := h.diskHost(w, r, r.PostForm.Get("host"))
	if !ok {
		return
	}
	data := h.diskData(r, id)
	if h.hostDeploy == nil {
		h.renderPartial(w, r, "disk-usage", data)
		return
	}
	reviewed, _ := time.Parse(time.RFC3339Nano, r.PostForm.Get("reviewed_at"))
	var chosen []hostdeploy.ImageChoice
	for _, image := range r.PostForm["image"] {
		chosen = append(chosen, hostdeploy.ImageChoice{ID: image, Names: r.PostForm["name:"+image]})
	}
	removal, err := h.hostDeploy.RemoveImages(r.Context(), id, reviewed, chosen)
	data.Removal = removal
	switch {
	case errors.Is(err, hostdeploy.ErrImageSelection):
		data.Problem = "Choose at least one image, and no more than 500."
	case errors.Is(err, hostdeploy.ErrReadOnlyHost):
		data.Problem = textReadOnly(data.HostName)
	case err != nil && removal != nil:
		data.Problem = "The images were handled, but the record of it could not be saved."
	case err != nil:
		data.Problem = "Nothing was removed. " + diskProblem(r.Context(), data.HostName, err)
	}
	h.renderPartial(w, r, "disk-usage", data)
}
