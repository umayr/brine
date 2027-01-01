package web

// Routines: steps over several stacks, by hand, daily or weekly. The routines
// package keeps and works through them; this is their API, and what their pages
// share with it. Saving one is an owner's; planning and starting one needs what
// its actions need on a stack.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/webhooks"
)

type routineAPI struct{ *Handler }

func (h *routineAPI) routes(r router) {
	r.Get("/api/routines", h.routineList)
	r.Get("/api/routines/{id}", h.routineRead)
	r.Post("/api/routines", h.routineSave)
	r.Put("/api/routines/{id}", h.routineSave)
	r.Delete("/api/routines/{id}", h.routineDelete)
	r.Post("/api/routines/{id}/plan", h.routinePlan)
	r.Post("/api/routines/{id}/start", h.routineStart)
	r.Post("/api/routines/{id}/runs/{run}/continue", h.routineContinue)
	r.Post("/api/routines/{id}/runs/{run}/stop", h.routineStop)
}

// routineAccess admits a signed-in account of at least role, which the route
// table already checked. write refuses a request that carries neither a token
// nor a session with its CSRF token.
func (h *Handler) routineAccess(w http.ResponseWriter, r *http.Request, role auth.Role) bool {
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

var errRoutineScheduleSession = errors.New("only an owner signed in with a browser session can save or change a schedule")

func routinesStatus(err error) int {
	var invalid routines.Invalid
	switch {
	case errors.As(err, &invalid):
		return http.StatusBadRequest
	case errors.Is(err, routines.ErrNotFound), errors.Is(err, routines.ErrNoRun):
		return http.StatusNotFound
	case errors.Is(err, errRoutineScheduleSession):
		return http.StatusForbidden
	case errors.Is(err, routines.ErrActive), errors.Is(err, routines.ErrChanged), errors.Is(err, routines.ErrNotPlanned),
		errors.Is(err, routines.ErrNotContinuable), errors.Is(err, routines.ErrNotRunning), errors.Is(err, routines.ErrFull), errors.Is(err, settingsfile.ErrSet):
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}

// routineInput is a routine as a form or the API sends it.
type routineInput struct {
	Version  int                     `json:"version"`
	Name     string                  `json:"name"`
	Steps    []stepInput             `json:"steps"`
	Schedule *webhooks.DailySchedule `json:"schedule,omitempty"`
}

// stepInput is a step with its stacks as "host/name", and those of a job step
// as "host/name/job".
type stepInput struct {
	Action    string   `json:"action"`
	On        []string `json:"on"`
	OnFailure string   `json:"on_failure"`
}

// saveRoutine checks a routine against the stacks as they are and saves it. A
// schedule is standing authority, like a stack's: only a browser session gives,
// changes or removes it, and each stack has to admit its action.
func (h *Handler) saveRoutine(r *http.Request, id string, in routineInput) (routines.Routine, error) {
	routine := routines.Routine{ID: id, Version: in.Version, Name: in.Name, Schedule: in.Schedule}
	var old routines.View
	if id != "" {
		var err error
		if old, err = h.Routines.Get(r.Context(), id); err != nil {
			return routine, err
		}
	}
	if (routine.Schedule != nil || old.Schedule != nil) && !auth.CookieAuthenticated(r) {
		return routine, errRoutineScheduleSession
	}
	if routine.Schedule != nil && h.Webhooks == nil {
		return routine, routines.Invalid("Schedules are not available. " + h.noWebhooks())
	}
	targets, _ := h.Triggers.(backupTargets)
	find := hosts.Finder(h.Stacks, h)
	total := 0
	for _, step := range in.Steps {
		// routines.Check refuses more; none of the rest is looked up.
		if total += len(step.On); total > routines.MaxTargets || len(in.Steps) > routines.MaxSteps {
			return routine, routines.Invalid("A routine has at most " + strconv.Itoa(routines.MaxSteps) + " steps and " + strconv.Itoa(routines.MaxTargets) + " stacks.")
		}
		next := routines.Step{Action: step.Action, OnFailure: step.OnFailure}
		for _, ref := range step.On {
			name, job := ref, ""
			if step.Action == routines.Job {
				i := strings.LastIndex(ref, "/")
				if strings.Count(ref, "/") != 2 || i == len(ref)-1 || len(ref)-i-1 > hostdeploy.MaxJobName {
					return routine, routines.Invalid("Write a job as host/name/job.")
				}
				name, job = ref[:i], ref[i+1:]
			}
			st, err := find(name)
			if err != nil {
				return routine, routines.Invalid(noStackAt(name) + ".")
			}
			m := routines.Target{Stack: st.ID, Name: st.Name, Identity: webhooks.StackID(st.ID, st.CreatedAt), Job: job}
			if targets != nil {
				m.TargetID = targets.BackupTargetID(st)
			}
			next.On = append(next.On, m)
		}
		routine.Steps = append(routine.Steps, next)
	}
	if err := routines.Check(&routine); err != nil {
		return routine, err
	}
	if routine.Schedule != nil {
		if err := h.admitsSchedule(r.Context(), routine); err != nil {
			return routine, err
		}
	}
	return h.Routines.Save(routine)
}

// admitsSchedule refuses a scheduled routine with a step that its stack does not
// take by itself.
func (h *Handler) admitsSchedule(ctx context.Context, routine routines.Routine) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for _, step := range routine.Steps {
		for _, m := range step.On {
			st, err := h.Stacks.Get(m.Stack)
			if err != nil {
				return routines.Invalid("A stack of the routine cannot be read.")
			}
			switch step.Action {
			case routines.Backup:
				_, backed, err := h.Deploys.RecipeBackup(st)
				if err != nil {
					return routines.Invalid("The backup of " + st.Name + " cannot be read.")
				}
				if !backed {
					return routines.Invalid(st.Name + " has no backup. Set one on its Backups tab.")
				}
			case routines.Job:
				on, ok := h.Deploys.Host(st)
				if !ok {
					return routines.Invalid(st.Name + " does not take a scheduled job.")
				}
				jobs, err := h.Deploys.Requests.DeployedJobs(st.ID, on)
				if err != nil {
					return routines.Invalid("The jobs of " + st.Name + " cannot be read.")
				}
				if !slices.Contains(jobs, m.Job) {
					return routines.Invalid(st.Name + " has no job " + m.Job + ".")
				}
			default:
				if h.Triggers == nil || h.Triggers.Validate(ctx, webhooks.Trigger{StackID: m.Identity, TargetID: m.TargetID, Action: step.Action}) != nil {
					return routines.Invalid(st.Name + " does not take a scheduled " + step.Action + ".")
				}
			}
		}
	}
	return nil
}

func (h *Handler) deleteRoutine(r *http.Request, id string, version int) error {
	v, err := h.Routines.Get(r.Context(), id)
	if err != nil {
		return err
	}
	if v.Schedule != nil && !auth.CookieAuthenticated(r) {
		return errRoutineScheduleSession
	}
	return h.Routines.Delete(id, version)
}

// person is who the audit log and records name for r.
func person(r *http.Request) routines.Person {
	p := routines.Person{By: auth.By(r.Context()), Name: auth.Identity(r), Via: "bearer"}
	if auth.CookieAuthenticated(r) {
		p.Via = "cookie"
	}
	if role := auth.RoleOf(r); role < auth.RoleOwner {
		p.Below = role.String()
	}
	return p
}

// startRoutine sends a planned run. Every action of a routine needs a deployer
// on every stack, which is asked again before each item.
func (h *Handler) startRoutine(r *http.Request, id, run string) error {
	return h.Routines.Start(r.Context(), id, run, person(r), h.Auth.Standing(r, auth.RoleDeployer))
}

// ---------------------------------------------------------------- API

type apiRoutine struct {
	routines.Routine
	Steps []stepInput `json:"steps"`
}

type apiRoutineView struct {
	apiRoutine
	Runs []routines.Run `json:"runs"`
}

// stepRefs are a routine's steps with each stack by what it is called now. One
// that is gone keeps the name it was saved with.
func (h *Handler) stepRefs(routine routines.Routine) apiRoutine {
	out := apiRoutine{Routine: routine, Steps: []stepInput{}}
	for _, step := range routine.Steps {
		s := stepInput{Action: step.Action, OnFailure: step.OnFailure, On: []string{}}
		for _, m := range step.On {
			ref := m.Name
			if st, err := h.Stacks.Get(m.Stack); err == nil && webhooks.StackID(st.ID, st.CreatedAt) == m.Identity {
				ref = h.at(st)
			}
			if m.Job != "" {
				ref += "/" + m.Job
			}
			s.On = append(s.On, ref)
		}
		out.Steps = append(out.Steps, s)
	}
	return out
}

func (h *Handler) apiRoutine(v routines.View) apiRoutineView {
	out := apiRoutineView{h.stepRefs(v.Routine), slices.Clone(v.Runs)}
	// An item is by the name it had, and its ID is Brine's own.
	for i := range out.Runs {
		out.Runs[i].Items = slices.Clone(out.Runs[i].Items)
		for j := range out.Runs[i].Items {
			out.Runs[i].Items[j].ID = ""
		}
	}
	return out
}

// routineFor is v as ctx's request may see it. A token for chosen stacks sees a
// routine only if every stack in it is one of them, and of its runs only those
// of the routine as it is now: an earlier one may name other stacks.
func routineFor(ctx context.Context, v routines.View) (routines.View, bool) {
	stacks, bound := auth.Bounds(ctx)
	if !bound {
		return v, true
	}
	for _, step := range v.Steps {
		for _, m := range step.On {
			if !slices.ContainsFunc(stacks, func(s auth.BoundStack) bool { return webhooks.StackID(s.Ref(), s.Made) == m.Identity }) {
				return routines.View{}, false
			}
		}
	}
	v.Runs = slices.DeleteFunc(v.Runs, func(r routines.Run) bool { return r.Version != v.Version })
	return v, true
}

func routinesError(w http.ResponseWriter, err error) {
	hooksReply(w, routinesStatus(err), map[string]string{"error": strings.TrimSuffix(sentence(err.Error()), ".") + "."})
}

func (h *routineAPI) routineList(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleViewer) {
		return
	}
	all, err := h.Routines.List()
	if err != nil {
		routinesError(w, err)
		return
	}
	shown := []apiRoutineView{}
	for _, v := range all {
		if v, ok := routineFor(r.Context(), v); ok {
			shown = append(shown, h.apiRoutine(v))
		}
	}
	hooksReply(w, http.StatusOK, map[string]any{"routines": shown})
}

