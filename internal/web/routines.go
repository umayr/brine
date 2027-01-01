package web

// Routines: steps over several stacks, in order, by hand or on a schedule. The
// routines package keeps and works through them; these are its pages. Saving one
// is an owner's; planning, running and stopping one needs a deployer.

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// RoutineService keeps the saved routines and works through them.
type RoutineService interface {
	List() ([]routines.View, error)
	Get(ctx context.Context, id string) (routines.View, error)
	Delete(id string, version int) error
	Plan(ctx context.Context, id string, who routines.Person) (routines.Run, error)
	Continue(ctx context.Context, id, run string, who routines.Person) (routines.Run, error)
	Start(ctx context.Context, id, run string, who routines.Person, allowed func() bool) error
	Halt(id, run string) error
	Save(in routines.Routine) (routines.Routine, error)
}

type routinePages struct{ *Handler }

func (h *routinePages) routes(r router) {
	r.Get("/routines", h.list)
	r.Get("/routines/new", h.newForm)
	r.Get("/routines/{id}", h.show)
	r.Get("/routines/{id}/edit", h.editForm)
	r.Get("/web/routines/{id}", h.panelPart)
	r.Post("/web/routines", h.save)
	r.Post("/web/routines/{id}", h.save)
	r.Post("/web/routines/{id}/delete", h.delete)
	r.Post("/web/routines/{id}/plan", h.plan)
	r.Post("/web/routines/{id}/start", h.start)
	r.Post("/web/routines/{id}/continue", h.goOn)
	r.Post("/web/routines/{id}/stop", h.stop)
}

// routinePerson is who the audit log and records name for r.
func routinePerson(r *http.Request) routines.Person {
	p := routines.Person{By: auth.By(r.Context()), Name: auth.Identity(r), Via: "bearer"}
	if auth.CookieAuthenticated(r) {
		p.Via = "cookie"
	}
	if role := auth.RoleOf(r); role < auth.RoleOwner {
		p.Below = role.String()
	}
	return p
}

// ---------------------------------------------------------------- words

// routineLooks are a state's mark and words, of a run and of an item. Any other
// state is unknown.
var routineLooks = map[routines.State][2]string{
	routines.Planning: {"running", "planning"}, routines.Planned: {"off", "planned"}, routines.Blocked: {"wrong", "blocked"},
	routines.Running: {"running", "running"}, routines.Done: {"done", "done"}, routines.Failed: {"wrong", "failed"},
	routines.Stopped: {"off", "stopped"}, routines.Interrupted: {"wrong", "interrupted"}, routines.Skipped: {"off", "skipped"},
	routines.Pending: {"off", "not started"}, routines.UpToDate: {"off", "up to date"}, routines.Succeeded: {"done", "done"},
	routines.Refused: {"wrong", "refused"}, routines.Waiting: {"waiting", "needs approval"}, routines.NotRun: {"off", "not run"},
}

func routineLook(s routines.State) (mark, word string) {
	if l, ok := routineLooks[s]; ok {
		return l[0], l[1]
	}
	return "unknown", "unknown"
}

// routineActions are what each action is called: as a button would say it, and
// as one of several in a count.
var routineActions = map[string]struct{ verb, noun string }{
	routines.Deploy: {"Deploy", "deploy"}, routines.Update: {"Update", "update"}, routines.Restart: {"Restart", "restart"},
	routines.Stop: {"Stop", "stop"}, routines.Start: {"Start", "start"}, routines.Backup: {"Back up", "backup"}, routines.Job: {"Job", "job"},
}

// routineReasons are the reasons an item has and a stack's backup does not.
var routineReasons = map[string]string{
	"stack_gone":             "The stack was deleted. Edit the routine.",
	"not_allowed":            "Whoever started the routine was signed out or may no longer do this.",
	"no_backup":              "The stack has no backup. Set one on its Backups tab.",
	"backup_unreadable":      "The stack's backup cannot be read.",
	"schedules_off":          "Backups and schedules are not available here. Brine's log says why.",
	"files_changed":          "The stack's files changed since the plan.",
	"bindings_changed":       "The stack's secret bindings changed since the plan.",
	"review_replaced":        "The stack was planned again since.",
	"waiting_for_approval":   "Another person has to approve it on the stack's page.",
	"stopped":                "It keeps its version until you press Update on its page.",
	"no_containers":          "It has no containers.",
	"state_unknown":          "Whether it is stopped cannot be read, so nothing was sent.",
	"not_recorded":           "The routine could not be saved, so nothing more was sent.",
	"rolled_back":            "The update failed and the previous containers are back.",
	"execution_failed":       "Failed. See the stack's History.",
	"trigger_target_changed": "The stack moved to another target. Save the routine again.",
	"schedule_busy":          "An earlier run or request has no confirmed end.",
}

