package web

// Runs: one action over several stacks, by hand or daily. The runs package
// keeps and works through them; these are its pages and API. Saving a run is an
// owner's; planning and starting one needs what the action needs on a stack.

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
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/webhooks"
)

// EnableRuns is startup-only, before requests are served.
func (h *Handler) EnableRuns(s *runs.Service) { h.runs = s }

func (h *Handler) mountRuns(r chi.Router) {
	r.Get("/runs", h.runList)
	r.Get("/runs/{id}", h.runPage)
	r.Get("/web/runs/{id}", h.runPanel)
	r.Post("/web/runs", h.runSaveForm)
	r.Post("/web/runs/{id}", h.runSaveForm)
	r.Post("/web/runs/{id}/delete", h.runDeleteForm)
	r.Post("/web/runs/{id}/plan", h.runPlanForm)
	r.Post("/web/runs/{id}/start", h.runStartForm)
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
func (h *Handler) runsAccess(w http.ResponseWriter, r *http.Request, role auth.Role) bool {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case !auth.Authenticated(r):
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
	case !auth.IsAccount(r) || auth.RoleOf(r) < role:
		http.Error(w, "Your account may not do this", http.StatusForbidden)
	case h.runs == nil:
		http.Error(w, "Runs are not available", http.StatusServiceUnavailable)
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
func (h *Handler) saveRun(r *http.Request, id string, in runInput) (runs.Run, error) {
	run := runs.Run{ID: id, Version: in.Version, Name: in.Name, Action: in.Action}
	if in.At != "" {
		run.Schedule = &webhooks.DailySchedule{At: in.At, Zone: strings.TrimSpace(in.Zone)}
	}
	var old runs.View
	if id != "" {
		var err error
		if old, err = h.runs.Get(r.Context(), id); err != nil {
			return run, err
		}
	}
	if (run.Schedule != nil || old.Schedule != nil) && !auth.CookieAuthenticated(r) {
		return run, errRunScheduleSession
	}
	if run.Schedule != nil && h.webhooks == nil {
		return run, runs.Invalid("A schedule needs webhooks to be enabled in the server configuration.")
	}
	if len(in.Stacks) > runs.MaxStacks {
		in.Stacks = in.Stacks[:runs.MaxStacks+1]
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	targets, _ := h.webhookDispatcher.(backupTargets)
	for _, name := range in.Stacks {
		st, err := h.store.Get(name)
		if err != nil {
			return run, runs.Invalid("There is no stack named " + strconv.Quote(name) + ".")
		}
		m := runs.Member{Stack: st.Name, StackID: webhooks.StackID(st.Name, st.CreatedAt)}
		if targets != nil {
			m.TargetID = targets.BackupTargetID(st)
		}
		if run.Schedule != nil {
			if run.Action == runs.Backup {
				if t, err := h.webhooks.BackupTrigger(ctx, m.StackID); err != nil || t == nil {
					return run, runs.Invalid(st.Name + " has no backup job set up on its Backups tab.")
				}
			} else if h.webhookDispatcher == nil || h.webhookDispatcher.Validate(ctx, webhooks.Trigger{StackID: m.StackID, TargetID: m.TargetID, Action: run.Action}) != nil {
				return run, runs.Invalid(st.Name + " does not take a scheduled " + run.Action + ".")
			}
		}
		run.Stacks = append(run.Stacks, m)
	}
	return h.runs.Save(run)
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

func (h *Handler) startRun(r *http.Request, id, execution string) error {
	allowed := func() bool { return true }
	if h.auth != nil {
		allowed = h.auth.Standing(r, auth.RoleDeployer)
	}
	return h.runs.Start(r.Context(), id, execution, person(r), allowed)
}

// ---------------------------------------------------------------- words

var runActionWords = map[string]string{runs.Deploy: "Deploy", runs.Update: "Update", runs.Restart: "Restart", runs.Stop: "Stop", runs.Start: "Start", runs.Backup: "Back up"}

// stepStates are a step's state as a tone and a word. Anything else is unknown.
var stepStates = map[runs.State][2]string{
	runs.Pending: {"neutral", "Not started"}, runs.Planned: {"neutral", "Planned"}, runs.Running: {"run", "Running"},
	runs.UpToDate: {"ok", "Up to date"}, runs.Skipped: {"neutral", "Skipped: stopped"}, runs.Succeeded: {"ok", "Succeeded"}, runs.Failed: {"err", "Failed"},
	runs.Refused: {"err", "Refused"}, runs.Waiting: {"warn", "Waits for a second person"}, runs.NotRun: {"neutral", "Not run"},
}

var executionStates = map[runs.State][2]string{
	runs.Planning: {"run", "Planning"}, runs.Planned: {"neutral", "Planned, not started"}, runs.Blocked: {"err", "Cannot be started"},
	runs.Running: {"run", "Running"}, runs.Done: {"ok", "Done"}, runs.Stopped: {"err", "Stopped"},
	runs.Interrupted: {"warn", "Interrupted: Brine stopped"}, runs.Skipped: {"warn", "Skipped"},
}

func stateWords[S ~string](table map[S][2]string, state S) (string, string) {
	if w, ok := table[state]; ok {
		return w[0], w[1]
	}
	return "unknown", "Unknown"
}

// runReasons are the reasons a run has and a stack's backup does not.
var runReasons = map[string]string{
	"stack_gone":             "The stack was deleted. Edit the run.",
	"not_allowed":            "Whoever started the run was signed out or may no longer do this.",
	"no_backup_schedule":     "No backup job is set up on the stack's Backups tab.",
	"backup_schedule_off":    "The stack's backup schedule is off.",
	"backup_unreadable":      "The stack's backup schedule cannot be read.",
	"schedules_off":          "Backups and schedules need webhooks to be enabled.",
	"files_changed":          "The stack's files changed since the plan.",
	"bindings_changed":       "The stack's secret bindings changed since the plan.",
	"review_replaced":        "The stack was planned again since.",
	"waiting_for_approval":   "Another person has to approve it on the stack's page.",
	"stopped":                "It keeps its version until you press Update on its page.",
	"no_containers":          "It has no containers.",
	"state_unknown":          "Whether it is stopped cannot be read, so nothing was sent.",
	"not_recorded":           "The run could not be saved, so nothing more was sent.",
	"rolled_back":            "The update failed and the previous containers are back.",
	"execution_failed":       "It did not succeed. See the stack's History.",
	"trigger_target_changed": "The stack moved to another target. Save the run again.",
	"schedule_busy":          "An earlier run or request has no confirmed end.",
}

func runReason(reason, words string) string {
	switch {
	case words != "":
		return words
	case reason == "":
		return ""
	}
	if why, ok := runReasons[reason]; ok {
		return why
	}
	if why, ok := backupReasons[reason]; ok {
		return why
	}
	return "Reason: " + reason + "."
}

// ---------------------------------------------------------------- pages

type runStepView struct {
	runs.Step
	Tone, Label, Why string
}

type runExecutionView struct {
	runs.Execution
	Tone, Label, Why string
	Rows             []runStepView
}

func executionView(e runs.Execution) runExecutionView {
	v := runExecutionView{Execution: e, Why: runReason(e.Reason, "")}
	v.Tone, v.Label = stateWords(executionStates, e.State)
	for _, s := range e.Steps {
		row := runStepView{Step: s, Why: runReason(s.Reason, s.Words)}
		row.Tone, row.Label = stateWords(stepStates, s.State)
		if s.Reason == deploys.StackNoContainers {
			row.Label = "Skipped: not running"
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}

type runRow struct {
	runs.View
	ActionWord string
	Last       *runExecutionView
}

func row(v runs.View) runRow {
	out := runRow{View: v, ActionWord: runActionWords[v.Action]}
	if len(v.Executions) > 0 {
		last := executionView(v.Executions[0])
		out.Last = &last
	}
	return out
}

// runForm is the values of the form that saves a run.
type runForm struct {
	Action, Name, At, Zone, RunAction, CSRF string
	Version                                 int
	// Stacks are the run's, in its order, and then every other one.
	Stacks []runPick
}

type runPick struct {
	Name   string
	Picked bool
}

type runListData struct {
	pageData
	Runs  []runRow
	Error string
	// Unreadable says the saved runs cannot be read, so none is listed.
	Unreadable bool
	Form       runForm
	// Open shows the new run's form, filled from a group.
	Open bool
}

type runPageData struct {
	pageData
	Run     runRow
	Error   string
	Panel   runPanelData
	History []runExecutionView
	Form    runForm
}

type runPanelData struct {
	ID, CSRF string
	Version  int
	Active   bool
	Current  *runExecutionView
	// CanStart is set on the plan this person may start.
	CanStart bool
	may
}

func (h *Handler) runForm(r *http.Request, run runs.Run) runForm {
	f := runForm{Action: "/web/runs", Name: run.Name, RunAction: run.Action, Version: run.Version, CSRF: h.csrf(r), Zone: "UTC"}
	if run.ID != "" {
		f.Action += "/" + run.ID
	}
	if run.Schedule != nil {
		f.At, f.Zone = run.Schedule.At, run.Schedule.Zone
	}
	names := make([]string, len(run.Stacks))
	for i, m := range run.Stacks {
		names[i] = m.Stack
	}
	var others []string
	if all, err := h.store.List(); err == nil {
		for _, st := range all {
			others = append(others, st.Name)
		}
		slices.Sort(others)
	}
	f.Stacks = picks(names, others)
	return f
}

// picks is the picked names in their order and then the others.
func picks(picked, others []string) (out []runPick) {
	for _, name := range picked {
		out = append(out, runPick{name, true})
	}
	for _, name := range others {
		if !slices.Contains(picked, name) {
			out = append(out, runPick{Name: name})
		}
	}
	return out
}

// typed keeps what a refused save had typed.
func (f runForm) typed(in runInput) runForm {
	others := make([]string, len(f.Stacks))
	for i, s := range f.Stacks {
		others[i] = s.Name
	}
	f.Name, f.RunAction, f.Stacks, f.At, f.Zone = in.Name, in.Action, picks(in.Stacks, others), in.At, in.Zone
	return f
}

func (h *Handler) renderRunList(w http.ResponseWriter, r *http.Request, code int, problem string, typed *runInput) {
	d := &runListData{pageData: pageData{Page: "runs"}, Error: problem}
	all, err := h.runs.List()
	d.Unreadable = err != nil
	for _, v := range all {
		d.Runs = append(d.Runs, row(v))
	}
	d.Form = h.runForm(r, runs.Run{Action: runs.Update})
	if id := r.URL.Query().Get("group"); id != "" && typed == nil {
		from, err := h.groupRun(id, r.URL.Query().Get("action"), all)
		if err != nil {
			d.Error = sentence(err.Error()) + "."
		} else {
			d.Form, d.Open = h.runForm(r, from), true
		}
	}
	if typed != nil {
		d.Form = d.Form.typed(*typed)
	}
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	h.render(w, r, "runs/index.html", d)
}

func (h *Handler) runList(w http.ResponseWriter, r *http.Request) {
	if h.runsAccess(w, r, auth.RoleViewer) {
		h.renderRunList(w, r, http.StatusOK, "", nil)
	}
}

func (h *Handler) panel(r *http.Request, v runs.View) runPanelData {
	p := runPanelData{ID: v.ID, Version: v.Version, Active: v.Active(), CSRF: h.csrf(r), may: mayOf(r)}
	if len(v.Executions) > 0 {
		e := executionView(v.Executions[0])
		p.Current = &e
		p.CanStart = p.CanRun() && e.State == runs.Planned && e.RunVersion == v.Version && e.Person.By == auth.By(r.Context())
	}
	return p
}

func (h *Handler) renderRun(w http.ResponseWriter, r *http.Request, id string, code int, problem string, typed *runInput) {
	v, err := h.runs.Get(r.Context(), id)
	if err != nil {
		http.Error(w, sentence(err.Error())+".", runsStatus(err))
		return
	}
	d := &runPageData{pageData: pageData{Page: "runs", ParentHref: "/runs"}, Run: row(v), Error: problem, Panel: h.panel(r, v), Form: h.runForm(r, v.Run)}
	for i := 1; i < len(v.Executions); i++ {
		d.History = append(d.History, executionView(v.Executions[i]))
	}
	if typed != nil {
		d.Form = d.Form.typed(*typed)
	}
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	h.render(w, r, "runs/show.html", d)
}

func (h *Handler) runPage(w http.ResponseWriter, r *http.Request) {
	if h.runsAccess(w, r, auth.RoleViewer) {
		h.renderRun(w, r, chi.URLParam(r, "id"), http.StatusOK, "", nil)
	}
}

// runPanel is the newest execution, which the page asks for while one is
// planned or running. It reads what Brine holds and asks no host.
func (h *Handler) runPanel(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleViewer) {
		return
	}
	v, err := h.runs.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, sentence(err.Error())+".", runsStatus(err))
		return
	}
	h.renderPartial(w, r, "run-panel", h.panel(r, v))
}

func readRunForm(w http.ResponseWriter, r *http.Request) (runInput, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "The request could not be read. Nothing was saved.", http.StatusBadRequest)
		return runInput{}, false
	}
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	return runInput{
		Version: version, Name: r.PostFormValue("name"), Action: r.PostFormValue("action"),
		Stacks: r.PostForm["stack"],
		At:     r.PostFormValue("at"), Zone: r.PostFormValue("zone"),
	}, true
}

func (h *Handler) runSaveForm(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleOwner) {
		return
	}
	in, ok := readRunForm(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	run, err := h.saveRun(r, id, in)
	switch {
	case err == nil:
		http.Redirect(w, r, "/runs/"+run.ID, http.StatusSeeOther)
	case id == "":
		h.renderRunList(w, r, runsStatus(err), sentence(err.Error()), &in)
	default:
		h.renderRun(w, r, id, runsStatus(err), sentence(err.Error()), &in)
	}
}

// runAction does what a button of a run's page asks and goes back to it, or
// shows the page saying why not.
func (h *Handler) runAction(w http.ResponseWriter, r *http.Request, to string, do func() error) {
	if err := do(); err != nil {
		h.renderRun(w, r, chi.URLParam(r, "id"), runsStatus(err), sentence(err.Error()), nil)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (h *Handler) runDeleteForm(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleOwner) {
		return
	}
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	h.runAction(w, r, "/runs", func() error { return h.deleteRun(r, chi.URLParam(r, "id"), version) })
}

func (h *Handler) deleteRun(r *http.Request, id string, version int) error {
	v, err := h.runs.Get(r.Context(), id)
	if err != nil {
		return err
	}
	if v.Schedule != nil && !auth.CookieAuthenticated(r) {
		return errRunScheduleSession
	}
	return h.runs.Delete(id, version)
}

func (h *Handler) runPlanForm(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleDeployer) {
		return
	}
	id := chi.URLParam(r, "id")
	h.runAction(w, r, "/runs/"+id, func() error {
		_, err := h.runs.Plan(r.Context(), id, person(r))
		return err
	})
}

func (h *Handler) runStartForm(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleDeployer) {
		return
	}
	id := chi.URLParam(r, "id")
	h.runAction(w, r, "/runs/"+id, func() error { return h.startRun(r, id, r.PostFormValue("execution")) })
}

