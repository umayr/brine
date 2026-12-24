package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/umayr/brine/internal/hostdeploy"
)

// DiskUsage reads what takes up a host's disk and removes unused images.
type DiskUsage interface {
	DiskUsage(ctx context.Context, host string) (*hostdeploy.DiskUsage, error)
	RemoveImages(ctx context.Context, host string, reviewed time.Time, chosen []hostdeploy.ImageChoice) (*hostdeploy.Removal, error)
}

// SetDiskUsage is startup-only.
func (s *Startup) SetDiskUsage(d DiskUsage) { s.ih.disk = d }

// diskHost is the host a request names with ?host=, this machine without one.
func (h *imageHandler) diskHost(w http.ResponseWriter, r *http.Request) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	rm, ok := h.hosts.pairedHost(w, r)
	if !ok {
		return "", false
	}
	if h.disk == nil {
		writeError(w, http.StatusServiceUnavailable, "Disk usage needs Brine's own agent, which is not running")
		return "", false
	}
	if rm != nil {
		return rm.host.ID, true
	}
	return hostdeploy.LocalHost, true
}

// diskFailure answers a request the host did not serve. The error itself is not
// sent.
func diskFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, hostdeploy.ErrImageSelection):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, hostdeploy.ErrReadOnlyHost):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, hostdeploy.ErrDiskUnsupported):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusBadGateway, "The host did not answer; its disk usage is unknown and nothing was removed")
	}
}

func (h *imageHandler) diskUsage(w http.ResponseWriter, r *http.Request) {
	host, ok := h.diskHost(w, r)
	if !ok {
		return
	}
	usage, err := h.disk.DiskUsage(r.Context(), host)
	if err != nil {
		diskFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, usage)
}

// removeUnused removes images chosen from an answer of diskUsage.
func (h *imageHandler) removeUnused(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ReviewedAt time.Time                `json:"reviewed_at"`
		Images     []hostdeploy.ImageChoice `json:"images"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "reviewed_at and images are required")
		return
	}
	host, ok := h.diskHost(w, r)
	if !ok {
		return
	}
	removal, err := h.disk.RemoveImages(r.Context(), host, req.ReviewedAt, req.Images)
	switch {
	case removal != nil:
		writeJSON(w, http.StatusOK, removal)
	default:
		diskFailure(w, err)
	}
}
