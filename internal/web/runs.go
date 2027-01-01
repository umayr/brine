package web

// The JSON API of Runs, which the routines' API replaces: it goes with
// internal/runs and internal/server/runs.go.

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/hosts"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/webhooks"
)

// runPages answer the API of runs.
type runPages struct{ *Handler }

func (h *runPages) routes(r router) {
	r.Get("/api/runs", h.runsAPI)
	r.Get("/api/runs/{id}", h.runAPI)
	r.Post("/api/runs", h.runSaveAPI)
	r.Put("/api/runs/{id}", h.runSaveAPI)
	r.Delete("/api/runs/{id}", h.runDeleteAPI)
	r.Post("/api/runs/{id}/plan", h.runPlanAPI)
	r.Post("/api/runs/{id}/start", h.runStartAPI)
}

// runsAccess admits a signed-in account of at least role, which the route table
// already checked. write refuses a request that carries neither a token nor a
// session with its CSRF token.
func (h *runPages) runsAccess(w http.ResponseWriter, r *http.Request, role auth.Role) bool {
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

func runsStatus(err error) int {
	var invalid runs.Invalid
	switch {
	case errors.As(err, &invalid):
		return http.StatusBadRequest
	case errors.Is(err, runs.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, errRunScheduleSession):
		return http.StatusForbidden
	case errors.Is(err, runs.ErrActive), errors.Is(err, runs.ErrChanged), errors.Is(err, runs.ErrNotPlanned), errors.Is(err, runs.ErrFull):
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}

var errRunScheduleSession = errors.New("only an owner signed in with a browser session can save or change a schedule")

// runInput is a run as a form or the API sends it. An empty At means no
// schedule.
type runInput struct {
	Version int      `json:"version"`
	Name    string   `json:"name"`
	Action  string   `json:"action"`
	Stacks  []string `json:"stacks"`
	At      string   `json:"at"`
	Zone    string   `json:"zone"`
}

// saveRun checks a run against the stacks as they are and saves it. A schedule
// is standing authority, like a stack's: only a browser session gives, changes
// or removes it, and each stack has to admit the action.
func (h *runPages) saveRun(r *http.Request, id string, in runInput) (runs.Run, error) {
	run := runs.Run{ID: id, Version: in.Version, Name: in.Name, Action: in.Action}
	if in.At != "" {
		run.Schedule = &webhooks.DailySchedule{At: in.At, Zone: strings.TrimSpace(in.Zone)}
	}
	var old runs.View
	if id != "" {
		var err error
		if old, err = h.Runs.Get(r.Context(), id); err != nil {
			return run, err
		}
	}
	if (run.Schedule != nil || old.Schedule != nil) && !auth.CookieAuthenticated(r) {
		return run, errRunScheduleSession
	}
	if run.Schedule != nil && h.Webhooks == nil {
		return run, runs.Invalid("Schedules are not available. " + h.noWebhooks())
	}
	if len(in.Stacks) > runs.MaxStacks {
		in.Stacks = in.Stacks[:runs.MaxStacks+1]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	targets, _ := h.Triggers.(backupTargets)
	find := hosts.Finder(h.Stacks, h)
	for _, name := range in.Stacks {
		st, err := find(name)
		if err != nil {
			return run, runs.Invalid(noStackAt(name) + ".")
		}
		m := runs.Member{Stack: st.ID, Name: st.Name, Identity: webhooks.StackID(st.ID, st.CreatedAt)}
		if targets != nil {
			m.TargetID = targets.BackupTargetID(st)
		}
		if run.Schedule != nil {
			if run.Action == runs.Backup {
				_, backed, err := h.Deploys.RecipeBackup(st)
				if err != nil {
					return run, runs.Invalid("The backup of " + st.Name + " cannot be read.")
				}
				if !backed {
					return run, runs.Invalid(st.Name + " has no backup. Set one on its Backups tab.")
				}
			} else if h.Triggers == nil || h.Triggers.Validate(ctx, webhooks.Trigger{StackID: m.Identity, TargetID: m.TargetID, Action: run.Action}) != nil {
				return run, runs.Invalid(st.Name + " does not take a scheduled " + run.Action + ".")
			}
		}
		run.Stacks = append(run.Stacks, m)
	}
	return h.Runs.Save(run)
}

// person is who the audit log and records name for r.
func person(r *http.Request) runs.Person {
	p := runs.Person{By: auth.By(r.Context()), Name: auth.Identity(r), Via: "bearer"}
	if auth.CookieAuthenticated(r) {
		p.Via = "cookie"
	}
	if role := auth.RoleOf(r); role < auth.RoleOwner {
		p.Below = role.String()
	}
	return p
}

func (h *runPages) startRun(r *http.Request, id, execution string) error {
	return h.Runs.Start(r.Context(), id, execution, person(r), h.Auth.Standing(r, auth.RoleDeployer))
}

// named fills in what each of the run's stacks is called now. One that is gone
// keeps the name it was saved with.
func (h *runPages) named(run runs.Run) runs.Run {
	run.Stacks = slices.Clone(run.Stacks)
	for i := range run.Stacks {
		m := &run.Stacks[i]
		if st, err := h.Stacks.Get(m.Stack); err == nil {
			m.Name = st.Name
		}
		m.Name = cmp.Or(m.Name, string(m.Stack))
	}
	return run
}

// apiRun is a run as the API has it, with its stacks by name.
type apiRun struct {
	runs.View
	Stacks []apiMember `json:"stacks"`
}

type apiMember struct {
	Stack    string `json:"stack"`
	Host     string `json:"host,omitempty"`
	Identity string `json:"stack_id"`
	TargetID string `json:"target_id,omitempty"`
}

func (h *runPages) api(v runs.View) apiRun {
	out := apiRun{View: v, Stacks: []apiMember{}}
	for _, m := range h.named(v.Run).Stacks {
		member := apiMember{Stack: m.Name, Identity: m.Identity, TargetID: m.TargetID}
		if st, err := h.Stacks.Get(m.Stack); err == nil {
			member.Host = h.addressName(st.Host)
		}
		out.Stacks = append(out.Stacks, member)
	}
	// A step is by the name it had, and its ID is Brine's own.
	out.Executions = slices.Clone(out.Executions)
	for i := range out.Executions {
		out.Executions[i].Steps = slices.Clone(out.Executions[i].Steps)
		for j := range out.Executions[i].Steps {
			out.Executions[i].Steps[j].ID = ""
		}
	}
	return out
}

// ---------------------------------------------------------------- API

func runsError(w http.ResponseWriter, err error) {
	hooksReply(w, runsStatus(err), map[string]string{"error": strings.TrimSuffix(sentence(err.Error()), ".") + "."})
}

func (h *runPages) deleteRun(r *http.Request, id string, version int) error {
	v, err := h.Runs.Get(r.Context(), id)
	if err != nil {
		return err
	}
	if v.Schedule != nil && !auth.CookieAuthenticated(r) {
		return errRunScheduleSession
	}
	return h.Runs.Delete(id, version)
}

// runFor is v as ctx's request may see it. A token for chosen stacks sees a run
// only if every stack in it is one of them, and of its executions only those of
// the run as it is now: an earlier one may name other stacks.
func runFor(ctx context.Context, v runs.View) (runs.View, bool) {
	stacks, bound := auth.Bounds(ctx)
	if !bound {
		return v, true
	}
	for _, m := range v.Stacks {
		if !slices.ContainsFunc(stacks, func(s auth.BoundStack) bool { return webhooks.StackID(s.Ref(), s.Made) == m.Identity }) {
			return runs.View{}, false
		}
	}
	v.Executions = slices.DeleteFunc(v.Executions, func(e runs.Execution) bool { return e.RunVersion != v.Version })
	return v, true
}

func (h *runPages) runsAPI(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleViewer) {
		return
	}
	all, err := h.Runs.List()
	if err != nil {
		runsError(w, err)
		return
	}
	shown := []apiRun{}
	for _, v := range all {
		if v, ok := runFor(r.Context(), v); ok {
			shown = append(shown, h.api(v))
		}
	}
	hooksReply(w, http.StatusOK, map[string]any{"runs": shown})
}

func (h *runPages) runAPI(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleViewer) {
		return
	}
	v, err := h.Runs.Get(r.Context(), chi.URLParam(r, "id"))
	if err == nil {
		var ok bool
		if v, ok = runFor(r.Context(), v); !ok {
			err = runs.ErrNotFound
		}
	}
	if err != nil {
		runsError(w, err)
		return
	}
	hooksReply(w, http.StatusOK, h.api(v))
}

func (h *runPages) runSaveAPI(w http.ResponseWriter, r *http.Request) {
	var in runInput
	if !h.runsAccess(w, r, auth.RoleOwner) || !hooksDecode(w, r, &in) {
		return
	}
	run, err := h.saveRun(r, chi.URLParam(r, "id"), in)
	if err != nil {
		runsError(w, err)
		return
	}
	hooksReply(w, http.StatusOK, struct {
		runs.Run
		Stacks []apiMember `json:"stacks"`
	}{run, h.api(runs.View{Run: run}).Stacks})
}

func (h *runPages) runDeleteAPI(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleOwner) {
		return
	}
	version, _ := strconv.Atoi(r.URL.Query().Get("version"))
	if err := h.deleteRun(r, chi.URLParam(r, "id"), version); err != nil {
		runsError(w, err)
		return
	}
	hooksReply(w, http.StatusNoContent, nil)
}

func (h *runPages) runPlanAPI(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleDeployer) {
		return
	}
	e, err := h.Runs.Plan(r.Context(), chi.URLParam(r, "id"), person(r))
	if err != nil {
		runsError(w, err)
		return
	}
	hooksReply(w, http.StatusAccepted, map[string]string{"execution": e.ID})
}

func (h *runPages) runStartAPI(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Execution string `json:"execution"`
	}
	if !h.runsAccess(w, r, auth.RoleDeployer) || !hooksDecode(w, r, &in) {
		return
	}
	if err := h.startRun(r, chi.URLParam(r, "id"), in.Execution); err != nil {
		runsError(w, err)
		return
	}
	hooksReply(w, http.StatusAccepted, map[string]string{"execution": in.Execution})
}