func (h *routineAPI) routineRead(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleViewer) {
		return
	}
	v, err := h.Routines.Get(r.Context(), chi.URLParam(r, "id"))
	if err == nil {
		var ok bool
		if v, ok = routineFor(r.Context(), v); !ok {
			err = routines.ErrNotFound
		}
	}
	if err != nil {
		routinesError(w, err)
		return
	}
	hooksReply(w, http.StatusOK, h.apiRoutine(v))
}

func (h *routineAPI) routineSave(w http.ResponseWriter, r *http.Request) {
	var in routineInput
	if !h.routineAccess(w, r, auth.RoleOwner) || !hooksDecode(w, r, &in) {
		return
	}
	routine, err := h.saveRoutine(r, chi.URLParam(r, "id"), in)
	if err != nil {
		routinesError(w, err)
		return
	}
	hooksReply(w, http.StatusOK, h.stepRefs(routine))
}

func (h *routineAPI) routineDelete(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleOwner) {
		return
	}
	version, _ := strconv.Atoi(r.URL.Query().Get("version"))
	if err := h.deleteRoutine(r, chi.URLParam(r, "id"), version); err != nil {
		routinesError(w, err)
		return
	}
	hooksReply(w, http.StatusNoContent, nil)
}

// routineSent answers with the run that was planned, started or stopped.
func routineSent(w http.ResponseWriter, run string, err error) {
	if err != nil {
		routinesError(w, err)
		return
	}
	hooksReply(w, http.StatusAccepted, map[string]string{"run": run})
}

func (h *routineAPI) routinePlan(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleDeployer) {
		return
	}
	run, err := h.Routines.Plan(r.Context(), chi.URLParam(r, "id"), person(r))
	routineSent(w, run.ID, err)
}

func (h *routineAPI) routineStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Run string `json:"run"`
	}
	if !h.routineAccess(w, r, auth.RoleDeployer) || !hooksDecode(w, r, &in) {
		return
	}
	routineSent(w, in.Run, h.startRoutine(r, chi.URLParam(r, "id"), in.Run))
}

func (h *routineAPI) routineContinue(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleDeployer) {
		return
	}
	run, err := h.Routines.Continue(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "run"), person(r))
	routineSent(w, run.ID, err)
}

func (h *routineAPI) routineStop(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleDeployer) {
		return
	}
	run := chi.URLParam(r, "run")
	routineSent(w, run, h.Routines.Halt(chi.URLParam(r, "id"), run))
}
