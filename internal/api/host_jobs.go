package api

// A stack's jobs and their runs. A start is answered once the host has recorded
// the run, which goes on by itself and holds nothing: how it ends is read from
// the runs, never taken from the answer of the start.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// HostRunState answers a job that was started, and a run that was stopped. Run
// is the run's ID, and State the run's just after: "waiting", "running", or how
// it ended if it has, and "unknown" where it cannot be read.
type HostRunState struct {
	Run   string `json:"run"`
	State string `json:"state"`
}

// HostJobs are a stack's jobs. Known is false where the host records no deploy
// of the stack, which is not the same as a stack without jobs.
type HostJobs struct {
	Known bool      `json:"known"`
	Jobs  []HostJob `json:"jobs"`
	// Saves are the services of the last deploy that have a snapshot block.
	Saves []HostSave `json:"saves,omitempty"`
}

// HostJob is one job: its run that waits or runs, and the last that ended.
type HostJob struct {
	Name           string      `json:"name"`
	Manual         bool        `json:"manual"`
	OnDeploy       string      `json:"on_deploy,omitempty"`
	TimeoutSeconds int64       `json:"timeout_seconds,omitempty"`
	Current        *HostJobRun `json:"current,omitempty"`
	Last           *HostJobRun `json:"last,omitempty"`
	Succeeded      *time.Time  `json:"succeeded,omitempty"`
	UsualSeconds   int64       `json:"usual_seconds,omitempty"`
	Removed        bool        `json:"removed,omitempty"`
	// Schedule is set for a job that Brine starts at its times, Next is its next
	// time unless it is paused, and Paused who paused it.
	Schedule *HostSchedule `json:"schedule,omitempty"`
	Next     *time.Time    `json:"next,omitempty"`
	Paused   *HostPause    `json:"paused,omitempty"`
}

// HostJobRun is one run of a job, as the host recorded it.
type HostJobRun struct {
	ID              string        `json:"id"`
	Job             string        `json:"job"`
	Cause           string        `json:"cause,omitempty"`
	Actor           string        `json:"actor,omitempty"`
	State           string        `json:"state"`
	Reason          string        `json:"reason,omitempty"`
	About           *HostResource `json:"about,omitempty"`
	Detail          string        `json:"detail,omitempty"`
	Deploy          string        `json:"deploy,omitempty"`
	Attempt         int           `json:"attempt,omitempty"`
	Attempts        int           `json:"attempts,omitempty"`
	Asked           *time.Time    `json:"asked,omitempty"`
	Started         *time.Time    `json:"started,omitempty"`
	Ended           *time.Time    `json:"ended,omitempty"`
	ExitCode        *int          `json:"exit_code,omitempty"`
	Container       string        `json:"container,omitempty"`
	WaitsFor        *HostResource `json:"waits_for,omitempty"`
	StoppedBy       string        `json:"stopped_by,omitempty"`
	StoppedByDeploy string        `json:"stopped_by_deploy,omitempty"`
	ReplacementDue  bool          `json:"replacement_due,omitempty"`
	Replacement     string        `json:"replacement,omitempty"`
	// Log is "kept" or "cut" where the run has one, or "unavailable".
	Log string `json:"log,omitempty"`
}

// HostResource is what a run waits for, or what its failure is about.
type HostResource struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func resourceShown(r *host.Resource) *HostResource {
	if r == nil {
		return nil
	}
	return &HostResource{Kind: string(r.Kind), Name: r.Name, Service: r.Service}
}

func runShown(r host.JobRunRecord) HostJobRun {
	return HostJobRun{
		ID: r.ID, Job: r.Job, Cause: string(r.Cause), Actor: r.Actor, State: string(r.State), Reason: string(r.Reason),
		About: resourceShown(r.About), Detail: r.Detail, Deploy: r.Deploy, Attempt: r.Attempt, Attempts: r.Attempts,
		Asked: when(r.Asked), Started: when(r.Started), Ended: when(r.Ended), ExitCode: r.ExitCode, Container: r.Container,
		WaitsFor: resourceShown(r.WaitsFor), StoppedBy: r.StoppedBy, StoppedByDeploy: r.StoppedByDeploy,
		ReplacementDue: r.ReplacementDue, Replacement: r.Replacement, Log: string(r.Log),
	}
}

func optionalShown(r *host.JobRunRecord) *HostJobRun {
	if r == nil {
		return nil
	}
	out := runShown(*r)
	return &out
}

