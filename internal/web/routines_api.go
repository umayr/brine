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
	r.Post("/api/routines/{id}/runs/{run}/answer", h.routineAnswer)
	r.Post("/api/routines/{id}/webhook", h.routineWebhookAdd)
	r.Delete("/api/routines/{id}/webhook", h.routineWebhookRemove)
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

var (
	errRoutineScheduleSession = errors.New("only an owner signed in with a browser session can change what a schedule or a webhook starts")
	errRoutineHookExists      = errors.New("this routine has a webhook; remove it to make another")
)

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
		errors.Is(err, routines.ErrNotContinuable), errors.Is(err, routines.ErrNotRunning), errors.Is(err, routines.ErrFull), errors.Is(err, settingsfile.ErrSet),
		errors.Is(err, routines.ErrNotAsked), errors.Is(err, routines.ErrStillUnknown), errors.Is(err, routines.ErrStillRunning), errors.Is(err, errRoutineHookExists):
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

// startsByItself reports whether the routine has a schedule or an address, so
// that saving it changes what Brine does without a person. Where the addresses
// cannot be read, it may have one.
func (h *Handler) startsByItself(ctx context.Context, v routines.View) (hooked, itself bool, err error) {
	if h.Webhooks != nil && v.ID != "" {
		hook, err := h.Webhooks.RoutineHook(ctx, v.ID)
		if err != nil {
			return false, false, err
		}
		hooked = hook != nil
	}
	return hooked, hooked || v.Schedule != nil || h.WebhooksFailed && v.ID != "", nil
}

