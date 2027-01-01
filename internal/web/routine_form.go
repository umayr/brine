package web

// The form that makes or changes a routine.

import (
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// readRoutineForm is what the form sends, in the shape the API takes. Each step
// has a key of its own, which its other fields end in, in the steps' order.
func readRoutineForm(form url.Values) routineInput {
	version, _ := strconv.Atoi(form.Get("version"))
	in := routineInput{Version: version, Name: strings.TrimSpace(form.Get("name"))}
	if day := form.Get("day"); day != "off" {
		if day == "daily" {
			day = ""
		}
		in.Schedule = &webhooks.DailySchedule{At: form.Get("at"), Day: day, Zone: strings.TrimSpace(form.Get("zone"))}
	}
	for _, key := range form["step"] {
		step := stepInput{Action: form.Get("action-" + key), OnFailure: form.Get("fails-" + key)}
		field := "on-"
		if step.Action == routines.Job {
			field = "job-"
		}
		for _, on := range form[field+key] {
			if on != "" {
				step.On = append(step.On, on)
			}
		}
		in.Steps = append(in.Steps, step)
	}
	return in
}

// routineFormProblems are what is wrong with the form's entries, each under the
// field or button that mends it. keys are the steps' keys.
func routineFormProblems(in routineInput, keys []string) (out []entryProblem) {
	if in.Name == "" {
		out = append(out, entryProblem{Entry: "name", Why: "needed"})
	}
	if in.Schedule != nil && in.Schedule.At == "" {
		out = append(out, entryProblem{Entry: "at", Why: "choose a time"})
	}
	if in.Schedule != nil && in.Schedule.Zone == "" {
		out = append(out, entryProblem{Entry: "zone", Why: "needed"})
	}
	if len(in.Steps) == 0 {
		out = append(out, entryProblem{Entry: "add-step", Why: "add a step"})
	}
	for i, step := range in.Steps {
		switch {
		case len(step.On) > 0:
		case step.Action == routines.Job:
			out = append(out, entryProblem{Entry: "job-" + keys[i], Why: "choose a job"})
		default:
			out = append(out, entryProblem{Entry: "add-" + keys[i], Why: "choose a stack"})
		}
	}
	return out
}

// formTarget is a stack, or a job of one, as the form offers and sends it.
type formTarget struct {
	Value, Name string
	Picked      bool
}

type formStep struct {
	// Key ends the names of the step's fields, and N is its place, from 1.
	Key       string
	N         int
	Action    string
	OnFailure string
	// Chosen are the step's stacks in its order, Stacks every stack there is.
	Chosen, Stacks []formTarget
	// Picked are the step's jobs, one at least, and Jobs every job there is.
	Picked      []string
	Jobs        []formTarget
	Actions     []formTarget
	First, Last bool
}

type routineFormData struct {
	pageData
	// Post is where the form is sent, Title what the page is about.
	Post, Title, Cancel string
	In                  routineInput
	// Day is "off", "daily" or a day of the week.
	Day, Time, Zone string
	// OwnZone has the browser's time zone replace Zone.
	OwnZone bool
	Days    []formTarget
	Steps   []formStep
	// Blank is a step that is added, whose key the page writes in.
	Blank formStep
	// Unread says that the stacks, or the jobs of some, cannot be read.
	Unread, JobsUnread bool
	// FromFile says that the settings file names the routine, which then has
	// only its webhook here. Hook is nil for one not yet saved.
	FromFile bool
	Hook     *routineHook
}

// routineHook is the row of a routine's webhook.
type routineHook struct {
	ID, Name, CSRF string
	// Path is its address, "" without one. Secret is set only as it is made.
	Path, Secret, Error string
	// Answered says that the row answers what was pressed in it.
	Unread, Answered bool
}

// hookOf is the webhook row of v, nil where Brine takes no webhooks.
func (h *routinePages) hookOf(r *http.Request, v routines.View) *routineHook {
	if h.Webhooks == nil && !h.WebhooksFailed {
		return nil
	}
	row := &routineHook{ID: v.ID, Name: v.Name, CSRF: h.csrf(r), Unread: h.Webhooks == nil}
	if h.Webhooks != nil {
		hook, err := h.Webhooks.RoutineHook(r.Context(), v.ID)
		if row.Unread = err != nil; hook != nil {
			row.Path = "/hooks/" + hook.ID
		}
	}
	return row
}

// changeHook makes or removes a routine's webhook and draws its row again.
func (h *routinePages) changeHook(w http.ResponseWriter, r *http.Request, change func(id string) (secret string, err error)) {
	if !h.routineAccess(w, r, auth.RoleOwner) {
		return
	}
	v, ok := h.view(w, r)
	if !ok {
		return
	}
	secret, err := change(v.ID)
	row := h.hookOf(r, v)
	if row == nil {
		row = &routineHook{ID: v.ID, Name: v.Name, CSRF: h.csrf(r), Unread: true}
	}
	row.Secret, row.Answered = secret, true
	if err != nil {
		audit.Failed(w)
		row.Error = sentence(err.Error()) + "."
	}
	h.render(w, "routine-webhook", row)
}

func (h *routinePages) addHook(w http.ResponseWriter, r *http.Request) {
	h.changeHook(w, r, func(id string) (string, error) {
		_, secret, err := h.addRoutineWebhook(r, id)
		return secret, err
	})
}

func (h *routinePages) removeHook(w http.ResponseWriter, r *http.Request) {
	h.changeHook(w, r, func(id string) (string, error) { return "", h.removeRoutineWebhook(r, id) })
}

// blankKey stands in the step that the page copies for a new one.
const blankKey = "__k__"

// routineChoices are the stacks a step can act on, and their jobs. The jobs are
// those of what Brine last deployed: no host is asked.
func (h *routinePages) routineChoices() (stacks, jobs []formTarget, unread, jobsUnread bool) {
	all, err := h.Stacks.List()
	if err != nil {
		slog.Warn("the stacks of a routine cannot be listed", "err", err)
		return nil, nil, true, true
	}
	named := map[string]int{}
	for _, st := range all {
		named[st.Name]++
	}
	slices.SortFunc(all, func(a, b *store.Stack) int { return strings.Compare(h.at(a), h.at(b)) })
	for _, st := range all {
		name := st.Name
		if named[name] > 1 {
			name = h.label(st)
		}
		stacks = append(stacks, formTarget{Value: h.at(st), Name: name})
		on, deploys := h.Deploys.Host(st)
		if !deploys {
			continue
		}
		names, err := h.Deploys.Requests.DeployedJobs(st.ID, on)
		if err != nil {
			slog.Warn("the jobs of a stack cannot be read", "stack", st.Name, "err", err)
			jobsUnread = true
		}
		for _, job := range names {
			jobs = append(jobs, formTarget{Value: h.at(st) + "/" + job, Name: name + " / " + job})
		}
	}
	return stacks, jobs, false, jobsUnread
}

// newFormStep is step as the form shows it. A stack or job that is chosen and
// not offered is kept, by its address, until someone takes it out.
func newFormStep(key string, n int, step stepInput, stacks, jobs []formTarget) formStep {
	s := formStep{Key: key, N: n, Action: step.Action, OnFailure: step.OnFailure, Stacks: slices.Clone(stacks), Jobs: slices.Clone(jobs)}
	for _, action := range routines.Actions {
		s.Actions = append(s.Actions, formTarget{Value: action, Name: routineActions[action].verb, Picked: action == step.Action})
	}
	for _, on := range step.On {
		if step.Action == routines.Job {
			if !slices.ContainsFunc(s.Jobs, func(t formTarget) bool { return t.Value == on }) {
				s.Jobs = append(s.Jobs, formTarget{Value: on, Name: on})
			}
			s.Picked = append(s.Picked, on)
			continue
		}
		i := slices.IndexFunc(s.Stacks, func(t formTarget) bool { return t.Value == on })
		if i < 0 {
			s.Chosen = append(s.Chosen, formTarget{Value: on, Name: on})
			continue
		}
		s.Stacks[i].Picked = true
		s.Chosen = append(s.Chosen, s.Stacks[i])
	}
	if len(s.Picked) == 0 {
		s.Picked = []string{""}
	}
	return s
}

// routineOfGroup is a new routine of a group's stacks, to be named and saved. It
// keeps the list it is saved with.
func (h *routinePages) routineOfGroup(id, action string) (routineInput, error) {
	if routineActions[action].verb == "" || action == routines.Job {
		action = routines.Update
	}
	g, err := h.Groups.Get(id)
	if err != nil {
		return routineInput{}, err
	}
	step := stepInput{Action: action, OnFailure: routines.StopHere}
	for _, m := range g.Stacks {
		at := m.Name
		if st, err := h.Stacks.Get(m.Stack); err == nil {
			at = h.at(st)
		}
		step.On = append(step.On, at)
	}
	base := routineActions[action].verb + " " + g.Name
	in := routineInput{Name: base, Steps: []stepInput{step}}
	saved, _ := h.Routines.List() // unread, the name is still to be saved
	for n := 2; slices.ContainsFunc(saved, func(v routines.View) bool { return v.Name == in.Name }); n++ {
		in.Name = base + " " + strconv.Itoa(n)
	}
	return in, nil
}

func (h *routinePages) renderForm(w http.ResponseWriter, r *http.Request, id string, in routineInput, hook *routineHook, fromFile bool) {
	d := &routineFormData{pageData: h.head(r, "routines").under("/routines"), Post: "/web/routines", Title: "New routine", Cancel: "/routines", In: in,
		Day: "off", Zone: "UTC", OwnZone: true, Hook: hook, FromFile: fromFile}
	if id != "" {
		d.Post, d.Title, d.Cancel = "/web/routines/"+url.PathEscape(id), in.Name, "/routines/"+url.PathEscape(id)
	}
	if s := in.Schedule; s != nil {
		d.Day, d.Time, d.Zone, d.OwnZone = s.Day, s.At, s.Zone, false
		if d.Day == "" {
			d.Day = "daily"
		}
	}
	d.Days = []formTarget{{Value: "off", Name: "Off"}, {Value: "daily", Name: "Daily"}}
	for _, day := range webhooks.UpdateDays {
		d.Days = append(d.Days, formTarget{Value: day, Name: weekdays[day]})
	}
	for i := range d.Days {
		d.Days[i].Picked = d.Days[i].Value == d.Day
	}
	stacks, jobs, unread, jobsUnread := h.routineChoices()
	d.Unread, d.JobsUnread = unread, jobsUnread
	for i, step := range in.Steps {
		s := newFormStep(strconv.Itoa(i), i+1, step, stacks, jobs)
		s.First, s.Last = i == 0, i == len(in.Steps)-1
		d.Steps = append(d.Steps, s)
	}
	d.Blank = newFormStep(blankKey, 0, stepInput{Action: routines.Update, OnFailure: routines.StopHere}, stacks, jobs)
	h.render(w, "routines/form.html", d)
}

func (h *routinePages) newForm(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleOwner) {
		return
	}
	in := routineInput{Steps: []stepInput{{Action: routines.Update, OnFailure: routines.StopHere}}}
	if group := r.URL.Query().Get("group"); group != "" {
		from, err := h.routineOfGroup(group, r.URL.Query().Get("action"))
		if err != nil {
			http.Error(w, sentence(err.Error())+".", groupStatus(err))
			return
		}
		in = from
	}
	h.renderForm(w, r, "", in, nil, false)
}