// routineReason is words, and without them what the reason's fixed word means.
func routineReason(reason, words string) string {
	switch {
	case words != "":
		return words
	case reason == "":
		return ""
	}
	if why, ok := routineReasons[reason]; ok {
		return why
	}
	if why, ok := findings.BackupReasons[reason]; ok {
		return why
	}
	return "Reason: " + reason + "."
}

// routineSummary says what a routine does in a few words.
func routineSummary(steps []routines.Step) string {
	count := map[string]int{}
	var order []string
	for _, s := range steps {
		if count[s.Action] == 0 {
			order = append(order, s.Action)
		}
		count[s.Action] += len(s.On)
	}
	plural := func(n int, word string) string {
		if n != 1 {
			word += "s"
		}
		return strconv.Itoa(n) + " " + word
	}
	if len(order) == 1 && order[0] != routines.Backup && order[0] != routines.Job {
		return routineActions[order[0]].verb + " " + plural(count[order[0]], "stack")
	}
	words := make([]string, len(order))
	for i, action := range order {
		words[i] = plural(count[action], routineActions[action].noun)
	}
	return strings.Join(words, ", ")
}

var weekdays = map[string]string{"": "Daily", "mon": "Monday", "tue": "Tuesday", "wed": "Wednesday", "thu": "Thursday", "fri": "Friday", "sat": "Saturday", "sun": "Sunday"}

func scheduleWords(s *webhooks.DailySchedule) string {
	if s == nil {
		return ""
	}
	return weekdays[s.Day] + " " + s.At + " " + s.Zone
}

// tookWords is how long something took.
func tookWords(d time.Duration) string {
	s := max(1, int(d.Round(time.Second)/time.Second))
	switch {
	case s < 60:
		return strconv.Itoa(s) + " s"
	case s < 3600 && s%60 == 0:
		return strconv.Itoa(s/60) + " min"
	case s < 3600:
		return strconv.Itoa(s/60) + " min " + strconv.Itoa(s%60) + " s"
	}
	return strconv.Itoa(s/3600) + " h " + strconv.Itoa(s%3600/60) + " min"
}

// ---------------------------------------------------------------- stacks

// routineStack is a stack of a routine as the request's person may see it: its
// link, or only its name once it is gone. One that they may not see is not named.
func (h *routinePages) routineStack(ctx context.Context, id store.StackID, name string) (link stackLink, seen bool) {
	st, err := h.Stacks.Get(id)
	_, bound := auth.Bounds(ctx)
	switch {
	case err == nil && auth.MayStack(ctx, st.ID, st.CreatedAt):
		return h.link(st), true
	case err != nil && !bound:
		return stackLink{Name: name}, true
	}
	return stackLink{Name: "a stack you cannot see"}, false
}

// ---------------------------------------------------------------- runs

// routineMark is one run among others: in the list, and as a column of the grid.
type routineMark struct {
	Href, Mark, Label, Date string
	Current                 bool
}

// ran is whether a run did, or on its schedule should have done, anything: a
// plan that a person only looked at is not a run.
func ran(r routines.Run) bool {
	switch r.State {
	case routines.Planning, routines.Planned:
		return false
	case routines.Blocked:
		return r.Cause == routines.BySchedule
	}
	return true
}

// ranRuns are the runs that ran, oldest first.
func ranRuns(all []routines.Run) (out []routines.Run) {
	for _, run := range slices.Backward(all) {
		if ran(run) {
			out = append(out, run)
		}
	}
	return out
}