// saveRoutine checks a routine against the stacks as they are and saves it. A
// schedule and a webhook are standing authority, like a stack's: only a browser
// session gives, changes or removes them, and each stack has to admit its
// action.
func (h *Handler) saveRoutine(r *http.Request, id string, in routineInput) (routines.Routine, error) {
	routine := routines.Routine{ID: id, Version: in.Version, Name: in.Name, Schedule: in.Schedule}
	var old routines.View
	if id != "" {
		var err error
		if old, err = h.Routines.Get(r.Context(), id); err != nil {
			return routine, err
		}
	}
	hooked, itself, err := h.startsByItself(r.Context(), old)
	if err != nil {
		return routine, err
	}
	if (routine.Schedule != nil || itself) && !auth.CookieAuthenticated(r) {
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
	if routine.Schedule != nil || hooked {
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
	hooked, itself, err := h.startsByItself(r.Context(), v)
	if err != nil {
		return err
	}
	if itself && !auth.CookieAuthenticated(r) {
		return errRoutineScheduleSession
	}
	if err := h.Routines.Delete(id, version); err != nil || !hooked {
		return err
	}
	// Left behind, it would start nothing: its routine is gone.
	return h.Webhooks.DeleteRoutineHook(r.Context(), id)
}

// addRoutineWebhook makes the routine's address and returns its path and
// secret. It is an owner's, in a browser session, and each stack has to admit
// its action as for a schedule.
func (h *Handler) addRoutineWebhook(r *http.Request, id string) (path, secret string, err error) {
	if !auth.CookieAuthenticated(r) {
		return "", "", errRoutineScheduleSession
	}
	v, err := h.Routines.Get(r.Context(), id)
	if err != nil {
		return "", "", err
	}
	if h.Webhooks == nil {
		return "", "", routines.Invalid("Webhooks are not available. " + h.noWebhooks())
	}
	if err := h.admitsSchedule(r.Context(), v.Routine); err != nil {
		return "", "", err
	}
	hook, secret, err := h.Webhooks.AddRoutineHook(r.Context(), id, v.Name)
	if errors.Is(err, webhooks.ErrConflict) {
		err = errRoutineHookExists
	}
	if err != nil {
		return "", "", err
	}
	return "/hooks/" + hook.ID, secret, nil
}

func (h *Handler) removeRoutineWebhook(r *http.Request, id string) error {
	if !auth.CookieAuthenticated(r) {
		return errRoutineScheduleSession
	}
	if _, err := h.Routines.Get(r.Context(), id); err != nil {
		return err
	}
	if h.Webhooks == nil {
		return routines.Invalid("Webhooks are not available. " + h.noWebhooks())
	}
	return h.Webhooks.DeleteRoutineHook(r.Context(), id)
}

// answerRoutine is a person's answer to a run that asks. Whoever answers needs
// what starting it needs, which is asked again before each item.
func (h *Handler) answerRoutine(r *http.Request, id, run string, q routines.Question, answer string) error {
	return h.Routines.Answer(r.Context(), id, run, q, answer, h.sender(r), h.Auth.Standing(r, auth.RoleDeployer))
}

// sender is person with what is needed to ask, after a restart, whether they
// still may.
func (h *Handler) sender(r *http.Request) routines.Person {
	p := person(r)
	p.Grant, _ = h.Auth.Grant(r.Context())
	return p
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
	return h.Routines.Start(r.Context(), id, run, h.sender(r), h.Auth.Standing(r, auth.RoleDeployer))
}

// ---------------------------------------------------------------- API

type apiRoutine struct {
	routines.Routine
	Steps []stepInput `json:"steps"`
}

type apiRoutineView struct {
	apiRoutine
	Runs []routines.Run `json:"runs"`
	// Webhook is the routine's address, which only an owner is told.
	Webhook string `json:"webhook,omitempty"`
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
	out := apiRoutineView{apiRoutine: h.stepRefs(v.Routine), Runs: slices.Clone(v.Runs)}
	// An item is by the name it had. Its ID, what was reviewed and the
	// standing kept of a person are Brine's own.
	for i := range out.Runs {
		out.Runs[i].Person.Grant = auth.Grant{}
		out.Runs[i].Items = slices.Clone(out.Runs[i].Items)
		for j := range out.Runs[i].Items {
			out.Runs[i].Items[j].ID, out.Runs[i].Items[j].Reviewed = "", ""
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
			out, err := h.shownRoutine(r, v)
			if err != nil {
				routinesError(w, err)
				return
			}
			shown = append(shown, out)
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
	out, err := h.shownRoutine(r, v)
	if err != nil {
		routinesError(w, err)
		return
	}
	hooksReply(w, http.StatusOK, out)
}

// shownRoutine is the routine as r is answered with it.
func (h *routineAPI) shownRoutine(r *http.Request, v routines.View) (apiRoutineView, error) {
	out := h.apiRoutine(v)
	if auth.RoleOf(r) < auth.RoleOwner || h.Webhooks == nil {
		return out, nil
	}
	hook, err := h.Webhooks.RoutineHook(r.Context(), v.ID)
	if hook != nil {
		out.Webhook = "/hooks/" + hook.ID
	}
	return out, err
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

func (h *routineAPI) routineAnswer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		// Question and Item are those of the run that is answered.
		Question int    `json:"question"`
		Item     int    `json:"item"`
		Answer   string `json:"answer"`
	}
	if !h.routineAccess(w, r, auth.RoleDeployer) || !hooksDecode(w, r, &in) {
		return
	}
	run := chi.URLParam(r, "run")
	routineSent(w, run, h.answerRoutine(r, chi.URLParam(r, "id"), run, routines.Question{Number: in.Question, Item: in.Item}, in.Answer))
}

func (h *routineAPI) routineWebhookAdd(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleOwner) {
		return
	}
	path, secret, err := h.addRoutineWebhook(r, chi.URLParam(r, "id"))
	if err != nil {
		routinesError(w, err)
		return
	}
	hooksReply(w, http.StatusCreated, map[string]string{"webhook": path, "secret": secret})
}

func (h *routineAPI) routineWebhookRemove(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleOwner) {
		return
	}
	if err := h.removeRoutineWebhook(r, chi.URLParam(r, "id")); err != nil {
		routinesError(w, err)
		return
	}
	hooksReply(w, http.StatusNoContent, nil)
}