func (h *routinePages) editForm(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleOwner) {
		return
	}
	if v, ok := h.view(w, r); ok {
		hook := h.hookOf(r, v)
		if v.FromFile && hook == nil {
			http.Error(w, sentence(settingsfile.ErrSet.Error())+".", routinesStatus(settingsfile.ErrSet))
			return
		}
		h.renderForm(w, r, v.ID, routineInput{Version: v.Version, Name: v.Name, Schedule: v.Schedule, Steps: h.stepRefs(v.Routine).Steps}, hook, v.FromFile)
	}
}

// save answers the form: to the routine's page, or with what is wrong.
func (h *routinePages) save(w http.ResponseWriter, r *http.Request) {
	if !h.routineAccess(w, r, auth.RoleOwner) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	if r.ParseForm() != nil {
		http.Error(w, "The request could not be read. Nothing was saved.", http.StatusBadRequest)
		return
	}
	in := readRoutineForm(r.PostForm)
	if problems := routineFormProblems(in, r.PostForm["step"]); len(problems) > 0 {
		h.refuseEntries(w, "Not saved", problems...)
		return
	}
	saved, err := h.saveRoutine(r, chi.URLParam(r, "id"), in)
	if err != nil {
		h.refuseEntries(w, "Not saved", entryProblem{Why: sentence(err.Error()) + "."})
		return
	}
	w.Header().Set("HX-Redirect", "/routines/"+url.PathEscape(saved.ID))
}
