package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

// goBack deploys an earlier successful deploy again, named by the request ID
// its deploy answered with, under the same role and grant checks as a deploy.
// Git auto-deploy is paused first unless the caller says otherwise, so that it
// does not deploy the new version over it.
func (h *stackHandler) goBack(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var body struct {
		Request string `json:"request"`
		Pause   *bool  `json:"pause_auto_deploy"`
		// TakeOverVolumes confirms taking over these existing volumes.
		TakeOverVolumes []string `json:"take_over_volumes"`
		StopRuns        []string `json:"stop_runs"`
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
	var back deploys.GoBackResult
	run := h.run(agreed(r, body.StopRuns), stack.ID, func(ctx context.Context, by string) (_ hostdeploy.AutomateResult, err error) {
		back, err = h.Deploys.GoBack(ctx, stack.ID, by, body.Request, body.Pause == nil || *body.Pause, body.TakeOverVolumes...)
		return back.AutomateResult, err
	})
	if run.Refused == "" {
		notes := []string{run.Note, "Containers and configuration are restored, not data."}
		switch {
		case len(back.Changed) > 0:
			notes = append(notes, "Variables changed since that deploy, and the current values were used: "+strings.Join(back.Changed, ", ")+".")
		case !back.Known:
			notes = append(notes, "Current variables were used; Brine cannot tell which changed since that deploy.")
		}
		if back.Paused {
			notes = append(notes, "Git auto-deploy is paused.")
		}
		run.Note = strings.TrimSpace(strings.Join(notes, " "))
	}
	writeHostRun(w, "goback", run)
}
