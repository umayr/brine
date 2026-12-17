package web

import (
	"errors"
	"net/http"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
)

// pullRefusal is why a host cannot be pulled to, as the dialog's select says it.
func pullRefusal(host hosts.Host) string {
	switch a := accessOf(host); {
	case !host.Connected:
		return "not connected"
	case a.ReadOnly:
		return "read-only agent"
	case !a.Known:
		return "access unknown"
	}
	return ""
}

// pullHosts is the Host select: this host, then the paired hosts by name.
func (h *Handler) pullHosts(want string) []pullHost {
	out := []pullHost{{ID: localGroupID, Name: "This host"}}
	for _, host := range h.hosts.dir.List() {
		out = append(out, pullHost{ID: host.ID, Name: host.Name, Why: pullRefusal(host), Selected: want == host.ID})
	}
	picked := false
	for _, p := range out {
		picked = picked || (p.Selected && p.Why == "")
	}
	if !picked {
		out[0].Selected = true
		for i := 1; i < len(out); i++ {
			out[i].Selected = false
		}
	}
	return out
}

// alertRefuse answers a pull with the dialog's own notice and a status, so that
// a refusal is one and the dialog still shows why.
func (h *Handler) alertRefuse(w http.ResponseWriter, status int, kind, msg string) {
	w.Header().Set("X-Brine-Alert", "1")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	h.renderAlert(w, kind, msg)
}

// hostImagePull pulls an image on a paired host. Only an owner's browser session
// may. The page's idea of the host's access is a shortcut; the agent decides. A
// pull whose stream breaks has an unknown result: it is never retried here.
func (h *Handler) hostImagePull(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.hosts == nil {
		http.NotFound(w, r)
		return
	}
	if !auth.CookieAuthenticated(r) || !auth.IsOwner(r) {
		http.Error(w, "Pulling an image needs the owner signed in with a browser session.", http.StatusForbidden)
		return
	}
	host, ok := h.hosts.dir.Get(chi.URLParam(r, "host"))
	if !ok {
		http.Error(w, "Host not found", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 24*1024)
	if err := r.ParseForm(); err != nil {
		h.alertRefuse(w, http.StatusBadRequest, "error", "Invalid image pull form. Check the reference and try again.")
		return
	}
	ref := strings.TrimSpace(r.PostForm.Get("ref"))
	if ref == "" || len(r.PostForm["ref"]) != 1 {
		h.alertRefuse(w, http.StatusBadRequest, "error", "Enter one image reference.")
		return
	}
	for _, f := range []string{"registry", "registry_user", "registry_password"} {
		if r.PostForm.Get(f) != "" || r.URL.Query().Has(f) {
			h.alertRefuse(w, http.StatusBadRequest, "error", "Registry credentials are for this host only. They are not sent to "+host.Name+".")
			return
		}
	}
	if why := changeRefusal(host); why != "" {
		h.alertRefuse(w, http.StatusForbidden, "error", why)
		return
	}
	if !host.Connected {
		h.alertRefuse(w, http.StatusServiceUnavailable, "error", host.Name+" is disconnected. Nothing was sent.")
		return
	}
	rc, err := h.hosts.engines.Engine(host.ID).PullImage(r.Context(), ref)
	if err != nil {
		unconfirmed := "Image pull on " + host.Name + " could not be confirmed. Read the images again and check them before trying again."
		switch {
		case errors.Is(err, cerrdefs.ErrPermissionDenied):
			h.alertRefuse(w, http.StatusForbidden, "error", textReadOnly(host.Name))
		case errors.Is(err, hostengine.ErrResultUnknown):
			h.renderAlert(w, "warning", unconfirmed)
		case errors.Is(err, cerrdefs.ErrInvalidArgument), errors.Is(err, cerrdefs.ErrNotFound):
			h.renderAlert(w, "error", host.Name+" refused that image reference. Nothing was pulled.")
		case errors.Is(err, cerrdefs.ErrConflict):
			h.renderAlert(w, "error", host.Name+" is already busy with this. Nothing was started.")
		case errors.Is(err, cerrdefs.ErrUnavailable) && !isReadTimeout(err):
			h.renderAlert(w, "error", host.Name+" could not be reached or its engine is not answering. Nothing was started.")
		default:
			h.renderAlert(w, "warning", unconfirmed)
		}
		return
	}
	defer rc.Close()
	reportedError, complete := readImagePullProgress(rc)
	switch {
	case reportedError:
		h.renderAlert(w, "error", host.Name+" reported an image pull error. Check the image reference before trying again.")
	case complete && r.Context().Err() == nil:
		h.renderAlert(w, "info", host.Name+" finished reporting pull progress without an error. The images are read again below.")
	default:
		h.renderAlert(w, "warning", "Image pull on "+host.Name+" could not be confirmed. The images were read again; check them before trying again.")
	}
}

// hostImageRemove removes one image from a paired host, by ID and without force.
// Same rules as a pull: owner browser session, CSRF, the agent decides.
func (h *Handler) hostImageRemove(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.hosts == nil {
		http.NotFound(w, r)
		return
	}
	if !auth.CookieAuthenticated(r) || !auth.IsOwner(r) {
		http.Error(w, "Removing an image needs the owner signed in with a browser session.", http.StatusForbidden)
		return
	}
	host, ok := h.hosts.dir.Get(chi.URLParam(r, "host"))
	if !ok {
		http.Error(w, "Host not found", http.StatusNotFound)
		return
	}
	if why := changeRefusal(host); why != "" {
		refuse(w, http.StatusForbidden, "Not allowed", why)
		return
	}
	if !host.Connected {
		refuse(w, http.StatusServiceUnavailable, "Not sent", host.Name+" is disconnected. Nothing was sent.")
		return
	}
	err := h.hosts.engines.Engine(host.ID).RemoveImage(r.Context(), chi.URLParam(r, "id"), false)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, cerrdefs.ErrPermissionDenied):
		refuse(w, http.StatusForbidden, "Not allowed", textReadOnly(host.Name))
	case errors.Is(err, cerrdefs.ErrNotFound):
		refuse(w, http.StatusNotFound, "Not found", "That image was not found on "+host.Name+". Nothing was removed.")
	case errors.Is(err, cerrdefs.ErrConflict):
		refuse(w, http.StatusConflict, "In use", "The image is in use or "+host.Name+" is busy with it. Nothing was removed.")
	case errors.Is(err, cerrdefs.ErrInvalidArgument):
		refuse(w, http.StatusBadRequest, "Not removed", host.Name+" refused the request. Nothing was removed.")
	default:
		setNotice(w, hostNotice{Title: "Result unknown", Text: "The result is unknown; the images were read again.", Tone: "warn"})
		w.WriteHeader(http.StatusOK)
	}
}
