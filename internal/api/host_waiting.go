package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

// HeldRun is a run of a job that holds a request up, or that work waits for.
type HeldRun struct {
	ID      string    `json:"id"`
	Job     string    `json:"job"`
	Started time.Time `json:"started,omitzero"`
	// Usual is how long the job's runs take, 0 when that is not known.
	Usual int64 `json:"usual_seconds"`
	// CanStop says stop_runs may name the run.
	CanStop bool `json:"can_stop"`
}

func heldRuns(runs []hostdeploy.HeldRun) []HeldRun {
	out := []HeldRun{}
	for _, r := range runs {
		out = append(out, HeldRun{ID: r.ID, Job: r.Job, Started: r.Started, Usual: int64(r.Usual / time.Second), CanStop: r.CanStop()})
	}
	return out
}

// writeHeld refuses a request that runs of jobs or a "not now" hold up, naming
// them.
func writeHeld(w http.ResponseWriter, what string, held *hostdeploy.HeldError) {
	reason := string(held.Reason())
	answer := map[string]any{
		"error": refusalText(what+" was refused", reason, held.Error(), "Nothing was changed."),
		"code":  reason,
	}
	if held.NotNow {
		answer["asked"] = append([]hostdeploy.NotNow{}, held.Asked...)
	} else {
		answer["runs"] = heldRuns(held.Runs)
	}
	writeJSON(w, http.StatusConflict, answer)
}

// agreement is what a caller agrees to with a request: runs of jobs to stop, and
// services to stop though they said not now.
type agreement struct {
	StopRuns   []string `json:"stop_runs"`
	StopAnyway []string `json:"stop_anyway"`
}

// readAgreement reads an agreement from the body of a call that takes nothing
// else. A body that says it any other way agrees to nothing.
func readAgreement(w http.ResponseWriter, r *http.Request) *http.Request {
	var body agreement
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil {
		return r
	}
	if _, err := dec.Token(); err != io.EOF {
		return r
	}
	return agreed(r, body)
}

// agreed is r with what its sender agreed to.
func agreed(r *http.Request, a agreement) *http.Request {
	ctx := r.Context()
	if len(a.StopRuns) > 0 {
		ctx = hostdeploy.AgreedToStop(ctx, a.StopRuns)
	}
	if len(a.StopAnyway) > 0 {
		ctx = hostdeploy.AgreedAnyway(ctx, a.StopAnyway)
	}
	if ctx == r.Context() {
		return r
	}
	return r.WithContext(ctx)
}

type waitingReview struct {
	Request string    `json:"request"`
	Action  string    `json:"action"`
	By      string    `json:"by"`
	Since   time.Time `json:"since"`
	Runs    []HeldRun `json:"runs"`
}

type waitingWork struct {
	Action string    `json:"action"`
	For    string    `json:"for"`
	Since  time.Time `json:"since"`
	Runs   []HeldRun `json:"runs"`
}

// waitEnded is the newest review whose wait ended without its plan applied.
type waitEnded struct {
	Request string `json:"request"`
	Reason  string `json:"reason"`
}

type waitingAnswer struct {
	Review *waitingReview `json:"review,omitempty"`
	Deploy *waitingWork   `json:"deploy,omitempty"`
	Ended  *waitEnded     `json:"ended,omitempty"`
}

func workShown(h *deploys.Held) *waitingWork {
	if h == nil {
		return nil
	}
	return &waitingWork{Action: h.Action, For: h.For, Since: h.Since, Runs: heldRuns(h.Runs)}
}

// waiting says what waits at the stack for runs of its jobs.
func (h *stackHandler) waiting(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, chi.URLParam(r, "name"), err)
		return
	}
	now, err := h.Deploys.Waiting(stack)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "what waits cannot be read (state_unavailable)")
		return
	}
	out := waitingAnswer{Deploy: workShown(now.Deploy)}
	if rec := now.Review; rec != nil {
		out.Review = &waitingReview{Request: rec.RequestID, Action: string(rec.ActionName()), By: rec.Waits.By, Since: rec.Waits.Since, Runs: heldRuns(rec.Waits.Runs)}
	}
	if rec := now.Ended; rec != nil {
		out.Ended = &waitEnded{Request: rec.RequestID, Reason: rec.WaitEnded}
	}
	writeJSON(w, http.StatusOK, out)
}

// cancelWaiting cancels what waits at the stack.
func (h *stackHandler) cancelWaiting(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, chi.URLParam(r, "name"), err)
		return
	}
	// The wait is ended even if the caller goes away.
	if err := h.Deploys.CancelWait(context.WithoutCancel(r.Context()), stack, auth.By(r.Context())); err != nil {
		h.refuseFor(r.Context(), w, "cancel", id, "Nothing was cancelled.", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