// jobStack is the stack a route about its jobs names, one that can be asked of
// its host. It answers the request when there is none.
func (h *stackHandler) jobStack(w http.ResponseWriter, r *http.Request) (*store.Stack, bool) {
	privateResponse(w)
	stack, err := h.stackNamed(r)
	if err != nil {
		writeStackLookupError(w, chi.URLParam(r, "name"), err)
		return nil, false
	}
	return stack, !h.refuseUnreachable(w, stack)
}

// jobName is the job the address names. It answers the request when that is none.
func jobName(w http.ResponseWriter, r *http.Request) (string, bool) {
	job := chi.URLParam(r, "job")
	if job == "" || len(job) > hostdeploy.MaxJobName {
		writeError(w, http.StatusNotFound, "there is no such job")
		return "", false
	}
	return job, true
}

// jobFailed answers a call about jobs that came to nothing.
func (h *stackHandler) jobFailed(ctx context.Context, w http.ResponseWriter, stack store.StackID, what string, err error) {
	var refused *hostdeploy.Refused
	status, code, words := http.StatusConflict, "", ""
	switch {
	case errors.Is(err, deploys.ErrNoRun):
		status, code = http.StatusNotFound, "no_such_run"
	case errors.Is(err, deploys.ErrNoSchedule), errors.Is(err, deploys.ErrNoSaveSchedule):
		status, code = http.StatusNotFound, "no_schedule"
	case errors.Is(err, deploys.ErrSchedulesUnread):
		status, code = http.StatusServiceUnavailable, "schedule_state_unavailable"
	case errors.Is(err, deploys.ErrHostSilent):
		status, code = http.StatusBadGateway, "host_no_answer"
	case errors.Is(err, deploys.ErrRunUnreadable):
		status, code = http.StatusBadGateway, "run_unreadable"
	case errors.Is(err, hostdeploy.ErrNotDeployable):
		status, code = http.StatusServiceUnavailable, "host_not_deployable"
	case errors.As(err, &refused):
		code, words = string(refused.Reason()), h.Words(stack, hostdeploy.ShownError(ctx, err))
	default:
		code, words = h.Deploys.ReasonInFull(err), h.Words(stack, hostdeploy.ShownError(ctx, err))
	}
	if words != "" {
		words = " " + words
	}
	writeJSON(w, status, map[string]string{"error": what + " (" + code + ")." + words, "code": code})
}

func (h *stackHandler) jobs(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.jobStack(w, r)
	if !ok {
		return
	}
	list, err := h.Deploys.Jobs(r.Context(), stack.ID)
	if err != nil {
		h.jobFailed(r.Context(), w, stack.ID, "The jobs could not be read", err)
		return
	}
	out := HostJobs{Known: list.Known, Jobs: []HostJob{}}
	for _, j := range list.Jobs {
		job := HostJob{
			Name: j.Name, Manual: j.Manual, OnDeploy: string(j.OnDeploy), TimeoutSeconds: int64(j.Timeout / time.Second),
			Current: optionalShown(j.Current), Last: optionalShown(j.Last), Succeeded: when(j.Succeeded),
			UsualSeconds: int64(j.Usual / time.Second), Removed: j.Removed,
		}
		h.scheduleShown(&job, stack, j)
		out.Jobs = append(out.Jobs, job)
	}
	out.Saves = h.savesShown(stack, list.Saves)
	writeJSON(w, http.StatusOK, out)
}

func (h *stackHandler) jobRuns(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.jobStack(w, r)
	if !ok {
		return
	}
	job, ok := jobName(w, r)
	if !ok {
		return
	}
	runs, err := h.Deploys.JobRuns(r.Context(), stack.ID, job)
	if err != nil {
		h.jobFailed(r.Context(), w, stack.ID, "The runs could not be read", err)
		return
	}
	out := []HostJobRun{}
	for _, run := range runs {
		out = append(out, runShown(run))
	}
	writeJSON(w, http.StatusOK, out)
}

// jobLog answers with what a run wrote, as plain text that is never cached or
// logged. The Brine-Log header says whether it is all of it.
func (h *stackHandler) jobLog(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.jobStack(w, r)
	if !ok {
		return
	}
	job, ok := jobName(w, r)
	if !ok {
		return
	}
	text, state, err := h.Deploys.JobLog(r.Context(), stack.ID, job, chi.URLParam(r, "run"))
	switch {
	case err != nil:
		h.jobFailed(r.Context(), w, stack.ID, "The log could not be read", err)
	case state == host.JobLogUnavailable:
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "The log is unavailable.", "code": "log_unavailable"})
	case state == host.JobLogNone:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "The run has no log.", "code": "no_log"})
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Brine-Log", string(state))
		_, _ = io.WriteString(w, text)
	}
}

