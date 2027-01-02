package web

// The pages of routines. What they may do, and who may see a routine, is
// routines_api.go's.

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

type routinePages struct{ *Handler }

func (h *routinePages) routes(r router) {
	r.Get("/routines", h.list)
	r.Get("/routines/new", h.newForm)
	r.Get("/routines/{id}", h.show)
	r.Get("/routines/{id}/edit", h.editForm)
	r.Get("/web/routines/{id}", h.panelPart)
	r.Get("/web/routines/{id}/runs/{run}/items/{n}", h.planPart)
	r.Post("/web/routines", h.save)
	r.Post("/web/routines/{id}", h.save)
	r.Post("/web/routines/{id}/delete", h.delete)
	r.Post("/web/routines/{id}/plan", h.plan)
	r.Post("/web/routines/{id}/start", h.start)
	r.Post("/web/routines/{id}/continue", h.goOn)
	r.Post("/web/routines/{id}/stop", h.stop)
	r.Post("/web/routines/{id}/answer", h.answer)
	r.Post("/web/routines/{id}/webhook", h.addHook)
	r.Post("/web/routines/{id}/webhook/delete", h.removeHook)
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
	routines.Asking: {"waiting", "waiting"},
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

// routineReasons are why an item, or a run, did not go its way, in a few words:
// those of the stack's page where it has them.
var routineReasons = map[string]string{
	"admission_denied":            "not admitted for a schedule",
	"away_too_long":               "Brine was away over an hour",
	"backup_source_not_approved":  "files not approved",
	"backup_unreadable":           "backup not readable",
	"bindings_changed":            "secret bindings changed",
	"engine_changed":              "the engine changed",
	"engine_mismatch":             "made for another engine",
	"execution_failed":            "see the stack's History",
	"execution_unconfirmed":       "outcome not confirmed",
	"files_changed":               "files changed",
	"host_busy":                   "the host is busy",
	"host_not_connected":          "the host is not connected",
	"host_not_deployable":         "the host cannot deploy",
	"host_not_ready":              "the host is not ready",
	"host_unavailable":            "the host is not connected",
	"image_unavailable":           "image not pulled",
	"invalid_execution_result":    "answer not understood",
	"job_running":                 "a job is running",
	"job_stopped":                 "the job was stopped",
	"jobs_unreadable":             "jobs not readable",
	"no_backup":                   "no backup",
	"no_containers":               "no containers",
	"no_job":                      "no such job",
	"not_allowed":                 "may no longer run it",
	"not_now":                     "not now",
	"not_queued":                  "not queued",
	"not_recorded":                "routine not saved",
	"nothing_running":             "nothing running",
	"plan_changed":                "the plan changed",
	"plan_expired":                "the plan expired",
	"plan_refused":                "plan refused",
	"project_does_not_evaluate":   "stack file does not evaluate",
	"pull_failed":                 "image not pulled",
	"pull_login_required":         "registry login needed",
	"pull_unknown":                "pull outcome unknown",
	"queued_too_long":             "not started within an hour",
	"registry_logins_unreadable":  "registry logins not readable",
	"restart_before_execution":    "Brine restarted",
	"restart_requires_inspection": "Brine restarted",
	"review_replaced":             "plan replaced",
	"rolled_back":                 "previous containers restored",
	"rollback_unsupported":        "cannot roll back",
	"routine_stopped":             "stopped",
	"schedule_busy":               "an earlier request has no answer",
	"schedule_missed":             "Brine was not running",
	"schedule_queue_full":         "too many requests queued",
	"schedules_off":               "schedules not available",
	"secret_file_unavailable":     "secret file not readable",
	"secret_files_unsupported":    "secret files not supported",
	"secrets_unavailable":         "secret not available",
	"source_unavailable":          "files not readable",
	"stack_gone":                  "the stack was deleted",
	"stack_stopped":               "stopped",
	"state_unavailable":           "state not readable",
	"state_unknown":               "state not readable",
	"stopped":                     "stopped",
	"stopping":                    "stopping",
	"take_over_needs_review":      "take over on the stack's page",
	"trigger_changed":             "the routine changed",
	"trigger_revoked":             "the routine changed",
	"trigger_target_changed":      "target changed, save again",
	"unresolved":                  "earlier outcome unknown",
	"unresolved_request":          "an earlier request has no answer",
	"variables_changed":           "variables changed",
	"variables_unavailable":       "variables not readable",
	"waiting_for_approval":        "waiting for approval",
}

// routineReason is the few words for reason, which may go on after a colon, and
// without any what the host said of a job that did not succeed.
func routineReason(reason string) string {
	fixed, _, _ := strings.Cut(reason, ":")
	if why, ok := routineReasons[fixed]; ok {
		return why
	}
	return findings.ReasonWords(host.Reason(fixed))
}

// itemReason is routineReason of an item, or what an app that said not now said.
func itemReason(it routines.Item) string {
	if it.Reason == webhooks.ReasonNotNow && it.Words != "" {
		return it.Words
	}
	return routineReason(it.Reason)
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

// routineStack is a stack of a routine: its link, or only its name once it is
// gone. Who may not see it sees nothing of the routine (routineFor).
func (h *routinePages) routineStack(id store.StackID, name string) stackLink {
	if st, err := h.Stacks.Get(id); err == nil {
		return h.link(st)
	}
	return stackLink{Name: name}
}

// ---------------------------------------------------------------- runs

// routineMark is one run among others: in the list, and as a column of the grid.
type routineMark struct {
	ID, Href, Mark, Label, Date string
	Current                     bool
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
		ID:   run.ID,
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
	if !h.routineAccess(w, r, auth.RoleViewer) {
		return
	}
	d := &routineListData{pageData: h.head(r, "routines")}
	all, err := h.Routines.List()
	d.Unreadable = err != nil
	for _, v := range all {
		v, ok := routineFor(r.Context(), v)
		if !ok {
			continue
		}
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
	// What is the action, Why the reason in a few words, Brief the changes of a
	// plan on the row itself.
	What, Why, Brief, Took string
	// Words are what the stack's page would say, where Why is not all of it.
	Words   string
	Changes []string
	Crashed bool
	// Plan is where the saved review is read, for who may read the stack's plan.
	Plan string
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

// routineAsk is the question of a run that waits for an answer.
type routineAsk struct {
	Run            string
	Question, Item int
	// Subject is which stack did not go its way, and how; Text is why.
	Subject, Text string
	// May is whether whoever reads may answer.
	May bool
}

// askOf is what run asks, nil where it asks nothing.
func (h *routinePages) askOf(run *routines.Run, may may) *routineAsk {
	i := run.Question.Item
	if run.State != routines.Asking || i >= len(run.Items) {
		return nil
	}
	item := run.Items[i]
	_, word := routineLook(item.State)
	if item.State == routines.Unknown {
		word = "outcome unknown"
	}
	return &routineAsk{Run: run.ID, Question: run.Question.Number, Item: i, May: may.CanRun(),
		Subject: h.routineStack(item.ID, item.Stack).Name + " " + word, Text: cmp.Or(itemReason(item), item.Words)}
}

// routinePanel is the part of a routine's page that is read again while a run
// is active.
type routinePanel struct {
	ID, Name, CSRF string
	Version        int
	// Poll is where the panel is read again, while a run is active.
	Poll, Error string
	Status      *runStatus
	Ask         *routineAsk
	// Answered says that the panel answers an answer: where what was pressed is
	// gone, the focus goes to the status.
	Answered bool
	Rail     []railItem
	Grid     *routineGrid
	// Newest is the run that Start, Continue and Stop act on.
	Newest                                  string
	Plan, Start, Continue, Stop, Owns, Busy bool
	// FromFile says that the settings file names the routine, and Hooks that it
	// can be given a webhook.
	FromFile, Hooks bool
}

type routinePageData struct {
	pageData
	Name  string
	Panel routinePanel
}

// rail is the items of run, or the steps of a routine that has none.
func (h *routinePages) rail(ctx context.Context, v routines.View, run *routines.Run, may may) []railItem {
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
		link := h.routineStack(item.ID, item.Stack)
		row := railItem{ID: "routine-item-" + strconv.Itoa(i), Stack: link.Name, Host: link.Host, What: actionOf(item.Action, item.Job), State: string(item.State),
			Why: itemReason(item), Changes: item.Changes, Crashed: item.Crashed}
		row.Mark = "off"
		if run != nil {
			row.ID = "item-" + run.ID + "-" + strconv.Itoa(i)
			row.Mark, row.Word = routineLook(item.State)
		}
		if row.Why == "" {
			row.Why = item.Words
		} else {
			row.Words = itemMore(item, row.Why)
		}
		if item.State == routines.Planned {
			row.Brief = strings.Join(item.Changes, ", ")
			// A job's only change is to run, which What says.
			if row.Brief == "run "+row.What {
				row.Brief = ""
			}
			if rec := h.reviewOf(ctx, item); rec != nil && link.At != "" {
				if images := imageWords(rec); images != "" {
					row.What, row.Brief = row.What+" "+images, ""
				}
				if may.CanRun() {
					row.Plan = "/web/routines/" + url.PathEscape(v.ID) + "/runs/" + url.PathEscape(run.ID) + "/items/" + strconv.Itoa(i)
				}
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

// itemMore is what an opened row says beyond why, its reason.
func itemMore(item routines.Item, why string) string {
	switch {
	case item.Words != "" && item.Words != why:
		return item.Words
	case item.Reason == "review_replaced":
		return "A newer plan of this stack took its place, so nothing was sent."
	}
	return ""
}

// actionOf is an item's action as its row says it.
func actionOf(action, job string) string {
	what := strings.ToLower(routineActions[action].verb)
	if action == routines.Job {
		what += " " + job
	}
	return what
}

// ---------------------------------------------------------------- plans

// reviewOf is the saved review of an item as ctx's request may see it, nil where
// it has none or it is gone.
func (h *routinePages) reviewOf(ctx context.Context, item routines.Item) *hostdeploy.Record {
	if !hostdeploy.ValidRequestID(item.RequestID) || item.Action == routines.Backup || item.Action == routines.Job {
		return nil
	}
	rec, err := h.Deploys.SeenRecord(ctx, item.ID, item.RequestID)
	if err != nil {
		return nil
	}
	return rec
}

// imageWords says what a review does to the images of containers, "" where it
// changes none: the tags, or the short digests where the tag stays.
func imageWords(rec *hostdeploy.Record) string {
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return ""
	}
	images := map[string]bool{}
	for _, c := range plan.GetChanges() {
		var ref, id [2]string
		for _, f := range c.GetFields() {
			switch f.GetName() {
			case "image":
				ref = [2]string{f.GetBefore(), f.GetAfter()}
			case "image_id":
				id = [2]string{f.GetBefore(), f.GetAfter()}
			}
		}
		// One that is new or goes has nothing to compare.
		changed := ref[0] != ref[1] && ref[0] != "" && ref[1] != ""
		if !changed && (id[0] == id[1] || id[0] == "" || id[1] == "") {
			continue
		}
		before, after := tagOf(ref[0]), tagOf(ref[1])
		if !changed || before == after {
			if id[0] == id[1] {
				id = ref
			}
			before, after = hostdeploy.ShortImageID(digestOf(id[0])), hostdeploy.ShortImageID(digestOf(id[1]))
		}
		images[before+" → "+after] = true
	}
	if len(images) > 1 {
		return strconv.Itoa(len(images)) + " images"
	}
	for words := range images {
		return words
	}
	return ""
}

func tagOf(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if deploys.BareImage(ref) {
		return hostdeploy.ShortImageID(ref)
	}
	if _, tag, ok := strings.Cut(ref[strings.LastIndexByte(ref, '/')+1:], ":"); ok {
		return tag
	}
	return "latest"
}

// digestOf is the digest of a reference that has one.
func digestOf(ref string) string {
	if _, digest, ok := strings.Cut(ref, "@"); ok {
		return digest
	}
	return ref
}

type routinePlanData struct {
	Plan    *planDiff
	Changes []string
	// NoRollback is a plan that changes something and would not put it back.
	NoRollback bool
}

// planPart is the plan of one item as its stack's page shows a plan, read when
// its row is opened. Once the review is gone, only the words are left.
func (h *routinePages) planPart(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleDeployer) {
		return
	}
	v, ok := h.view(w, r)
	if !ok {
		return
	}
	n, err := strconv.Atoi(chi.URLParam(r, "n"))
	i := slices.IndexFunc(v.Runs, func(run routines.Run) bool { return run.ID == chi.URLParam(r, "run") })
	if err != nil || i < 0 || n < 0 || n >= len(v.Runs[i].Items) {
		http.Error(w, "There is no such plan.", http.StatusNotFound)
		return
	}
	item := v.Runs[i].Items[n]
	d := routinePlanData{Changes: item.Changes}
	if rec := h.reviewOf(r.Context(), item); rec != nil {
		records, _ := h.Deploys.SeenRecords(r.Context(), item.ID)
		if plan, err := hostdeploy.PlanOf(rec); err == nil {
			d.Plan = h.deploys.planDiff(rec, plan, deploys.ImageRefs(records))
			d.NoRollback = hostdeploy.IsDeploy(rec.ActionName()) && !rec.Rollback() && len(item.Changes) > 0
		}
	}
	h.render(w, "routine-plan", d)
}

// grid is the runs of v as columns and what they did to each stack as rows,
// once there is more than one to compare.
func (h *routinePages) grid(v routines.View, shown string) *routineGrid {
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
			row := routineGridRow{Stack: h.routineStack(on.Stack, on.Name).Name, What: actionOf(step.Action, on.Job)}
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
	p := routinePanel{ID: v.ID, Name: v.Name, Version: v.Version, CSRF: h.csrf(r), Owns: may.CanOwn(), FromFile: v.FromFile, Hooks: h.Webhooks != nil}
	var shown, newest *routines.Run
	if len(v.Runs) > 0 {
		// A run under way, which times that were skipped may have followed, is the
		// one the page is of.
		newest = &v.Runs[max(0, slices.IndexFunc(v.Runs, routines.Run.Active))]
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
		status := &runStatus{By: shown.Person.Name, At: shown.At, Why: routineReason(shown.Reason), Started: shown.State == routines.Running || shown.State == routines.Asking}
		status.Mark, status.Word = routineLook(shown.State)
		status.Word = capitalize(status.Word)
		switch shown.Cause {
		case routines.BySchedule:
			status.By = "schedule"
		case routines.ByWebhook:
			status.By = "webhook"
		}
		p.Status, p.Ask = status, h.askOf(shown, may)
	}
	p.Rail, p.Grid = h.rail(r.Context(), v, shown, may), h.grid(v, shownID)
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
		// A plan cannot be stopped, and a run only once.
		p.Stop = newest.State == routines.Running && newest.Reason != "stopping"
	default:
		// Only whoever planned it runs a plan, and only of the routine as it is.
		current := latest && newest != nil && newest.Version == v.Version
		p.Start = current && newest.State == routines.Planned && newest.Person.By == auth.By(r.Context())
		p.Continue = current && newest.CanContinue()
		p.Plan = !p.Start
	}
	return p
}

// view is the routine of the address, or an answer that says why not.
func (h *routinePages) view(w http.ResponseWriter, r *http.Request) (routines.View, bool) {
	v, err := h.routineOf(r, chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, sentence(err.Error())+".", routinesStatus(err))
		return v, false
	}
	return v, true
}

// routineOf is the routine of the ID as r may see it.
func (h *routinePages) routineOf(r *http.Request, id string) (routines.View, error) {
	v, err := h.Routines.Get(r.Context(), id)
	if err != nil {
		return v, err
	}
	v, ok := routineFor(r.Context(), v)
	if !ok {
		return v, routines.ErrNotFound
	}
	return v, nil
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
	if !h.routineAccess(w, r, auth.RoleViewer) {
		return
	}
	if v, ok := h.view(w, r); ok {
		h.renderShow(w, r, v, http.StatusOK, "")
	}
}

// panelPart reads what Brine holds and asks no host.
func (h *routinePages) panelPart(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleViewer) {
		return
	}
	if v, ok := h.view(w, r); ok {
		h.render(w, "routine-panel", h.panel(r, v))
	}
}

// act does what a button of a routine's page asks and goes back to it, or shows
// the page saying why not.
func (h *routinePages) act(w http.ResponseWriter, r *http.Request, role auth.Role, do func(v routines.View) (to string, err error)) {
	if !h.routineAccess(w, r, role) {
		return
	}
	v, ok := h.view(w, r)
	if !ok {
		return
	}
	to, err := do(v)
	if err != nil {
		// What was refused may have changed the routine's runs.
		if now, e := h.routineOf(r, v.ID); e == nil {
			v = now
		}
		h.renderShow(w, r, v, routinesStatus(err), sentence(err.Error())+".")
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func routineHref(v routines.View) string { return "/routines/" + url.PathEscape(v.ID) }

func (h *routinePages) delete(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleOwner, func(v routines.View) (string, error) {
		version, _ := strconv.Atoi(r.PostFormValue("version"))
		return "/routines", h.deleteRoutine(r, v.ID, version)
	})
}

func (h *routinePages) plan(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleDeployer, func(v routines.View) (string, error) {
		_, err := h.Routines.Plan(r.Context(), v.ID, person(r))
		return routineHref(v), err
	})
}

func (h *routinePages) start(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleDeployer, func(v routines.View) (string, error) {
		return routineHref(v), h.startRoutine(r, v.ID, r.PostFormValue("run"))
	})
}

func (h *routinePages) goOn(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleDeployer, func(v routines.View) (string, error) {
		_, err := h.Routines.Continue(r.Context(), v.ID, r.PostFormValue("run"), person(r))
		return routineHref(v), err
	})
}

// answer answers a run that asks, and reads the panel again, which says why
// where the answer was not taken.
func (h *routinePages) answer(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleDeployer) {
		return
	}
	v, ok := h.view(w, r)
	if !ok {
		return
	}
	question, _ := strconv.Atoi(r.PostFormValue("question"))
	item, _ := strconv.Atoi(r.PostFormValue("item"))
	err := h.answerRoutine(r, v.ID, r.PostFormValue("run"), routines.Question{Number: question, Item: item}, r.PostFormValue("answer"))
	if now, e := h.routineOf(r, v.ID); e == nil {
		v = now
	}
	panel := h.panel(r, v)
	panel.Answered = true
	if err != nil {
		audit.Failed(w)
		panel.Error = sentence(err.Error()) + "."
	}
	h.render(w, "routine-panel", panel)
}

func (h *routinePages) stop(w http.ResponseWriter, r *http.Request) {
	h.act(w, r, auth.RoleDeployer, func(v routines.View) (string, error) {
		return routineHref(v), h.Routines.Halt(v.ID, r.PostFormValue("run"))
	})
}
