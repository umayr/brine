package web

// Stack → Backups → Schedules: jobs of the stack that run on schedules of their
// own, one for each job. A job's run is admitted as the backup job's is: see
// job_backups.go.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

func (h *backupPages) scheduleRoutes(r router) {
	r.Get("/web/stacks/{host}/{name}/schedules", h.stackSchedules)
	r.Post("/web/stacks/{host}/{name}/schedules", h.saveSchedule)
	r.Post("/web/stacks/{host}/{name}/schedules/run", h.runSchedule)
	r.Post("/web/stacks/{host}/{name}/schedules/enable", h.enableSchedule)
	r.Post("/web/stacks/{host}/{name}/schedules/remove", h.removeSchedule)
	r.Get("/api/stacks/{host}/{name}/schedules", h.schedulesAPI)
	r.Post("/api/stacks/{host}/{name}/schedules/run", h.runScheduleAPI)
}

const (
	schedulesOff     = "Schedules need webhooks to be enabled in the server configuration."
	schedulesUnread  = "The schedules and their records cannot be read."
	noJobSchedule    = "The job has no schedule."
	scheduleChanged  = "The schedule changed meanwhile."
	jobScheduleTaken = "The job is scheduled already, here or as the stack's backup."
)

// jobSchedule is a stack's schedule of one job as it is shown.
type jobSchedule struct {
	Trigger webhooks.Trigger
	// Last is the newest record, of a run or of a time left out, or nil.
	Last             *webhooks.IncomingRequest
	Tone, Label, Why string
	// Moved says the stack's target is no longer the schedule's, and Gone that
	// the recipe no longer has the job.
	Moved, Gone bool
}

// When is how often the schedule runs, in words.
func (s jobSchedule) When() string { return scheduleWords(*s.Trigger.Schedule) }

func scheduleWords(s webhooks.DailySchedule) string {
	switch {
	case s.Every > 0:
		return everyWords(s.Every) + " from " + s.At
	case s.Day != "":
		return weekday(s.Day) + "s at " + s.At
	}
	return "Daily at " + s.At
}

func everyWords(minutes int) string {
	switch {
	case minutes < 60:
		return "Every " + strconv.Itoa(minutes) + " minutes"
	case minutes == 60:
		return "Every hour"
	}
	return "Every " + strconv.Itoa(minutes/60) + " hours"
}

// whenChoices are what a form offers: daily, shorter, then weekly. A day is its
// word and an interval its minutes.
func whenChoices() []ruleChoice {
	out := []ruleChoice{{Label: "Daily"}}
	for _, m := range webhooks.Intervals {
		out = append(out, ruleChoice{Value: strconv.Itoa(m), Label: everyWords(m)})
	}
	for _, day := range webhooks.UpdateDays {
		out = append(out, ruleChoice{Value: day, Label: weekday(day) + "s"})
	}
	return out
}

func scheduleFrom(when, at, zone string) *webhooks.DailySchedule {
	s := &webhooks.DailySchedule{At: at, Zone: strings.TrimSpace(zone)}
	if minutes, err := strconv.Atoi(when); err == nil && minutes > 0 {
		s.Every = minutes
	} else {
		s.Day = when
	}
	return s
}

// jobScheduleForm is the form that adds a schedule, or edits one.
type jobScheduleForm struct {
	Edit                bool
	Job, When, At, Zone string
	// Jobs are those that can be added.
	Jobs []string
}

type schedulePanel struct {
	Ref string
	// Off says why schedules cannot be shown; nothing else is then known.
	Off       string
	Unread    bool
	Notice    string
	Error     string
	Schedules []jobSchedule
	// Recipe is what the saved stack file offers, read only for who may run a
	// job.
	Recipe stackJobsData
	// Addable says that a job of the stack has no schedule and is not its
	// backup. Form is set while one is added or edited.
	Addable bool
	Form    *jobScheduleForm
	may
}

func (p schedulePanel) Choices() []ruleChoice { return whenChoices() }

