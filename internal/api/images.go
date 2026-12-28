package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

type imageHandler struct {
	*API
}

func (h *imageHandler) list(w http.ResponseWriter, r *http.Request) {
	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	if rm != nil {
		h.paired.listImages(w, r, rm)
		return
	}
	images, err := h.readImages(r.Context(), hostdeploy.LocalHost)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Image inventory unavailable; check the local container engine and retry")
		return
	}
	writeJSON(w, http.StatusOK, images)
}

type pullRequest struct {
	Ref string `json:"ref"`
	// Registry credentials are optional and for one pull on a paired host. All
	// three are given or none, and they are never stored, logged or echoed.
	Registry         string `json:"registry,omitempty"`
	RegistryUser     string `json:"registry_user,omitempty"`
	RegistryPassword string `json:"registry_password,omitempty"`
}

// pullCredentials reads a pull's registry credentials, or returns nil when it
// has none. The registry must be the one ref names, as the browser's pull
// requires; the answer names the problem and never a value.
func pullCredentials(ref string, req pullRequest) (*engine.RegistryPullCredentials, string) {
	if req.Registry == "" && req.RegistryUser == "" && req.RegistryPassword == "" {
		return nil, ""
	}
	c := engine.RegistryPullCredentials{Registry: req.Registry, Username: req.RegistryUser, Password: req.RegistryPassword}
	if c.Registry == "" || c.Username == "" || c.Password == "" {
		return nil, "Enter the registry host, username and password or token together. Nothing was sent."
	}
	if !engine.ValidRegistryPull(ref, c) {
		return nil, "The registry host must be written as in the image reference, and Docker Hub is not accepted. Nothing was sent."
	}
	return &c, ""
}

// pull streams pull progress as SSE events.
func (h *imageHandler) pull(w http.ResponseWriter, r *http.Request) {
	var req pullRequest
	if err := decodeJSON(w, r, &req); err != nil || req.Ref == "" {
		writeError(w, http.StatusBadRequest, "ref is required")
		return
	}

	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	creds, refusal := pullCredentials(req.Ref, req)
	if refusal != "" {
		writeError(w, http.StatusBadRequest, refusal)
		return
	}
	if rm != nil {
		h.paired.pullImage(w, r, rm, req.Ref, creds)
		return
	}
	if creds != nil {
		writeError(w, http.StatusBadRequest, "Registry credentials are sent only with a paired host (?host=); a pull on Brine's own host takes none. Nothing was pulled.")
		return
	}
	rc, err := h.Agent.Engine().PullImage(r.Context(), req.Ref)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Image pull unavailable; check the image reference and local container engine")
		return
	}
	defer rc.Close()
	streamPull(w, rc, "Image pull progress stream failed; check the local container engine for the pull outcome.")
}

// streamPull sends the pull's progress as events, then a done event, or a
// stream-error event when the engine reported an error in it, which it does
// inside an answer of 200, or when the progress broke off.
func streamPull(w http.ResponseWriter, rc io.Reader, broken string) {
	failed := false
	err := streamLines(w, rc, func(line []byte) {
		var record struct {
			Error       string
			ErrorDetail json.RawMessage
		}
		failed = failed || json.Unmarshal(line, &record) == nil && (record.Error != "" || record.ErrorDetail != nil)
	})
	switch {
	case failed:
		fmt.Fprint(w, "event: stream-error\ndata: The engine reported an error, such as a refused login or a missing image. The image was not pulled.\n\n")
	case err != nil:
		fmt.Fprintf(w, "event: stream-error\ndata: %s\n\n", broken)
	default:
		fmt.Fprint(w, "event: done\ndata: pull complete\n\n")
	}
}

func (h *imageHandler) remove(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	force := r.URL.Query().Get("force") == "true"
	rm, ok := h.paired.pairedHost(w, r)
	if !ok {
		return
	}
	// An image kept for going back goes only when the caller says so.
	if r.URL.Query().Get("kept") != "true" {
		var list func(context.Context) ([]engine.ImageInfo, error)
		if rm != nil {
			if changeRefused(w, rm) {
				return
			}
			list = rm.engine.ListImages
		} else {
			list = h.Agent.Engine().ListImages
		}
		images, err := list(r.Context())
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "The images could not be read, so whether this one is kept for going back is not known. Nothing was removed")
			return
		}
		if label := engine.RemovesKept(images, id); label != "" {
			writeError(w, http.StatusConflict, engine.KeptRefusal(label)+" Send kept=true to remove it anyway. Nothing was removed")
			return
		}
	}
	if rm != nil {
		h.paired.removeImage(w, r, rm, id, force)
		return
	}
	// A forced removal also takes an image from under a stopped container, which
	// must not happen to one an update set aside for a recovery.
	if force {
		containers, err := h.Agent.Engine().ListContainers(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "The containers could not be read, so the image was not removed")
			return
		}
		if engine.SetAsideUses(containers, id) {
			writeError(w, http.StatusConflict, "A container kept by an update or a take-over uses this image; recover its stack or remove the kept containers first. Nothing was removed")
			return
		}
	}
	if err := h.Agent.Engine().RemoveImage(r.Context(), id, force); err != nil {
		// A conflict is the engine's refusal: the image is still there.
		if cerrdefs.IsConflict(err) {
			why := engine.ImageInUse(r.Context(), h.Agent.Engine().ListContainers, id)
			if why == "" {
				why = "The engine refused to remove the image: something still depends on it, such as another name or an image built on it. Nothing was removed"
			}
			writeError(w, http.StatusConflict, why)
			return
		}
		writeError(w, http.StatusInternalServerError, "Image removal failed; check whether the image is in use and whether the local container engine is available")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