// job starts a job from the stack's current files. The body names it and may
// say to retry it.
func (h *stackHandler) job(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var in struct {
		Job             string   `json:"job"`
		RetryJob        bool     `json:"retry_job"`
		TakeOverVolumes []string `json:"take_over_volumes"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Job == "" || len(in.Job) > hostdeploy.MaxJobName || dec.Decode(&struct{}{}) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	h.startJob(w, r, in.Job, func(stack store.StackID) automated {
		return func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
			return h.Deploys.Job(ctx, stack, by, in.Job, in.RetryJob, in.TakeOverVolumes...)
		}
	})
}

// runDeployedJob starts a job as it was last deployed.
func (h *stackHandler) runDeployedJob(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	job, ok := jobName(w, r)
	if !ok {
		return
	}
	h.startJob(w, r, job, func(stack store.StackID) automated {
		return func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
			return h.Deploys.DeployedJob(ctx, stack, by, job)
		}
	})
}

// startJob holds the stack, starts job by what start gives for it, and answers
// with the run, or with why none was started.
func (h *stackHandler) startJob(w http.ResponseWriter, r *http.Request, job string, start func(store.StackID) automated) {
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, r)
	if !ok {
		return
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	if !h.Deploys.Ready() {
		refuse(w, "job", "host_not_deployable", "", noOperation)
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	out, err := start(stack.ID)(ctx, apiActor(r))
	run, failed := deploys.Started(out, err)
	switch {
	case failed == nil:
		state := string(host.JobRunUnknown)
		if record, err := h.Deploys.JobRun(ctx, stack.ID, job, run); err == nil {
			state = string(record.State)
		}
		writeJSON(w, http.StatusOK, HostRunState{Run: run, State: state})
	case errors.Is(failed, deploys.ErrHostSilent):
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "host_no_answer", "run": run,
			"error": "Whether the job started is unknown, as the host did not say. Read its runs."})
	case !out.Sent:
		code := h.Deploys.ReasonInFull(failed)
		switch {
		// The two refusals a caller can act on have words of their own.
		case hostdeploy.NeedsRetry(err, job):
			code = "job_retry_required"
		case hostdeploy.UnknownJob(err):
			code = "unknown_job"
		}
		refuse(w, "job", code, h.Words(stack.ID, hostdeploy.ShownError(r.Context(), err)), noOperation)
	default:
		code, words := "job_not_started", "The job was not started."
		if refused := (*hostdeploy.Refused)(nil); errors.As(hostdeploy.ShownError(r.Context(), failed), &refused) {
			if refused.Reason() != "" {
				code = string(refused.Reason())
			}
			if detail := strings.Join(strings.Fields(refused.Refusal.GetDetail()), " "); detail != "" {
				words += " The host said: " + detail
			}
		}
		checks := hostdeploy.ResultOf(hostdeploy.ShownRecord(r.Context(), out.Record)).GetChecks()
		for _, c := range checks {
			checkShown(ctx, c)
		}
		if lines := findings.CheckLines(checks); len(lines) > 0 {
			words += " " + strings.Join(lines, " ")
		}
		refuse(w, "job", code, "", words)
	}
}

// stopJob stops a run of the job named, which has to be one of its own.
func (h *stackHandler) stopJob(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.jobStack(w, r)
	if !ok {
		return
	}
	job, ok := jobName(w, r)
	if !ok {
		return
	}
	run := chi.URLParam(r, "run")
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	if _, err := h.Deploys.JobRun(ctx, stack.ID, job, run); err != nil {
		h.jobFailed(r.Context(), w, stack.ID, "The run was not stopped", err)
		return
	}
	if err := h.Deploys.StopJob(ctx, stack.ID, apiActor(r), run); err != nil {
		h.jobFailed(r.Context(), w, stack.ID, "The run was not stopped", err)
		return
	}
	state := string(host.JobRunUnknown)
	if record, err := h.Deploys.JobRun(ctx, stack.ID, job, run); err == nil {
		state = string(record.State)
	}
	writeJSON(w, http.StatusOK, HostRunState{Run: run, State: state})
}