// jobScheduleOf reads what is shown of a schedule.
func (h *backupPages) jobScheduleOf(ctx context.Context, stack *store.Stack, t webhooks.Trigger) (jobSchedule, error) {
	s := jobSchedule{Trigger: t}
	last, err := h.hooks().LastBackup(ctx, t.ID)
	if err != nil {
		return s, err
	}
	if s.Last = last; last != nil {
		s.Tone, s.Label, s.Why = findings.JobResult(last)
	}
	if targets, ok := h.Triggers.(backupTargets); ok {
		s.Moved = targets.BackupTargetID(stack) != t.TargetID
	}
	return s, nil
}

func (h *backupPages) readSchedules(ctx context.Context, stack *store.Stack) ([]jobSchedule, error) {
	triggers, err := h.hooks().JobSchedules(ctx, webhooks.StackID(stack.ID, stack.CreatedAt))
	if err != nil {
		return nil, err
	}
	var out []jobSchedule
	for _, t := range triggers {
		s, err := h.jobScheduleOf(ctx, stack, t)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// readJobSchedules reads every stack's for what needs attention, from the
// triggers already listed. One that cannot be read makes the whole set
// unavailable rather than partial.
func (h *backupPages) readJobSchedules(ctx context.Context, stacks []*store.Stack, triggers []webhooks.Trigger) ([]findings.JobSchedule, bool) {
	byStack := map[string]*store.Stack{}
	for _, st := range stacks {
		byStack[webhooks.StackID(st.ID, st.CreatedAt)] = st
	}
	targets, hasTargets := h.Triggers.(backupTargets)
	var out []findings.JobSchedule
	for _, t := range triggers {
		st := byStack[t.StackID]
		if t.Action != webhooks.ActionJob || st == nil {
			continue
		}
		last, err := h.hooks().LastRan(ctx, t.ID)
		if err != nil {
			return nil, true
		}
		out = append(out, findings.JobSchedule{Stack: h.at(st), Schedule: t, Last: last, Moved: hasTargets && targets.BackupTargetID(st) != t.TargetID})
	}
	return out, false
}

// backupJob is the job that is the stack's backup, or "".
func (h *backupPages) backupJob(ctx context.Context, stack *store.Stack) (string, error) {
	t, err := h.hooks().BackupTrigger(ctx, webhooks.StackID(stack.ID, stack.CreatedAt))
	if err != nil || t == nil {
		return "", err
	}
	return t.Job, nil
}

// scheduleAsk is what a rendering is asked for besides the list: the form to add
// a schedule, or that of a job.
type scheduleAsk struct {
	add  bool
	edit string
	// form is what a refused save had typed.
	form *jobScheduleForm
}

func (h *backupPages) renderSchedules(w http.ResponseWriter, r *http.Request, stack *store.Stack, jobs func() stackJobsData, ask scheduleAsk, code int, notice, problem string) {
	p := schedulePanel{may: mayOf(r), Ref: h.at(stack), Notice: notice, Error: problem}
	unread := func() { p.Off, p.Unread, p.Schedules = schedulesUnread, true, nil }
	if h.hooks() == nil {
		p.Off = schedulesOff
	} else if list, err := h.readSchedules(r.Context(), stack); err != nil {
		unread()
	} else if backup, err := h.backupJob(r.Context(), stack); err != nil {
		unread()
	} else {
		p.Schedules = list
		var free []string
		if p.CanOwn() || p.CanRun() && len(list) > 0 {
			p.Recipe = jobs()
			for i := range p.Schedules {
				p.Schedules[i].Gone = p.Recipe.lacks(p.Schedules[i].Trigger.Job)
			}
		}
		for _, job := range p.Recipe.Jobs {
			if job != backup && !slices.ContainsFunc(list, func(s jobSchedule) bool { return s.Trigger.Job == job }) {
				free = append(free, job)
			}
		}
		p.Addable = len(free) > 0
		if p.CanOwn() {
			switch i := slices.IndexFunc(list, func(s jobSchedule) bool { return s.Trigger.Job == ask.edit }); {
			case ask.edit != "" && i >= 0:
				t := list[i].Trigger
				when := t.Schedule.Day
				if t.Schedule.Every > 0 {
					when = strconv.Itoa(t.Schedule.Every)
				}
				p.Form = &jobScheduleForm{Edit: true, Job: t.Job, When: when, At: t.Schedule.At, Zone: t.Schedule.Zone}
			case ask.add && p.Addable:
				p.Form = &jobScheduleForm{At: "03:00"}
			}
			// A refused save keeps what was typed.
			if ask.form != nil && (ask.form.Edit || p.Addable) {
				p.Form = ask.form
			}
			if p.Form != nil && !p.Form.Edit {
				p.Form.Jobs = free
			}
		}
	}
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Brine-Backups", "refused")
		w.WriteHeader(code)
	}
	h.render(w, "stack-schedules", p)
}

func (h *backupPages) stackSchedules(w http.ResponseWriter, r *http.Request) {
	if stack, ok := h.backupAccess(w, r, false); ok {
		ask := scheduleAsk{add: r.URL.Query().Has("add"), edit: r.URL.Query().Get("edit")}
		h.renderSchedules(w, r, stack, h.jobsOnce(r, stack), ask, http.StatusOK, "", "")
	}
}

// scheduleChange is backupChange for the schedules: it admits an owner's change
// and reads its form.
func (h *backupPages) scheduleChange(w http.ResponseWriter, r *http.Request) (*store.Stack, *http.Request, func(), bool) {
	stack, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return nil, r, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	code, problem := http.StatusServiceUnavailable, schedulesOff
	if h.hooks() != nil {
		code, problem = http.StatusBadRequest, "The request could not be read."
		if r.ParseForm() == nil {
			return stack, r, release, true
		}
	}
	release()
	h.renderSchedules(w, r, stack, h.jobsOnce(r, stack), scheduleAsk{}, code, "", problem)
	return nil, r, nil, false
}

// scheduleOf is the stack's schedule of a job, or why there is none.
func (h *backupPages) scheduleOf(ctx context.Context, stack *store.Stack, job string) (*webhooks.Trigger, int, string) {
	all, err := h.hooks().JobSchedules(ctx, webhooks.StackID(stack.ID, stack.CreatedAt))
	if err != nil {
		return nil, http.StatusServiceUnavailable, schedulesUnread
	}
	i := slices.IndexFunc(all, func(t webhooks.Trigger) bool { return t.Job == job })
	if i < 0 {
		return nil, http.StatusNotFound, noJobSchedule
	}
	return &all[i], http.StatusOK, ""
}

func (h *backupPages) saveSchedule(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.scheduleChange(w, r)
	if !ok {
		return
	}
	defer release()
	jobs := h.jobsOnce(r, stack)
	form := &jobScheduleForm{Edit: r.PostForm.Get("edit") == "1", Job: r.PostForm.Get("job"), When: r.PostForm.Get("when"), At: r.PostForm.Get("at"), Zone: r.PostForm.Get("zone")}
	refuse := func(code int, why string) {
		h.renderSchedules(w, r, stack, jobs, scheduleAsk{form: form}, code, "", why+" Nothing was saved.")
	}
	if form.Job == "" {
		refuse(http.StatusBadRequest, "Choose a job.")
		return
	}
	old, code, problem := h.scheduleOf(r.Context(), stack, form.Job)
	switch {
	case old == nil && code != http.StatusNotFound:
		refuse(code, problem)
		return
	case form.Edit && old == nil:
		refuse(http.StatusConflict, scheduleChanged)
		return
	case !form.Edit && old != nil:
		refuse(http.StatusConflict, jobScheduleTaken)
		return
	}
	targets, ok := h.Triggers.(backupTargets)
	if !ok {
		refuse(http.StatusServiceUnavailable, "This stack's target cannot run a job.")
		return
	}
	name := "Job " + form.Job + " of " + stack.Name
	t := webhooks.Trigger{Name: name[:min(len(name), 100)], StackID: webhooks.StackID(stack.ID, stack.CreatedAt), TargetID: targets.BackupTargetID(stack),
		Action: webhooks.ActionJob, Enabled: true, Job: form.Job, Schedule: scheduleFrom(form.When, form.At, form.Zone)}
	if old != nil {
		t.ID, t.Version, t.Enabled = old.ID, old.Version, old.Enabled
	}
	if t.Enabled && !h.admitsSchedule(r.Context(), t) {
		refuse(http.StatusForbidden, "This stack cannot run a job on its target now.")
		return
	}
	if recipe := jobs(); recipe.Problem != "" {
		refuse(http.StatusServiceUnavailable, "The stack file cannot be read, so its jobs are unknown.")
		return
	} else if recipe.lacks(t.Job) {
		refuse(http.StatusBadRequest, NoJob(t.Job))
		return
	}
	made, ok := h.changing(w, r, stack.ID)
	if !ok {
		return
	}
	defer made()
	switch _, _, err := h.hooks().SaveTrigger(r.Context(), t); {
	case errors.Is(err, webhooks.ErrInvalid):
		refuse(http.StatusBadRequest, "Check the time and the IANA time zone.")
	case errors.Is(err, webhooks.ErrJobTaken):
		refuse(http.StatusConflict, jobScheduleTaken)
	case errors.Is(err, webhooks.ErrConflict):
		refuse(http.StatusConflict, scheduleChanged)
	case err != nil:
		refuse(http.StatusServiceUnavailable, "The schedule could not be stored.")
	default:
		h.renderSchedules(w, r, stack, jobs, scheduleAsk{}, http.StatusOK, "Schedule saved.", "")
	}
}

func (h *backupPages) admitsSchedule(ctx context.Context, t webhooks.Trigger) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return h.Triggers.Validate(ctx, t) == nil
}

