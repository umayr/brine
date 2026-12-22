package api

import (
	"net/http"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/httpx"
)

// goBack deploys an earlier successful deploy again, named by the request ID
// its deploy answered with, under the same role and grant checks as a deploy.
// Git auto-deploy is paused first unless the caller says otherwise, so that it
// does not deploy the new version over it.
func (h *stackHandler) goBack(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	if refusePlanTag(w, r) {
		return
	}
	var body struct {
		Request string `json:"request"`
		Pause   *bool  `json:"pause_auto_deploy"`
		// TakeOverVolumes confirms taking over these existing volumes.
		TakeOverVolumes []string `json:"take_over_volumes"`
	}
	if !updateBody(w, r, &body) || body.Request == "" {
		writeError(w, http.StatusBadRequest, "send the request ID of the deploy to go back to as {\"request\": ...}. No operation was started.")
		return
	}
	stack, unlock, ok := h.updateTarget(w, r)
	if !ok {
		return
	}
	defer unlock()
	r = confirmTakeOver(r, body.TakeOverVolumes)
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	writeHostRun(w, "goback", h.hosts.GoBack(r.WithContext(ctx), stack.Name, auth.Identity(r), body.Request, body.Pause == nil || *body.Pause))
}
