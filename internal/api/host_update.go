package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// An update is two calls, as it is two steps on the stack page: update/pull
// pulls the images on the stack's host and saves a plan to read, and update
// applies that plan by its request ID. Nothing is recreated by the first.

// HostUpdate is the answer to the first step.
type HostUpdate struct {
	// RequestID applies the plan. It is empty when the stack is up to date.
	RequestID string `json:"request_id,omitempty"`
	UpToDate  bool   `json:"up_to_date"`
	// Pulled says the images were pulled before the plan.
	Pulled    bool            `json:"pulled"`
	Images    []string        `json:"images,omitempty"`
	NotPulled []string        `json:"not_pulled,omitempty"`
	Plan      json.RawMessage `json:"plan"`
}

const maxUpdateBody = 64 << 10

// updateBody reads an optional JSON object with no other fields than v's.
func updateBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxUpdateBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err == io.EOF {
		return true
	} else if err != nil {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}

// updateTarget admits the stack and finds it, as every lifecycle route does.
func (h *stackHandler) updateTarget(w http.ResponseWriter, r *http.Request) (*store.Stack, func(), bool) {
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return nil, nil, false
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return nil, nil, false
	}
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, name, err)
	} else if !h.refuseUnreachable(w, stack) {
		return stack, unlock, true
	}
	unlock()
	return nil, nil, false
}

func (h *stackHandler) updatePull(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var body struct {
		Credentials []struct {
			Registry string `json:"registry"`
			Username string `json:"username"`
			Password string `json:"password"`
		} `json:"credentials"`
		// Rollback puts the previous containers back if the update fails.
		Rollback bool `json:"rollback"`
		// RemoveSnapshots deletes the expired snapshots the plan lists, once the
		// update has succeeded.
		RemoveSnapshots bool `json:"remove_snapshots"`
		// TakeOverVolumes confirms taking over these existing volumes. The
		// apply that follows has to send them again.
		TakeOverVolumes []string `json:"take_over_volumes"`
	}
	if !updateBody(w, r, &body) {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// As for a manual pull, credentials come only from a signed-in browser
	// session that sends its CSRF token in the header.
	if len(body.Credentials) > 0 && (!auth.CookieAuthenticated(r) || r.Header.Get("X-CSRF-Token") == "") {
		writeError(w, http.StatusForbidden, "registry credentials need a signed-in browser session and its CSRF header")
		return
	}
	logins := make([]engine.RegistryPullCredentials, 0, len(body.Credentials))
	for _, c := range body.Credentials {
		logins = append(logins, engine.RegistryPullCredentials{Registry: c.Registry, Username: c.Username, Password: c.Password})
	}
	stack, unlock, ok := h.updateTarget(w, r)
	if !ok {
		return
	}
	defer unlock()
	const unchanged = "Nothing was recreated."
	if !h.Deploys.Ready() {
		refuse(w, "update", "host_not_deployable", "", unchanged)
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	review, err := h.Deploys.UpdatePull(ctx, stack.ID, apiActor(r), logins, body.Rollback, body.RemoveSnapshots, body.TakeOverVolumes...)
	if err != nil {
		h.refuseFor(r.Context(), w, "update", stack.ID, unchanged, err)
		return
	}
	rec := hostdeploy.ShownRecord(r.Context(), review.Record)
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		refuse(w, "update", "plan_refused", "", unchanged)
		return
	}
	update := HostUpdate{RequestID: rec.RequestID, Pulled: rec.PulledFirst(), NotPulled: review.Pulls.NotPulled, Plan: planShown(ctx, rec.Plan, plan)}
	if update.Pulled {
		update.Images = review.Pulls.Refs()
		update.UpToDate = deploys.NothingToDo(plan) && !review.Unsettled
		if update.UpToDate {
			h.Deploys.Discard(stack.ID, rec.RequestID)
			update.RequestID = ""
		}
	}
	writeJSON(w, http.StatusOK, update)
}

func (h *stackHandler) updateApply(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var body struct {
		Request         string   `json:"request"`
		TakeOverVolumes []string `json:"take_over_volumes"`
		StopRuns        []string `json:"stop_runs"`
	}
	if !updateBody(w, r, &body) || body.Request == "" {
		writeError(w, http.StatusBadRequest, "call update/pull first, then send its request_id as {\"request\": ...}. No operation was started.")
		return
	}
	stack, unlock, ok := h.updateTarget(w, r)
	if !ok {
		return
	}
	defer unlock()
	writeHostRun(w, "update", h.run(agreed(r, body.StopRuns), stack.ID, func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
		return h.Deploys.ApplyUpdate(ctx, stack.ID, by, body.Request, body.TakeOverVolumes...)
	}))
}
