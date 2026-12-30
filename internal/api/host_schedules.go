package api

// Jobs that Brine starts at their times: what the list of jobs says of them,
// pausing one, and the time zone of a schedule that names none.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
)

// HostSchedule is when a job is started by itself, as it was last deployed: every
// so often, or daily at At, or weekly on Day at At.
type HostSchedule struct {
	EverySeconds int64  `json:"every_seconds,omitempty"`
	At           string `json:"at,omitempty"`
	Day          string `json:"day,omitempty"`
	// Zone is the time zone that counts, whether or not the job names one.
	Zone string `json:"zone,omitempty"`
}

// HostPause is who paused a job's schedule, and since when.
type HostPause struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
}

// scheduleShown puts into out what Brine knows of the job's schedule, if it has
// one.
func (h *stackHandler) scheduleShown(out *HostJob, stack *store.Stack, job host.JobStatus) {
	if !job.Manual || job.Removed || job.Schedule == (host.JobSchedule{}) {
		return
	}
	known := h.Deploys.ScheduleOf(stack, job.Name, job.Schedule)
	out.Schedule = &HostSchedule{EverySeconds: int64(job.Schedule.Every / time.Second), At: job.Schedule.At, Day: job.Schedule.Day, Zone: known.Zone}
	out.Next = when(known.Next)
	if known.Paused != nil {
		out.Paused = &HostPause{At: known.Paused.At, By: known.Paused.By}
	}
}

func (h *stackHandler) pauseJob(w http.ResponseWriter, r *http.Request) {
	h.changeSchedule(w, r, "The job could not be paused", func(ctx context.Context, id store.StackID, job string) error {
		return h.Deploys.PauseJob(ctx, id, apiActor(r), job)
	})
}

func (h *stackHandler) resumeJob(w http.ResponseWriter, r *http.Request) {
	h.changeSchedule(w, r, "The job could not be resumed", h.Deploys.ResumeJob)
}

// changeSchedule pauses or resumes, which needs no host that answers.
func (h *stackHandler) changeSchedule(w http.ResponseWriter, r *http.Request, what string, change func(context.Context, store.StackID, string) error) {
	privateResponse(w)
	stack, err := h.stackNamed(r)
	if err != nil {
		writeStackLookupError(w, chi.URLParam(r, "name"), err)
		return
	}
	job, ok := jobName(w, r)
	if !ok {
		return
	}
	if err := change(r.Context(), stack.ID, job); err != nil {
		h.jobFailed(w, stack.ID, what, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// TimeZone is the time zone of a schedule that names none. From is "file" for
// the one the settings file names, "set" for the one an owner chose, "container"
// for Brine's TZ and "none" for UTC without any.
type TimeZone struct {
	Zone string `json:"zone"`
	From string `json:"from"`
}

func (a *API) timeZone(w http.ResponseWriter, _ *http.Request) {
	privateResponse(w)
	zone, from, err := a.Deploys.TimeZone()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "the time zone setting cannot be read")
		return
	}
	writeJSON(w, http.StatusOK, TimeZone{Zone: zone, From: string(from)})
}

func (a *API) setTimeZone(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var in struct {
		Zone string `json:"zone"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Zone == "" {
		writeError(w, http.StatusBadRequest, `send {"zone": "Europe/London"}`)
		return
	}
	a.saveTimeZone(w, r, in.Zone)
}

// clearTimeZone goes back to TZ, or UTC.
func (a *API) clearTimeZone(w http.ResponseWriter, r *http.Request) { a.saveTimeZone(w, r, "") }

func (a *API) saveTimeZone(w http.ResponseWriter, r *http.Request, zone string) {
	privateResponse(w)
	switch err := a.Deploys.SetTimeZone(zone); {
	case errors.Is(err, jobclock.ErrZone):
		writeError(w, http.StatusBadRequest, "not an IANA time zone, such as Europe/London")
	case errors.Is(err, settingsfile.ErrSet):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeError(w, http.StatusInternalServerError, "the time zone could not be saved, so nothing changed")
	default:
		a.timeZone(w, r)
	}
}
