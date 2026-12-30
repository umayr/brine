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

// writeHeld refuses a request that runs of jobs hold up, naming them.
func writeHeld(w http.ResponseWriter, what string, held *hostdeploy.JobsError) {
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": refusalText(what+" was refused", "job_running", held.Error(), "Nothing was changed."),
		"code":  "job_running", "runs": heldRuns(held.Runs),
	})
}

// stopRuns reads "stop_runs" from the body of a call that takes nothing else. A
// body that says it any other way agrees to nothing.
func stopRuns(w http.ResponseWriter, r *http.Request) *http.Request {
	var body struct {
		StopRuns []string `json:"stop_runs"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil {
		return r
	}
	if _, err := dec.Token(); err != io.EOF {
		return r
	}
	return agreed(r, body.StopRuns)
}

// agreed is r with the runs its sender agreed to stop.
func agreed(r *http.Request, ids []string) *http.Request {
	if len(ids) == 0 {
		return r
	}
	return r.WithContext(hostdeploy.AgreedToStop(r.Context(), ids))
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
	Save   *waitingWork   `json:"save,omitempty"`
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
	out := waitingAnswer{Deploy: workShown(now.Deploy), Save: workShown(now.Save)}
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
		h.refuseFor(w, "cancel", id, "Nothing was cancelled.", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
