package web

// Runs: one action over several stacks, by hand or daily. The runs package
// keeps and works through them; these are its pages and API. Saving a run is an
// owner's; planning and starting one needs what the action needs on a stack.

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hosts"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/webhooks"
)

// runPages do one thing to several stacks, in an order.
type runPages struct{ *Handler }

func (h *runPages) routes(r router) {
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
				t, err := h.Webhooks.BackupTrigger(ctx, m.Identity)
				backed := t != nil
				if err == nil && !backed {
					_, backed, err = h.Deploys.RecipeBackup(st)
				}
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
	runs.Running: {"run", "Running"}, runs.Done: {"ok", "Succeeded"}, runs.Stopped: {"err", "Stopped"},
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
	"no_backup":              "The stack has no backup. Set one on its Backups tab.",
	"backup_schedule_off":    "The stack's backup schedule is off.",
	"backup_unreadable":      "The stack's backup cannot be read.",
	"schedules_off":          "Backups and schedules are not available here. Brine's log says why.",
	"files_changed":          "The stack's files changed since the plan.",
	"bindings_changed":       "The stack's secret bindings changed since the plan.",
	"review_replaced":        "The stack was planned again since.",
	"waiting_for_approval":   "Another person has to approve it on the stack's page.",
	"stopped":                "It keeps its version until you press Update on its page.",
	"no_containers":          "It has no containers.",
	"state_unknown":          "Whether it is stopped cannot be read, so nothing was sent.",
	"not_recorded":           "The run could not be saved, so nothing more was sent.",
	"rolled_back":            "The update failed and the previous containers are back.",
	"execution_failed":       "Failed. See the stack's History.",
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
	if why, ok := findings.BackupReasons[reason]; ok {
		return why
	}
	return "Reason: " + reason + "."
}

// ---------------------------------------------------------------- pages

