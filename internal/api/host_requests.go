package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/httpx"
)

// HostPlan is a deploy that was planned and saved, to be sent by its request ID.
type HostPlan struct {
	// RequestID is empty when there is nothing to change.
	RequestID string `json:"request_id,omitempty"`
	UpToDate  bool   `json:"up_to_date"`
	// Rollback says the previous containers are put back if it fails.
	Rollback bool            `json:"rollback"`
	Plan     json.RawMessage `json:"plan"`
}

// The states of a HostRequest. Unconfirmed is a request that Brine is not
// following and whose host has not said what became of it.
const (
	RequestPlanned     = "planned"
	RequestRunning     = "running"
	RequestUnconfirmed = "unconfirmed"
	RequestEnded       = "ended"
)

// HostRequest is one request of a stack to its host. Outcome is set once it
// ended, as HostRun's.
type HostRequest struct {
	ID        string     `json:"id"`
	Action    string     `json:"action"`
	Actor     string     `json:"actor,omitempty"`
	State     string     `json:"state"`
	Outcome   string     `json:"outcome,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	PlannedAt time.Time  `json:"planned_at"`
	SentAt    *time.Time `json:"sent_at,omitempty"`
	// The rest is what HostRun says of a request that ended. A list leaves it out.
	Note      string      `json:"note,omitempty"`
	Jobs      []string    `json:"jobs,omitempty"`
	Snapshots []string    `json:"snapshots,omitempty"`
	Checks    []HostCheck `json:"checks,omitempty"`
	Output    []string    `json:"output,omitempty"`
}

// planUp plans a deploy of the stack as it is saved, as its page would, and
// saves the plan. It replaces a plan of the stack that was not sent.
func (h *stackHandler) planUp(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	stack, unlock, ok := h.updateTarget(w, r)
	if !ok {
		return
	}
	defer unlock()
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	plan, refused, words := h.Deploys.PlanUp(r.WithContext(ctx), stack.Name, auth.Identity(r))
	if refused != "" {
		writeError(w, hostRefusalStatus(refused), refusalText("plan was refused", refused, words, "No operation was started."))
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

// sendPlan sends the plan that planUp or updatePull saved and answers once it is
// sent. What became of it is read from the request.
func (h *stackHandler) sendPlan(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var body struct {
		Request string `json:"request"`
	}
	if !updateBody(w, r, &body) || body.Request == "" {
		writeError(w, http.StatusBadRequest, "plan first, then send its request_id as {\"request\": ...}. No operation was started.")
		return
	}
	stack, unlock, ok := h.updateTarget(w, r)
	if !ok {
		return
	}
	defer unlock()
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	sent, refused, words := h.Deploys.SendPlan(r.WithContext(ctx), stack.Name, auth.Identity(r), body.Request)
	if refused != "" {
		writeError(w, hostRefusalStatus(refused), refusalText("apply was refused", refused, words, "No operation was started."))
		return
	}
	writeJSON(w, http.StatusAccepted, sent)
}

func (h *stackHandler) requests(w http.ResponseWriter, r *http.Request) {
	h.readRequests(w, r, func(stack string) (any, error) { return h.Deploys.Requests(r, stack) })
}

func (h *stackHandler) request(w http.ResponseWriter, r *http.Request) {
	h.readRequests(w, r, func(stack string) (any, error) {
		one, err := h.Deploys.Request(r, stack, chi.URLParam(r, "id"))
		if one == nil {
			return nil, err
		}
		return one, err
	})
}

// readRequests answers what read finds. It takes no lock: a request that runs
// holds the stack's.
func (h *stackHandler) readRequests(w http.ResponseWriter, r *http.Request, read func(stack string) (any, error)) {
	privateResponse(w)
	stack, err := h.Stacks.Get(chi.URLParam(r, "name"))
	if err != nil {
		writeStackLookupError(w, chi.URLParam(r, "name"), err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	found, err := read(stack.Name)
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "the stack's saved requests cannot be read")
	case found == nil:
		writeError(w, http.StatusNotFound, "the stack has no such request")
	default:
		writeJSON(w, http.StatusOK, found)
	}
}