// markOfRun marks run of v, dated in the time zone of its schedule.
func markOfRun(v routines.View, run routines.Run) routineMark {
	zone := time.UTC
	if v.Schedule != nil {
		if loc, err := time.LoadLocation(v.Schedule.Zone); err == nil {
			zone = loc
		}
	}
	at := run.At.In(zone)
	mark, word := routineLook(run.State)
	return routineMark{
		Href: "/routines/" + url.PathEscape(v.ID) + "?run=" + url.QueryEscape(run.ID),
		Mark: mark, Label: at.Format("2 Jan 15:04 MST") + ": " + word, Date: at.Format("2 Jan"),
	}
}

// ---------------------------------------------------------------- list

type routineRow struct {
	ID, Name, Summary, Schedule string
	Marks                       []routineMark
	Last                        time.Time
}

type routineListData struct {
	pageData
	Routines []routineRow
	// Unreadable says the saved routines cannot be read, so none is listed.
	Unreadable bool
}

func (h *routinePages) list(w http.ResponseWriter, r *http.Request) {
	if !h.routinesAccess(w, r, auth.RoleViewer) {
		return
	}
	d := &routineListData{pageData: h.head(r, "routines")}
	all, err := h.Routines.List()
	d.Unreadable = err != nil
	for _, v := range all {
		row := routineRow{ID: v.ID, Name: v.Name, Summary: routineSummary(v.Steps), Schedule: scheduleWords(v.Schedule)}
		for _, run := range ranRuns(v.Runs) {
			row.Marks = append(row.Marks, markOfRun(v, run))
			row.Last = run.At
		}
		d.Routines = append(d.Routines, row)
	}
	h.render(w, "routines/index.html", d)
}

// ---------------------------------------------------------------- one routine

// railItem is what a run does, or did, to one stack.
type railItem struct {
	// ID is that of the part the row opens.
	ID, Mark, Word, State string
	Stack, Host           string
	// What is the action, Why the reason words, Brief the changes of a plan on
	// the row itself.
	What, Why, Brief, Took string
	Changes                []string
	Crashed                bool
	// Href leads to the stack's record, job log or page, said by Link.
	Href, Link string
}

// runStatus is the line that says where the shown run is.
type runStatus struct {
	Mark, Word, By, Why string
	// Started is set while it runs.
	Started bool
	At      time.Time
}

type routineGridRow struct {
	Stack, What string
	Cells       []routineMark
}

type routineGrid struct {
	Runs []routineMark
	Rows []routineGridRow
}

// routinePanel is the part of a routine's page that is read again while a run
// is active.
type routinePanel struct {
	ID, Name, CSRF string
	Version        int
	// Poll is where the panel is read again, while a run is active.
	Poll, Error string
	Status      *runStatus
	Rail        []railItem
	Grid        *routineGrid
	// Newest is the run that Start, Continue and Stop act on.
	Newest                                  string
	Plan, Start, Continue, Stop, Owns, Busy bool
}

type routinePageData struct {
	pageData
	Name  string
	Panel routinePanel
}

// rail is the items of run, or the steps of a routine that has none.
func (h *routinePages) rail(ctx context.Context, v routines.View, run *routines.Run) []railItem {
	var items []routines.Item
	if run != nil {
		items = run.Items
	} else {
		for i, step := range v.Steps {
			for _, on := range step.On {
				items = append(items, routines.Item{Step: i, Action: step.Action, Stack: on.Name, ID: on.Stack, Job: on.Job})
			}
		}
	}
	rail := make([]railItem, len(items))
	for i, item := range items {
		link, seen := h.routineStack(ctx, item.ID, item.Stack)
		row := railItem{ID: "routine-item-" + strconv.Itoa(i), Stack: link.Name, Host: link.Host, What: actionOf(item, seen), State: string(item.State)}
		row.Mark = "off"
		if run != nil {
			row.ID = "item-" + run.ID + "-" + strconv.Itoa(i)
			row.Mark, row.Word = routineLook(item.State)
		}
		if seen {
			row.Why, row.Changes, row.Crashed = routineReason(item.Reason, item.Words), item.Changes, item.Crashed
			if item.State == routines.Planned {
				row.Brief = strings.Join(item.Changes, ", ")
			}
		}
		if !item.Started.IsZero() && !item.Ended.IsZero() {
			row.Took = tookWords(item.Ended.Sub(item.Started))
		}
		if link.At != "" {
			row.Href, row.Link = "/stacks/"+link.At, "Stack"
			switch {
			case item.Action == routines.Job:
				row.Href, row.Link = row.Href+"?tab=jobs", "Jobs"
			case item.RequestID != "":
				row.Href, row.Link = row.Href+"?tab=history", "History"
			}
		}
		rail[i] = row
	}
	// A host is said only where the rows are on more than one.
	first := ""
	for _, row := range rail {
		first = cmp.Or(first, row.Host)
	}
	if !slices.ContainsFunc(rail, func(row railItem) bool { return row.Host != "" && row.Host != first }) {
		for i := range rail {
			rail[i].Host = ""
		}
	}
	return rail
}

