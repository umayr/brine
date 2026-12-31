package api

// Jobs that Brine starts, and saves of data that it makes, at their times: what
// the list of jobs says of them, pausing one, and the time zone of a schedule
// that names none.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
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

// HostSave is the save of a service's data, as last deployed. Schedule, Next and
// Paused are as a job's, and Last is its newest save, by schedule or by hand, of
// those Brine records.
type HostSave struct {
	Service      string        `json:"service"`
	WhileRunning bool          `json:"while_running,omitempty"`
	Schedule     *HostSchedule `json:"schedule,omitempty"`
	Next         *time.Time    `json:"next,omitempty"`
	Paused       *HostPause    `json:"paused,omitempty"`
	Last         *HostLastSave `json:"last,omitempty"`
	Succeeded    *time.Time    `json:"succeeded,omitempty"`
}

// HostLastSave is one save: the request that made it, who asked, and "running",
// "succeeded", "failed", "cancelled", "declined" or "unknown".
type HostLastSave struct {
	Request string    `json:"request"`
	Actor   string    `json:"actor,omitempty"`
	Outcome string    `json:"outcome"`
	Asked   time.Time `json:"asked"`
}

// savesShown are the saves of the host's list, with what Brine knows of each.
func (h *stackHandler) savesShown(ctx context.Context, stack *store.Stack, saves []host.DeployedSave) []HostSave {
	if len(saves) == 0 {
		return nil
	}
	// Records that cannot be read leave the last save unsaid.
	records, _ := h.Deploys.SeenRecords(ctx, stack.ID)
	var out []HostSave
	for _, save := range saves {
		shown := HostSave{Service: save.Service, WhileRunning: save.WhileRunning}
		if save.Schedule != (host.JobSchedule{}) {
			known := h.Deploys.SaveScheduleOf(stack, save.Service, save.Schedule)
			shown.Schedule = scheduleShown(save.Schedule, known.Zone)
			shown.Next, shown.Paused = when(known.Next), pauseShown(known.Paused)
		}
		last, succeeded := deploys.LastSaves(records, save.Service)
		if last != nil {
			outcome := cmp.Or(string(last.Outcome), string(hostdeploy.OutcomeRunning))
			shown.Last = &HostLastSave{Request: last.RequestID, Actor: last.Actor, Outcome: outcome, Asked: last.Sent()}
		}
		if succeeded != nil {
			shown.Succeeded = when(succeeded.Sent())
		}
		out = append(out, shown)
	}
	return out
}

func scheduleShown(s host.JobSchedule, zone string) *HostSchedule {
	return &HostSchedule{EverySeconds: int64(s.Every / time.Second), At: s.At, Day: s.Day, Zone: zone}
}

func pauseShown(p *deploys.Pause) *HostPause {
	if p == nil {
		return nil
	}
	return &HostPause{At: p.At, By: p.By}
}

// scheduleShown puts into out what Brine knows of the job's schedule, if it has
// one.
func (h *stackHandler) scheduleShown(out *HostJob, stack *store.Stack, job host.JobStatus) {
	if !job.Manual || job.Removed || job.Schedule == (host.JobSchedule{}) {
		return
	}
	known := h.Deploys.ScheduleOf(stack, job.Name, job.Schedule)
	out.Schedule = scheduleShown(job.Schedule, known.Zone)
	out.Next, out.Paused = when(known.Next), pauseShown(known.Paused)
}

func (h *stackHandler) pauseJob(w http.ResponseWriter, r *http.Request) {
	h.changeSchedule(w, r, "job", "The job could not be paused", func(ctx context.Context, id store.StackID, job string) error {
		return h.Deploys.PauseJob(ctx, id, apiActor(r), job)
	})
}

func (h *stackHandler) resumeJob(w http.ResponseWriter, r *http.Request) {
	h.changeSchedule(w, r, "job", "The job could not be resumed", h.Deploys.ResumeJob)
}

func (h *stackHandler) pauseSave(w http.ResponseWriter, r *http.Request) {
	h.changeSchedule(w, r, "service", "The save could not be paused", func(ctx context.Context, id store.StackID, service string) error {
		return h.Deploys.PauseSave(ctx, id, apiActor(r), service)
	})
}

func (h *stackHandler) resumeSave(w http.ResponseWriter, r *http.Request) {
	h.changeSchedule(w, r, "service", "The save could not be resumed", h.Deploys.ResumeSave)
}

// changeSchedule pauses or resumes, which needs no host that answers.
func (h *stackHandler) changeSchedule(w http.ResponseWriter, r *http.Request, param, what string, change func(context.Context, store.StackID, string) error) {
	privateResponse(w)
	stack, err := h.stackNamed(r)
	if err != nil {
		writeStackLookupError(w, chi.URLParam(r, "name"), err)
		return
	}
	name := chi.URLParam(r, param)
	if name == "" || len(name) > hostdeploy.MaxJobName {
		writeError(w, http.StatusNotFound, "there is no such "+param)
		return
	}
	if err := change(r.Context(), stack.ID, name); err != nil {
		h.jobFailed(r.Context(), w, stack.ID, what, err)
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