type runStepView struct {
	At string // the stack's "host/name"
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

// runForm is the values of the form that saves a run.
type runForm struct {
	Action, Name, At, Zone, RunAction, CSRF string
	Version                                 int
	// Stacks are the run's, in its order, and then every other one.
	Stacks []runPick
}

// runPick is a stack of the form: At is its "host/name", which the form sends.
type runPick struct {
	At, Label string
	Picked    bool
}

type runListData struct {
	pageData
	Runs  []runRow
	Error string
	// Unreadable says the saved runs cannot be read, so none is listed.
	Unreadable bool
	Form       runForm
	// Open shows the new run's form.
	Open bool
}

type runPageData struct {
	pageData
	Run     runRow
	Error   string
	Panel   runPanelData
	History []runExecutionView
	Form    runForm
	Order   []stackLink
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

func (h *runPages) runForm(r *http.Request, run runs.Run) runForm {
	run = h.named(run)
	f := runForm{Action: "/web/runs", Name: run.Name, RunAction: run.Action, Version: run.Version, CSRF: h.csrf(r)}
	if run.ID != "" {
		f.Action += "/" + run.ID
	}
	if run.Schedule != nil {
		f.At, f.Zone = run.Schedule.At, run.Schedule.Zone
	}
	names := make([]string, len(run.Stacks))
	for i, m := range run.Stacks {
		names[i] = m.Name
		if st, err := h.Stacks.Get(m.Stack); err == nil {
			names[i] = h.at(st)
		}
	}
	var others []string
	if all, err := h.Stacks.List(); err == nil {
		for _, st := range all {
			others = append(others, h.at(st))
		}
		slices.Sort(others)
	}
	f.Stacks = picks(names, others)
	return f
}

// picks is the picked names in their order and then the others.
func picks(picked, others []string) (out []runPick) {
	for _, name := range picked {
		out = append(out, runPick{At: name, Picked: true})
	}
	for _, name := range others {
		if !slices.Contains(picked, name) {
			out = append(out, runPick{At: name})
		}
	}
	return out
}

// labelPicks names each stack of the form as pages name it.
func (h *runPages) labelPicks(picked []runPick) {
	find := hosts.Finder(h.Stacks, h)
	for i := range picked {
		picked[i].Label = picked[i].At
		if st, err := find(picked[i].At); err == nil {
			picked[i].Label = h.label(st)
		}
	}
}

// stepLinks gives each step the "host/name" its stack has now.
func (h *runPages) stepLinks(e runExecutionView) runExecutionView {
	for i := range e.Rows {
		row := &e.Rows[i]
		row.At = h.refOf(row.Step.Ref(), row.Host, row.Stack)
	}
	return e
}

// order is the run's stacks in its order, each with its link; one that is gone
// has none.
func (h *runPages) order(run runs.Run) (out []stackLink) {
	for _, m := range h.named(run).Order() {
		link := stackLink{Name: m.Name}
		if st, err := h.Stacks.Get(m.Stack); err == nil {
			link = h.link(st)
		}
		out = append(out, link)
	}
	return out
}

// typed keeps what a refused save had typed.
func (f runForm) typed(in runInput) runForm {
	others := make([]string, len(f.Stacks))
	for i, s := range f.Stacks {
		others[i] = s.At
	}
	f.Name, f.RunAction, f.Stacks, f.At, f.Zone = in.Name, in.Action, picks(in.Stacks, others), in.At, in.Zone
	return f
}

func (h *runPages) renderRunList(w http.ResponseWriter, r *http.Request, code int, problem string, typed *runInput) {
	d := &runListData{pageData: h.head(r, "runs"), Error: problem, Open: typed != nil || r.URL.Query().Has("new")}
	all, err := h.Runs.List()
	d.Unreadable = err != nil
	for _, v := range all {
		d.Runs = append(d.Runs, row(v))
	}
	d.Form = h.runForm(r, runs.Run{Action: runs.Update})
	if id := r.URL.Query().Get("group"); id != "" && typed == nil {
		from, err := h.groups.groupRun(id, r.URL.Query().Get("action"), all)
		if err != nil {
			d.Error = strings.TrimSuffix(sentence(err.Error()), ".") + "."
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
	h.labelPicks(d.Form.Stacks)
	h.render(w, "runs/index.html", d)
}

func (h *runPages) runList(w http.ResponseWriter, r *http.Request) {
	if h.runsAccess(w, r, auth.RoleViewer) {
		h.renderRunList(w, r, http.StatusOK, "", nil)
	}
}

func (h *runPages) panel(r *http.Request, v runs.View) runPanelData {
	p := runPanelData{ID: v.ID, Version: v.Version, Active: v.Active(), CSRF: h.csrf(r), may: mayOf(r)}
	if len(v.Executions) > 0 {
		e := h.stepLinks(executionView(v.Executions[0]))
		p.Current = &e
		p.CanStart = p.CanRun() && e.State == runs.Planned && e.RunVersion == v.Version && e.Person.By == auth.By(r.Context())
	}
	return p
}

func (h *runPages) renderRun(w http.ResponseWriter, r *http.Request, id string, code int, problem string, typed *runInput) {
	v, err := h.Runs.Get(r.Context(), id)
	if err != nil {
		http.Error(w, sentence(err.Error())+".", runsStatus(err))
		return
	}
	d := &runPageData{pageData: h.head(r, "runs").under("/runs"), Run: row(runs.View{Run: h.named(v.Run), Executions: v.Executions}), Error: problem, Panel: h.panel(r, v), Form: h.runForm(r, v.Run), Order: h.order(v.Run)}
	for i := 1; i < len(v.Executions); i++ {
		d.History = append(d.History, h.stepLinks(executionView(v.Executions[i])))
	}
	if typed != nil {
		d.Form = d.Form.typed(*typed)
	}
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	h.labelPicks(d.Form.Stacks)
	h.render(w, "runs/show.html", d)
}

func (h *runPages) runPage(w http.ResponseWriter, r *http.Request) {
	if h.runsAccess(w, r, auth.RoleViewer) {
		h.renderRun(w, r, chi.URLParam(r, "id"), http.StatusOK, "", nil)
	}
}

// runPanel is the newest execution, which the page asks for while one is
// planned or running. It reads what Brine holds and asks no host.
func (h *runPages) runPanel(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleViewer) {
		return
	}
	v, err := h.Runs.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, sentence(err.Error())+".", runsStatus(err))
		return
	}
	h.render(w, "run-panel", h.panel(r, v))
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

func (h *runPages) runSaveForm(w http.ResponseWriter, r *http.Request) {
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
func (h *runPages) runAction(w http.ResponseWriter, r *http.Request, to string, do func() error) {
	if err := do(); err != nil {
		h.renderRun(w, r, chi.URLParam(r, "id"), runsStatus(err), sentence(err.Error()), nil)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (h *runPages) runDeleteForm(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleOwner) {
		return
	}
	version, _ := strconv.Atoi(r.PostFormValue("version"))
	h.runAction(w, r, "/runs", func() error { return h.deleteRun(r, chi.URLParam(r, "id"), version) })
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

func (h *runPages) runPlanForm(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleDeployer) {
		return
	}
	id := chi.URLParam(r, "id")
	h.runAction(w, r, "/runs/"+id, func() error {
		_, err := h.Runs.Plan(r.Context(), id, person(r))
		return err
	})
}

func (h *runPages) runStartForm(w http.ResponseWriter, r *http.Request) {
	if !h.runsAccess(w, r, auth.RoleDeployer) {
		return
	}
	id := chi.URLParam(r, "id")
	h.runAction(w, r, "/runs/"+id, func() error { return h.startRun(r, id, r.PostFormValue("execution")) })
}

// ---------------------------------------------------------------- API

func runsError(w http.ResponseWriter, err error) {
	hooksReply(w, runsStatus(err), map[string]string{"error": strings.TrimSuffix(sentence(err.Error()), ".") + "."})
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
