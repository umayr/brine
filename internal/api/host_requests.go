package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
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
	// Asked are the services that said not now, of one declined for that.
	Asked []hostdeploy.NotNow `json:"asked,omitempty"`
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
	if !h.Deploys.Ready() {
		refuse(w, "plan", "host_not_deployable", "", noOperation)
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	review, err := h.Deploys.PlanStep(ctx, stack.ID, apiActor(r), hostdeploy.ActionUp)
	if err != nil {
		h.refuseFor(r.Context(), w, "plan", stack.ID, noOperation, err)
		return
	}
	rec := hostdeploy.ShownRecord(r.Context(), review.Record)
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		refuse(w, "plan", "plan_refused", "", noOperation)
		return
	}
	out := HostPlan{RequestID: rec.RequestID, Rollback: rec.Rollback(), Plan: planShown(ctx, rec.Plan, plan)}
	if deploys.NothingToDo(plan) && !review.Unsettled {
		h.Deploys.Discard(stack.ID, rec.RequestID)
		out.RequestID, out.UpToDate = "", true
	}
	writeJSON(w, http.StatusOK, out)
}

// sendPlan sends the plan that planUp or updatePull saved and answers once it is
// sent. What became of it is read from the request.
func (h *stackHandler) sendPlan(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var body struct {
		Request string `json:"request"`
		agreement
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
	if !h.Deploys.Ready() {
		refuse(w, "apply", "host_not_deployable", "", noOperation)
		return
	}
	ctx, cancel := httpx.Detached(agreed(r, body.agreement).Context(), h.DeployTimeout)
	defer cancel()
	out, err := h.Deploys.SendPlanned(ctx, stack.ID, apiActor(r), body.Request)
	if held := hostdeploy.HeldBy(out, err); held != nil {
		writeHeld(w, "apply", held)
		return
	}
	if err != nil && !out.Sent {
		h.refuseFor(r.Context(), w, "apply", stack.ID, noOperation, err)
		return
	}
	// The audit log sees only that a plan was applied, so it is told of what.
	if rec := out.Record; rec != nil && rec.ActionName() != hostdeploy.ActionUp {
		audit.NoteOption(r.Context(), string(rec.ActionName()))
	}
	writeJSON(w, http.StatusAccepted, h.requestShown(out.Record))
}

// listedRequests is how many requests of a stack the API lists.
const listedRequests = 20

func (h *stackHandler) requests(w http.ResponseWriter, r *http.Request) {
	h.readRequests(w, r, func(stack store.StackID) (any, error) {
		records, err := h.sentRequests(r, stack)
		out := []HostRequest{}
		for _, rec := range records {
			// A plan that was not sent is its maker's, who has its ID.
			if rec.State != hostdeploy.StateReviewed && len(out) < listedRequests {
				out = append(out, h.requestShown(rec))
			}
		}
		return out, err
	})
}

// request asks the host once about a request that Brine is not following and
// that has no outcome yet.
func (h *stackHandler) request(w http.ResponseWriter, r *http.Request) {
	h.readRequests(w, r, func(stack store.StackID) (any, error) {
		records, err := h.sentRequests(r, stack)
		if err != nil {
			return nil, err
		}
		id := chi.URLParam(r, "id")
		at := slices.IndexFunc(records, func(rec *hostdeploy.Record) bool { return rec.RequestID == id })
		if at < 0 {
			return nil, nil
		}
		rec := records[at]
		out := h.requestShown(rec)
		if out.State == RequestEnded {
			told := h.told(r.Context(), hostdeploy.AutomateResult{Record: rec})
			out.Note, out.Jobs, out.Snapshots, out.Checks, out.Output = told.Note, jobsRun(rec), told.Snapshots, told.Checks, told.Output
		}
		return out, nil
	})
}

// sentRequests are the requests of the stack as it is now, newest first, and not
// those of an earlier one of its name.
func (h *stackHandler) sentRequests(r *http.Request, stack store.StackID) ([]*hostdeploy.Record, error) {
	st, err := h.Stacks.Get(stack)
	if err != nil {
		return nil, err
	}
	requests := h.Deploys.Requests
	requests.SettleOpen(r.Context(), stack, st.CreatedAt)
	return h.Deploys.SeenSince(r.Context(), stack, st.CreatedAt)
}

func (h *stackHandler) requestShown(rec *hostdeploy.Record) HostRequest {
	out := HostRequest{ID: rec.RequestID, Action: string(rec.ActionName()), Actor: rec.Actor, PlannedAt: rec.CreatedAt, SentAt: rec.SentAt}
	switch {
	case rec.State == hostdeploy.StateReviewed:
		out.State = RequestPlanned
	case rec.Final() || rec.Fenced || rec.HostGone:
		out.State = RequestEnded
		out.Outcome, out.Reason = outcomeTold(hostdeploy.AutomateResult{Record: rec})
	case rec.Outcome == hostdeploy.OutcomeRunning || h.Deploys.Requests.Follow(rec.StackID, rec.RequestID) != nil:
		out.State = RequestRunning
	default:
		out.State = RequestUnconfirmed
	}
	if held := rec.NotNowDeclined(); held != nil {
		out.Asked = held.Asked
	}
	return out
}

// readRequests answers what read finds. It takes no lock: a request that runs
// holds the stack's.
func (h *stackHandler) readRequests(w http.ResponseWriter, r *http.Request, read func(stack store.StackID) (any, error)) {
	privateResponse(w)
	stack, err := h.stackNamed(r)
	if err != nil {
		writeStackLookupError(w, chi.URLParam(r, "name"), err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	found, err := read(stack.ID)
	switch {
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "the stack's saved requests cannot be read")
	case found == nil:
		writeError(w, http.StatusNotFound, "the stack has no such request")
	default:
		writeJSON(w, http.StatusOK, found)
	}
}