// ---------------------------------------------------------------- API

func runsError(w http.ResponseWriter, err error) {
	hooksReply(w, runsStatus(err), map[string]string{"error": sentence(err.Error()) + "."})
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
		if !slices.ContainsFunc(stacks, func(s auth.BoundStack) bool { return webhooks.StackID(s.Name, s.Made) == m.StackID }) {
			return runs.View{}, false
		}
	}
	v.Executions = slices.DeleteFunc(v.Executions, func(e runs.Execution) bool { return e.RunVersion != v.Version })
	return v, true
}

func (h *Handler) runsAPI(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleViewer) {
		return
	}
	all, err := h.runs.List()
	if err != nil {
		runsError(w, err)
		return
	}
	shown := []runs.View{}
	for _, v := range all {
		if v, ok := runFor(r.Context(), v); ok {
			shown = append(shown, v)
		}
	}
	hooksReply(w, http.StatusOK, map[string]any{"runs": shown})
}

func (h *Handler) runAPI(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleViewer) {
		return
	}
	v, err := h.runs.Get(r.Context(), chi.URLParam(r, "id"))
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
	hooksReply(w, http.StatusOK, v)
}

func (h *Handler) runSaveAPI(w http.ResponseWriter, r *http.Request) {
	var in runInput
	if !h.runsAccess(w, r, auth.RoleOwner) || !hooksDecode(w, r, &in) {
		return
	}
	run, err := h.saveRun(r, chi.URLParam(r, "id"), in)
	if err != nil {
		runsError(w, err)
		return
	}
	hooksReply(w, http.StatusOK, run)
}

func (h *Handler) runDeleteAPI(w http.ResponseWriter, r *http.Request) {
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

func (h *Handler) runPlanAPI(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleDeployer) {
		return
	}
	e, err := h.runs.Plan(r.Context(), chi.URLParam(r, "id"), person(r))
	if err != nil {
		runsError(w, err)
		return
	}
	hooksReply(w, http.StatusAccepted, map[string]string{"execution": e.ID})
}

func (h *Handler) runStartAPI(w http.ResponseWriter, r *http.Request) {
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