// actionOf is an item's action as its row says it. A job is named only to who
// may see its stack.
func actionOf(item routines.Item, seen bool) string {
	what := strings.ToLower(routineActions[item.Action].verb)
	if item.Action == routines.Job && seen {
		what += " " + item.Job
	}
	return what
}

// grid is the runs of v as columns and what they did to each stack as rows,
// once there is more than one to compare.
func (h *routinePages) grid(ctx context.Context, v routines.View, shown string) *routineGrid {
	runs := ranRuns(v.Runs)
	if len(runs) < 2 {
		return nil
	}
	// An action on a stack may be in two steps: the nth of one run stands beside
	// the nth of another.
	type of struct {
		action, job string
		id          store.StackID
		nth         int
	}
	key := func(seen map[of]int, action string, id store.StackID, job string) of {
		if action != routines.Job {
			job = "" // a backup's item names the job that was reviewed
		}
		k := of{action: action, job: job, id: id}
		seen[of{action: action, job: job, id: id}]++
		k.nth = seen[of{action: action, job: job, id: id}]
		return k
	}
	grid := &routineGrid{}
	cells := make([]map[of]routines.State, len(runs))
	for i, run := range runs {
		mark := markOfRun(v, run)
		mark.Current = run.ID == shown
		grid.Runs = append(grid.Runs, mark)
		seen := map[of]int{}
		cells[i] = map[of]routines.State{}
		for _, item := range run.Items {
			cells[i][key(seen, item.Action, item.ID, item.Job)] = item.State
		}
	}
	seen := map[of]int{}
	for _, step := range v.Steps {
		for _, on := range step.On {
			k := key(seen, step.Action, on.Stack, on.Job)
			link, visible := h.routineStack(ctx, on.Stack, on.Name)
			row := routineGridRow{Stack: link.Name, What: actionOf(routines.Item{Action: step.Action, Job: on.Job}, visible)}
			for i := range runs {
				cell := routineMark{Current: grid.Runs[i].Current}
				if state, ok := cells[i][k]; ok {
					mark, word := routineLook(state)
					cell.Mark, cell.Label = mark, grid.Runs[i].Date+": "+word
				}
				row.Cells = append(row.Cells, cell)
			}
			grid.Rows = append(grid.Rows, row)
		}
	}
	return grid
}

// panel is v as the request's person sees it, showing the run they chose.
func (h *routinePages) panel(r *http.Request, v routines.View) routinePanel {
	may := mayOf(r)
	p := routinePanel{ID: v.ID, Name: v.Name, Version: v.Version, CSRF: h.csrf(r), Owns: may.CanOwn()}
	var shown, newest *routines.Run
	if len(v.Runs) > 0 {
		newest = &v.Runs[0]
		shown, p.Newest = newest, newest.ID
		p.Busy = newest.Active()
	}
	chosen := r.URL.Query().Get("run")
	if i := slices.IndexFunc(v.Runs, func(run routines.Run) bool { return run.ID == chosen }); i >= 0 {
		shown = &v.Runs[i]
	}
	latest := shown == newest
	shownID := ""
	if shown != nil {
		shownID = shown.ID
		status := &runStatus{By: shown.Person.Name, At: shown.At, Why: routineReason(shown.Reason, ""), Started: shown.State == routines.Running}
		status.Mark, status.Word = routineLook(shown.State)
		status.Word = capitalize(status.Word)
		if shown.Cause == routines.BySchedule {
			status.By = "schedule"
		}
		p.Status = status
	}
	p.Rail, p.Grid = h.rail(r.Context(), v, shown), h.grid(r.Context(), v, shownID)
	if p.Busy {
		p.Poll = "/web/routines/" + url.PathEscape(v.ID)
		if !latest {
			p.Poll += "?run=" + url.QueryEscape(shownID)
		}
	}
	if !may.CanRun() {
		return p
	}
	switch {
	case p.Busy:
		p.Stop = true
	default:
		// Only whoever planned it runs a plan, and only of the routine as it is.
		p.Start = latest && newest != nil && newest.State == routines.Planned && newest.Version == v.Version && newest.Person.By == auth.By(r.Context())
		p.Continue = latest && newest != nil && newest.CanContinue()
		p.Plan = !p.Start
	}
	return p
}