// enableSchedule turns a schedule on or off, by the form's "on".
func (h *backupPages) enableSchedule(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.scheduleChange(w, r)
	if !ok {
		return
	}
	defer release()
	jobs := h.jobsOnce(r, stack)
	refuse := func(code int, why string) {
		h.renderSchedules(w, r, stack, jobs, scheduleAsk{}, code, "", why+" Nothing was changed.")
	}
	t, code, problem := h.scheduleOf(r.Context(), stack, r.PostForm.Get("job"))
	if t == nil {
		refuse(code, problem)
		return
	}
	on := r.PostForm.Get("on") == "1"
	if on && (h.Triggers == nil || !h.admitsSchedule(r.Context(), *t)) {
		refuse(http.StatusForbidden, "This stack cannot run a job on its target now. Edit the schedule.")
		return
	}
	made, ok := h.changing(w, r, stack.ID)
	if !ok {
		return
	}
	defer made()
	t.Enabled = on
	if _, _, err := h.hooks().SaveTrigger(r.Context(), *t); err != nil {
		refuse(http.StatusServiceUnavailable, "The schedule could not be stored.")
		return
	}
	notice := "Schedule turned off."
	if on {
		notice = "Schedule turned on."
	}
	h.renderSchedules(w, r, stack, jobs, scheduleAsk{}, http.StatusOK, notice, "")
}

