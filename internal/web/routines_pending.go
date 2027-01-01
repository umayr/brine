package web

// TEMPORARY: delete this file when routines_api.go and the engine are merged. It
// stands in for what they bring, so that the pages build and can be tried:
// the input's shape, saveRoutine, the access check, the status of an error, and
// the service that server.go gives the pages.

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/webhooks"
)

type routineInput struct {
	Version  int                     `json:"version"`
	Name     string                  `json:"name"`
	Schedule *webhooks.DailySchedule `json:"schedule,omitempty"`
	Steps    []routineInputStep      `json:"steps"`
}

type routineInputStep struct {
	Action    string   `json:"action"`
	On        []string `json:"on"` // "host/stack", or "host/stack/job"
	OnFailure string   `json:"on_failure"`
}

func (h *routinePages) saveRoutine(r *http.Request, id string, in routineInput) (routines.Routine, error) {
	out := routines.Routine{ID: id, Version: in.Version, Name: in.Name, Schedule: in.Schedule}
	var old routines.View
	if id != "" {
		var err error
		if old, err = h.Routines.Get(r.Context(), id); err != nil {
			return out, err
		}
	}
	if (out.Schedule != nil || old.Schedule != nil) && !auth.CookieAuthenticated(r) {
		return out, errScheduleSession
	}
	find := hosts.Finder(h.Stacks, h)
	for _, step := range in.Steps {
		s := routines.Step{Action: step.Action, OnFailure: step.OnFailure}
		for _, at := range step.On {
			job := ""
			if step.Action == routines.Job {
				if i := strings.LastIndexByte(at, '/'); i >= 0 {
					at, job = at[:i], at[i+1:]
				}
			}
			st, err := find(at)
			if err != nil {
				return out, errors.New(noStackAt(at))
			}
			s.On = append(s.On, routines.Target{Stack: st.ID, Name: st.Name, Identity: webhooks.StackID(st.ID, st.CreatedAt), Job: job})
		}
		out.Steps = append(out.Steps, s)
	}
	return h.Routines.Save(out)
}

func (h *routinePages) routinesAccess(w http.ResponseWriter, r *http.Request, role auth.Role) bool {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case !auth.Authenticated(r):
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
	case !auth.IsAccount(r) || auth.RoleOf(r) < role:
		http.Error(w, "Your account may not do this", http.StatusForbidden)
	default:
		return true
	}
	return false
}

func routineStatus(err error) int {
	switch {
	case routineMissing(err):
		return http.StatusNotFound
	case errors.Is(err, errScheduleSession):
		return http.StatusForbidden
	}
	return http.StatusConflict
}

// NoRoutines is the service until the engine is merged: it has no routine and
// does nothing.
type NoRoutines struct{}

var errNoRoutines = errors.New("routines are not available")

func (NoRoutines) List() ([]routines.View, error) { return nil, errNoRoutines }
func (NoRoutines) Get(context.Context, string) (routines.View, error) {
	return routines.View{}, fs.ErrNotExist
}
func (NoRoutines) Delete(string, int) error { return errNoRoutines }
func (NoRoutines) Plan(context.Context, string, routines.Person) (routines.Run, error) {
	return routines.Run{}, errNoRoutines
}
func (NoRoutines) Continue(context.Context, string, string, routines.Person) (routines.Run, error) {
	return routines.Run{}, errNoRoutines
}
func (NoRoutines) Start(context.Context, string, string, routines.Person, func() bool) error {
	return errNoRoutines
}
func (NoRoutines) Halt(string, string) error { return errNoRoutines }
func (NoRoutines) Save(routines.Routine) (routines.Routine, error) {
	return routines.Routine{}, errNoRoutines
}