// view is the routine of the address, or an answer that says why not.
func (h *routinePages) view(w http.ResponseWriter, r *http.Request) (routines.View, bool) {
	v, err := h.Routines.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, sentence(err.Error())+".", routineStatus(err))
		return v, false
	}
	return v, true
}

func (h *routinePages) renderShow(w http.ResponseWriter, r *http.Request, v routines.View, code int, problem string) {
	d := &routinePageData{pageData: h.head(r, "routines").under("/routines"), Name: v.Name, Panel: h.panel(r, v)}
	d.Panel.Error = problem
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
	}
	h.render(w, "routines/show.html", d)
}

func (h *routinePages) show(w http.ResponseWriter, r *http.Request) {
	if !h.routinesAccess(w, r, auth.RoleViewer) {
		return
	}
	if v, ok := h.view(w, r); ok {
		h.renderShow(w, r, v, http.StatusOK, "")
	}
}

// panelPart reads what Brine holds and asks no host.
func (h *routinePages) panelPart(w http.ResponseWriter, r *http.Request) {
	if !h.routinesAccess(w, r, auth.RoleViewer) {
		return
	}
	if v, ok := h.view(w, r); ok {
		h.render(w, "routine-panel", h.panel(r, v))
	}
}

// act does what a button of a routine's page asks and goes back to it, or shows
// the page saying why not.
func (h *routinePages) act(w http.ResponseWriter, r *http.Request, role auth.Role, do func(v routines.View) (to string, err error)) {
	if !h.routinesAccess(w, r, role) {
		return
	}
	v, ok := h.view(w, r)
	if !ok {
		return
	}
	to, err := do(v)
	if err != nil {
		// What was refused may have changed the routine's runs.
		if now, e := h.Routines.Get(r.Context(), v.ID); e == nil {
			v = now
		}
		h.renderShow(w, r, v, routineStatus(err), sentence(err.Error())+".")
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func routineHref(v routines.View) string { return "/routines/" + url.PathEscape(v.ID) }

var errScheduleSession = errors.New("only an owner signed in with a browser session can save or change a schedule")

func (h *routinePages) delete(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleOwner, func(v routines.View) (string, error) {
		if v.Schedule != nil && !auth.CookieAuthenticated(r) {
			return "", errScheduleSession
		}
		version, _ := strconv.Atoi(r.PostFormValue("version"))
		return "/routines", h.Routines.Delete(v.ID, version)
	})
}

func (h *routinePages) plan(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleDeployer, func(v routines.View) (string, error) {
		_, err := h.Routines.Plan(r.Context(), v.ID, routinePerson(r))
		return routineHref(v), err
	})
}

func (h *routinePages) start(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleDeployer, func(v routines.View) (string, error) {
		return routineHref(v), h.Routines.Start(r.Context(), v.ID, r.PostFormValue("run"), routinePerson(r), h.Auth.Standing(r, auth.RoleDeployer))
	})
}

func (h *routinePages) goOn(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleDeployer, func(v routines.View) (string, error) {
		_, err := h.Routines.Continue(r.Context(), v.ID, r.PostFormValue("run"), routinePerson(r))
		return routineHref(v), err
	})
}

func (h *routinePages) stop(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleDeployer, func(v routines.View) (string, error) {
		return routineHref(v), h.Routines.Halt(v.ID, r.PostFormValue("run"))
	})
}

// routineMissing is whether err says that there is no such routine.
func routineMissing(err error) bool { return errors.Is(err, fs.ErrNotExist) }