func (h *backupPages) removeSchedule(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.scheduleChange(w, r)
	if !ok {
		return
	}
	defer release()
	jobs := h.jobsOnce(r, stack)
	t, code, problem := h.scheduleOf(r.Context(), stack, r.PostForm.Get("job"))
	if t == nil {
		h.renderSchedules(w, r, stack, jobs, scheduleAsk{}, code, "", problem)
		return
	}
	made, ok := h.changing(w, r, stack.ID)
	if !ok {
		return
	}
	defer made()
	if err := h.hooks().DeleteTrigger(r.Context(), t.ID, t.Version); err != nil {
		h.renderSchedules(w, r, stack, jobs, scheduleAsk{}, http.StatusServiceUnavailable, "", "The schedule could not be removed.")
		return
	}
	h.renderSchedules(w, r, stack, jobs, scheduleAsk{}, http.StatusOK, "Schedule removed.", "")
}

// runJobNow queues one run of a job's schedule and says why when it cannot. A
// recipe that cannot be read is left to the run, which records why it did not.
func (h *backupPages) runJobNow(ctx context.Context, stack *store.Stack, job string, jobs func() stackJobsData) (webhooks.IncomingRequest, int, string) {
	var none webhooks.IncomingRequest
	t, code, problem := h.scheduleOf(ctx, stack, job)
	if t == nil {
		return none, code, problem
	}
	if jobs().lacks(job) {
		return none, http.StatusConflict, NoJob(job)
	}
	run, err := h.hooks().RunJobNow(ctx, t.ID)
	switch {
	case errors.Is(err, webhooks.ErrBusy):
		return none, http.StatusConflict, "A run of the job is queued or running, or a request for this stack is unresolved."
	case errors.Is(err, webhooks.ErrConflict):
		return none, http.StatusConflict, "The schedule is off or changed."
	case err != nil:
		return none, http.StatusServiceUnavailable, "The run could not be queued."
	}
	return run, http.StatusAccepted, ""
}

func (h *backupPages) runSchedule(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.scheduleChange(w, r)
	if !ok {
		return
	}
	defer release()
	jobs := h.jobsOnce(r, stack)
	if _, code, problem := h.runJobNow(r.Context(), stack, r.PostForm.Get("job"), jobs); problem != "" {
		h.renderSchedules(w, r, stack, jobs, scheduleAsk{}, code, "", problem+" Nothing was started.")
		return
	}
	h.renderSchedules(w, r, stack, jobs, scheduleAsk{}, http.StatusOK, "Run queued.", "")
}

// ---------------------------------------------------------------- API

// schedulesAPI is GET /api/stacks/{host}/{name}/schedules: the stack's job
// schedules as the page shows them.
func (h *backupPages) schedulesAPI(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.backupAccess(w, r, false)
	if !ok {
		return
	}
	if h.hooks() == nil {
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": schedulesOff})
		return
	}
	list, err := h.readSchedules(r.Context(), stack)
	if err != nil {
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": schedulesUnread})
		return
	}
	out := []map[string]any{}
	for _, s := range list {
		t := s.Trigger
		row := map[string]any{"job": t.Job, "at": t.Schedule.At, "zone": t.Schedule.Zone, "day": t.Schedule.Day, "every_minutes": t.Schedule.Every,
			"enabled": t.Enabled, "other_target": s.Moved, "last": nil}
		if last := s.Last; last != nil {
			row["last"] = map[string]any{"request_id": last.ID, "status": last.Status, "outcome": last.Outcome, "reason": last.Reason, "at": last.CreatedAt, "updated_at": last.UpdatedAt}
		}
		out = append(out, row)
	}
	hooksReply(w, http.StatusOK, map[string]any{"schedules": out})
}

// runScheduleAPI is POST /api/stacks/{host}/{name}/schedules/run: "Run now" of
// the job's schedule.
func (h *backupPages) runScheduleAPI(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.backupAccess(w, r, false)
	if !ok {
		return
	}
	if h.hooks() == nil {
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": schedulesOff})
		return
	}
	var in struct {
		Job string `json:"job"`
	}
	if !hooksDecode(w, r, &in) {
		return
	}
	run, code, problem := h.runJobNow(r.Context(), stack, in.Job, h.jobsOnce(r, stack))
	if problem != "" {
		hooksReply(w, code, map[string]string{"error": problem + " Nothing was started."})
		return
	}
	hooksReply(w, code, map[string]string{"request_id": run.ID})
}
