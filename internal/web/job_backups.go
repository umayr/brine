package web

// Stack → Backups: what backs the stack up by its recipe's schedules
// (recipe_backup.go) and, for a stack that still has one, its backup schedule of
// Brine's: a save of the stack's data, or one manual job of the stack, run daily
// or weekly. That schedule and queue are the webhook schedules', and the run is
// the save or the job action's. No new one is made. Brine knows only whether a
// run succeeded, and nothing of where or how a job keeps data.
// (Brine's backup of its own state is settings_backup.go.)

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// backupPages are the backups of the stacks and of Brine itself, and where they go.
type backupPages struct {
	*Handler
	mu       sync.Mutex
	outcomes map[string]stashedOutcome
}

func (h *backupPages) routes(r router) {
	r.Get("/web/stacks/{host}/{name}/backups", h.stackBackups)
	r.Post("/web/stacks/{host}/{name}/backups", h.saveStackBackup)
	r.Post("/web/stacks/{host}/{name}/backups/run", h.runStackBackup)
	r.Post("/web/stacks/{host}/{name}/backups/job", h.chooseBackupJob)
	r.Post("/web/stacks/{host}/{name}/backups/remove", h.removeStackBackup)
	r.Post("/web/stacks/{host}/{name}/backups/destination", h.chooseDestination)
	r.Get("/api/stacks/{host}/{name}/backup", h.backupAPI)
	r.Post("/api/stacks/{host}/{name}/backup", h.backupAPI)
	r.short.Get("/settings/backup", h.settingsBackup)
	r.long.Post("/settings/backup/run", h.backupRun)
	r.long.Post("/settings/backup/destinations", h.destinationSave)
	r.long.Post("/settings/backup/destinations/delete", h.destinationDelete)
}

// backupTargets says which target a stack's backup schedule is bound to.
type backupTargets interface {
	BackupTargetID(*store.Stack) string
}

type stackBackup = findings.StackBackup

// backupSchedules is the backup schedule of each stack that has one, by the
// stack's identity.
func backupSchedules(all []webhooks.Trigger) map[string]webhooks.Trigger {
	schedules := map[string]webhooks.Trigger{}
	for _, t := range all {
		if t.Action == webhooks.ActionBackup {
			schedules[t.StackID] = t
		}
	}
	return schedules
}

// backupMetrics reads the backup schedules once for a scrape and returns what
// adds one stack's samples, of whichever backs it up: its backup schedule, the
// scheduled saves of its data and its backup job. A stack with none has none.
func (h *backupPages) backupMetrics() func(e exposition, st *store.Stack, labels ...string) {
	ctx := context.Background()
	var schedules map[string]webhooks.Trigger
	var listErr error
	if h.Webhooks != nil {
		var all []webhooks.Trigger
		all, listErr = h.Webhooks.Triggers(ctx)
		schedules = backupSchedules(all)
	}
	return func(e exposition, st *store.Stack, labels ...string) {
		if listErr != nil {
			e.flag("brine_stack_backup_readable", false, labels...)
			return
		}
		runs := h.recipeRuns(st)
		t, ok := schedules[webhooks.StackID(st.ID, st.CreatedAt)]
		if ok {
			last, lastErr := h.Webhooks.LastBackup(ctx, t.ID)
			success, successErr := h.Webhooks.LastBackupSuccess(ctx, t.ID)
			runs.Any, runs.Unread = true, runs.Unread || lastErr != nil || successErr != nil
			// A success from before the stack moved says nothing of where it is now.
			here := func(r *webhooks.IncomingRequest) bool {
				targets, ok := h.Triggers.(backupTargets)
				return !ok || r.Binding.TargetID == targets.BackupTargetID(st)
			}
			if last != nil && last.CreatedAt.After(runs.Last) {
				tone, label, _ := findings.BackupResult(last)
				if tone != "ok" || here(last) {
					if tone == "ok" { // a save's word is the page's; the series says what a job's does
						label = "Succeeded"
					}
					runs.Last, runs.Result = last.CreatedAt, strings.ReplaceAll(strings.ToLower(label), " ", "_")
				}
			}
			if success != nil && here(success) && success.CreatedAt.After(runs.Success) {
				runs.Success = success.CreatedAt
			}
		}
		if !runs.Any {
			return
		}
		e.flag("brine_stack_backup_readable", !runs.Unread, labels...)
		if runs.Unread {
			return
		}
		if !runs.Last.IsZero() {
			e.add("brine_stack_last_backup_info", 1, append(slices.Clone(labels), "result", runs.Result)...)
			e.add("brine_stack_last_backup_timestamp_seconds", runs.Last.Unix(), labels...)
		}
		if !runs.Success.IsZero() {
			e.add("brine_stack_last_backup_success_timestamp_seconds", runs.Success.Unix(), labels...)
		}
	}
}

// stackBackupConcern is why a stack's backup needs attention, or ok false.
func stackBackupConcern(b stackBackup, now time.Time) (sev, kind, why string, at time.Time, ok bool) {
	f, ok := findings.StackBackupFinding(b, now)
	return string(f.Severity), f.Word, f.Reason, f.Since, ok
}

// readStackBackup reads a stack's backup schedule and last run; nil when it has
// none.
func (h *backupPages) readStackBackup(ctx context.Context, stack *store.Stack) (*stackBackup, error) {
	t, err := h.Webhooks.BackupTrigger(ctx, webhooks.StackID(stack.ID, stack.CreatedAt))
	if err != nil || t == nil {
		return nil, err
	}
	return h.stackBackupOf(ctx, stack, *t)
}

// backupFact is a stack's last backup as a fact under its name: when, and in
// words what is wrong or not known.
type backupFact struct {
	Level, Text string
	At          time.Time
}

func (h *backupPages) fact(ctx context.Context, stack *store.Stack) *backupFact {
	var b *stackBackup
	if h.Webhooks != nil {
		var err error
		if b, err = h.readStackBackup(ctx, stack); err != nil {
			return &backupFact{Level: levelUnknown, Text: "Unknown"}
		}
	}
	if b == nil {
		if at := h.recipeRuns(stack).Success; !at.IsZero() {
			return &backupFact{At: at}
		}
		return nil
	}
	if job := h.Deploys.SeenJob(stack, stack.BackupJob); job != nil {
		b.JobSucceeded = job.Succeeded
	}
	if sev, kind, _, at, ok := stackBackupConcern(*b, time.Now()); ok {
		return &backupFact{Level: noticeLevel(sev, kind), Text: capitalize(strings.TrimPrefix(strings.TrimPrefix(kind, "Backup "), "backup ")), At: at}
	}
	if b.Last == nil {
		return &backupFact{Level: levelOff, Text: "None yet"}
	}
	if findings.NotRunning(b.Last) {
		return &backupFact{Level: levelOff, Text: "Skipped", At: b.Last.CreatedAt}
	}
	if tone, label, _ := findings.BackupResult(b.Last); tone != "ok" {
		return &backupFact{Level: levelRunning, Text: label, At: b.Last.CreatedAt}
	}
	return &backupFact{At: b.Last.CreatedAt}
}

func (h *backupPages) stackBackupOf(ctx context.Context, stack *store.Stack, t webhooks.Trigger) (*stackBackup, error) {
	last, err := h.Webhooks.LastBackup(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	b := &stackBackup{Stack: h.at(stack), Schedule: t, Last: last}
	if last != nil {
		if tone, _, _ := findings.BackupResult(last); tone != "ok" {
			if b.Success, err = h.Webhooks.LastBackupSuccess(ctx, t.ID); err != nil {
				return nil, err
			}
		}
	}
	if targets, ok := h.Triggers.(backupTargets); ok {
		b.Moved = targets.BackupTargetID(stack) != t.TargetID
	}
	return b, nil
}

// readStackBackups reads every stack's, from the triggers already listed. One
// that cannot be read makes the whole set unavailable rather than partial.
func (h *backupPages) readStackBackups(ctx context.Context, stacks []*store.Stack, triggers []webhooks.Trigger) ([]stackBackup, bool) {
	schedules := backupSchedules(triggers)
	var out []stackBackup
	for _, st := range stacks {
		t, ok := schedules[webhooks.StackID(st.ID, st.CreatedAt)]
		if !ok {
			continue
		}
		b, err := h.stackBackupOf(ctx, st, t)
		if err != nil {
			return nil, true
		}
		out = append(out, *b)
	}
	return out, false
}

// ---------------------------------------------------------------- page

type backupPanel struct {
	Ref   string
	Stack string
	// Off says why Brine's backup schedules cannot be shown; nothing of them is
	// then known.
	Off    string
	Unread bool // Off because the records could not be read
	Notice string
	Error  string
	recipeBackup
	// Schedule is the backup schedule of a stack that still has one.
	Schedule *webhooks.Trigger
	// Hide is the menu of the stack's No backup, and Hidden the hiding of it,
	// where there is no such schedule and it is one that needs a person.
	Hide   *hideMenu
	Hidden *hiddenEntry
	// RestoreData and RestoreJob are the ways back that are told.
	RestoreData, RestoreJob bool
	// The schedule's values. Of is "data" or "job", and empty while what is
	// backed up has to be chosen, as Job is while a job has to. Day is "" for
	// daily.
	Of, Job, Day, At, Zone string
	MaxAge                 int
	// Follows says that the limit is its day's preset, and changes with the day.
	Follows bool
	// Data is what is known of the stack's data, read only for the owner.
	Data backupData
	// Recipe is what the saved stack file offers, read only for who may run a
	// job.
	Recipe stackJobsData
	// Gone says that the recipe no longer has the scheduled job.
	Gone string
	// Last is nil when no run is recorded.
	Last        *webhooks.IncomingRequest
	Tone, Label string
	// Why is why the last run did not succeed, where no alert says it.
	Why             string
	ConcernKind     string
	ConcernReason   string
	ConcernTone     string
	BlockedByUnsure bool
	// Destination is the owner's choice of where the recipe's blocks copy to.
	Destination *stackDestination
	may
}

// backupData is what is known of the stack's data for the schedule form.
type backupData struct {
	// Offered says that it can be chosen.
	Offered bool
	// Note says why it cannot, or what is not known.
	Note string
	// Stops says that services stop while they are saved.
	Stops bool
}

// backupData offers the stack's data when a service of the deployed stack has a
// snapshot block, which the deploy's record says: no host is asked. A schedule
// that saves it already stays a choice while what is deployed is not known.
func (h *backupPages) backupData(ctx context.Context, stack *store.Stack, saving bool, recipe stackJobsData) backupData {
	// The records say what was deployed also while deploys there are off.
	host, on := h.Deploys.Host(stack)
	if !on && host == "" {
		host = hostdeploy.LocalHost
	}
	services, last, err := h.Deploys.Requests.SavedServices(stack.ID, host)
	d := backupData{Offered: len(services) > 0}
	unknown := ""
	switch {
	case errors.Is(err, hostdeploy.ErrSaveDeployFailed):
		unknown = "the last deploy did not succeed"
	case errors.Is(err, hostdeploy.ErrSaveRecovered):
		unknown = "the stack was recovered since the last deploy"
	case err != nil:
		unknown = "the deploy records cannot be read"
	}
	switch {
	case unknown != "":
		d.Offered, d.Note = saving, "Stack data: not known, "+unknown+"."
	case d.Offered:
	case len(recipe.Snapshots) > 0:
		d.Note = "Stack data: deploy the stack first."
	case saving:
		d.Note = "Stack data: the deployed stack has no snapshot block."
	}
	if d.Offered {
		d.Stops = true
		// The saved file says how the deployed blocks save only while it is
		// what was deployed.
		if last != nil && len(recipe.Snapshots) > 0 && !recipe.SnapshotsStop {
			how, _ := h.Deploys.SourceSince(ctx, stack, last)
			d.Stops = how != "same"
		}
	}
	return d
}

// weekday is a schedule's day in words.
func weekday(day string) string {
	for d := time.Sunday; d <= time.Saturday; d++ {
		if strings.EqualFold(d.String()[:3], day) {
			return d.String()
		}
	}
	return day
}

// When is how often the schedule runs, in words.
func (p backupPanel) When() string {
	return scheduleDays(p.Schedule.Schedule.Day)
}

// scheduleDays are the days of a schedule in words.
func scheduleDays(day string) string {
	if day != "" {
		return "weekly on " + weekday(day)
	}
	return "daily"
}

// Days are the choices of when: "" is daily.
func (backupPanel) Days() []ruleChoice {
	out := []ruleChoice{{Label: "Daily"}}
	for _, day := range webhooks.UpdateDays {
		out = append(out, ruleChoice{Value: day, Label: weekday(day)})
	}
	return out
}

// Presets are the limits of a daily and of a weekly schedule.
func (backupPanel) Presets() map[string]int {
	return map[string]int{"Daily": webhooks.DefaultBackupMaxAgeHours, "Weekly": webhooks.WeeklyBackupMaxAgeHours}
}

// backupAccess admits a signed-in account, whose role the route already
// checked, and for a change only the browser
// session that passed the CSRF check, as schedules and jobs do.
func (h *backupPages) backupAccess(w http.ResponseWriter, r *http.Request, write bool) (*store.Stack, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.Authenticated(r) {
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
		return nil, false
	}
	if !auth.IsAccount(r) || (write && !auth.CookieAuthenticated(r)) {
		http.Error(w, "Only the owner, signed in with a browser session, can change this", http.StatusForbidden)
		return nil, false
	}
	stack, err := h.stackNamed(r)
	if err != nil {
		if errors.Is(err, store.ErrStackNotFound) {
			http.Error(w, "Stack not found", http.StatusNotFound)
		} else {
			http.Error(w, "Stack metadata unavailable", http.StatusInternalServerError)
		}
		return nil, false
	}
	return stack, true
}

// jobsOnce reads the recipe's jobs when first asked for, so that a change that
// checks them and the page that answers it evaluate the recipe once.
func (h *backupPages) jobsOnce(r *http.Request, stack *store.Stack) func() stackJobsData {
	return sync.OnceValue(func() stackJobsData { return h.recipeJobs(r.Context(), stack) })
}

func (h *backupPages) renderBackups(w http.ResponseWriter, r *http.Request, stack *store.Stack, jobs func() stackJobsData, code int, notice, problem string) {
	p := backupPanel{may: mayOf(r), Stack: stack.Name, Ref: h.at(stack), Notice: notice, Error: problem, At: "03:00", MaxAge: webhooks.DefaultBackupMaxAgeHours}
	if p.CanOwn() {
		p.Destination = h.stackDestination(stack)
	}
	p.recipeBackup = h.readRecipeBackup(r.Context(), stack)
	var b *stackBackup
	var err error
	if h.Webhooks == nil {
		p.Off, p.Unread = h.noWebhooks(), h.WebhooksFailed
	} else if b, err = h.readStackBackup(r.Context(), stack); err != nil {
		p.Off, p.Unread = "The backup schedule and its records cannot be read, so nothing is known about backups.", true
	}
	if b != nil {
		if p.CanOwn() || p.CanRun() {
			p.Recipe = jobs()
		}
		b.JobSucceeded = p.succeeded
		t := b.Schedule
		p.Schedule, p.Job, p.At, p.Zone, p.MaxAge = &t, t.Job, t.Schedule.At, t.Schedule.Zone, t.MaxAgeHours
		p.Day, p.Of = t.Schedule.Day, "job"
		if t.SavesData() {
			p.Of = "data"
		}
		why := ""
		if b.Last != nil {
			p.Last = b.Last
			p.Tone, p.Label, why = findings.BackupResult(b.Last)
			p.BlockedByUnsure = b.Last.Status == "unknown" || b.Last.Reason == "schedule_busy"
		}
		if sev, kind, concern, _, ok := stackBackupConcern(*b, time.Now()); ok {
			p.ConcernTone, p.ConcernKind, p.ConcernReason = sev, kind, concern
		}
		// A success has no reason to give.
		if p.Tone != "ok" && why != p.ConcernReason {
			p.Why = why
		}
		if p.CanRun() && !t.SavesData() && p.Recipe.lacks(t.Job) {
			p.Gone = NoJob(t.Job)
			if p.CanOwn() && len(p.Recipe.Jobs) > 0 {
				p.Gone += " Choose another below."
			}
		}
		if p.CanOwn() {
			p.Data = h.backupData(r.Context(), stack, t.SavesData(), p.Recipe)
		}
		p.RestoreData = t.SavesData()
		p.RestoreJob = !p.RestoreData || p.Chosen != ""
	} else {
		if p.Off == "" {
			p.Hide, p.Hidden = h.noBackupMessage(r, stack)
		}
		p.RestoreData = h.backupData(r.Context(), stack, false, stackJobsData{}).Offered
		p.RestoreJob = !p.RestoreData || p.Chosen != ""
	}
	p.Single = p.Schedule == nil && len(p.Lines) == 1
	// A refused save keeps what was typed.
	if code != http.StatusOK && r.PostForm.Has("at") {
		p.Of, p.Job, p.Day, p.At, p.Zone = r.PostForm.Get("of"), r.PostForm.Get("job"), r.PostForm.Get("day"), r.PostForm.Get("at"), r.PostForm.Get("zone")
		if p.Of == "" && p.Job != "" {
			p.Of = "job"
		}
		if hours, err := strconv.Atoi(r.PostForm.Get("max_age_hours")); err == nil {
			p.MaxAge = hours
		}
	}
	if p.Of == "data" && !p.Data.Offered || p.Of == "job" && len(p.Recipe.Jobs) == 0 {
		p.Of = ""
	}
	// The only job is chosen; of several, none is chosen for the owner.
	if !slices.Contains(p.Recipe.Jobs, p.Job) {
		p.Job = ""
		if len(p.Recipe.Jobs) == 1 {
			p.Job = p.Recipe.Jobs[0]
		}
	}
	p.Follows = p.MaxAge == webhooks.BackupMaxAgeFor(p.Day)
	if code != http.StatusOK {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Brine-Backups", "refused")
		w.WriteHeader(code)
	}
	h.render(w, "stack-backups", p)
}

func (h *backupPages) stackBackups(w http.ResponseWriter, r *http.Request) {
	if stack, ok := h.backupAccess(w, r, false); ok {
		h.renderBackups(w, r, stack, h.jobsOnce(r, stack), http.StatusOK, "", "")
	}
}

// backupChange admits a change and holds the session until it is done, as
// saving a schedule does.
func (h *backupPages) backupChange(w http.ResponseWriter, r *http.Request) (*store.Stack, *http.Request, func(), bool) {
	stack, r, release, ok := h.ownerChange(w, r)
	if ok && h.Webhooks == nil {
		release()
		h.renderBackups(w, r, stack, h.jobsOnce(r, stack), http.StatusServiceUnavailable, "", h.noWebhooks())
		return nil, r, nil, false
	}
	return stack, r, release, ok
}

func (h *backupPages) saveStackBackup(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.backupChange(w, r)
	if !ok {
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	jobs := h.jobsOnce(r, stack)
	refuse := func(code int, why string) {
		h.renderBackups(w, r, stack, jobs, code, "", why+" Nothing was saved.")
	}
	if r.ParseForm() != nil {
		refuse(http.StatusBadRequest, "The request could not be read.")
		return
	}
	hours, err := strconv.Atoi(r.PostFormValue("max_age_hours"))
	// A backup of the stack's data is asked for by name, so that a form without a
	// job is not taken for one.
	job, data := strings.TrimSpace(r.PostFormValue("job")), r.PostFormValue("of") == "data"
	if err != nil || hours < 1 || (job == "") != data {
		refuse(http.StatusBadRequest, "Choose what to back up and a limit of at least one hour.")
		return
	}
	targets, ok := h.Triggers.(backupTargets)
	if !ok {
		refuse(http.StatusServiceUnavailable, "This stack's target cannot run a backup.")
		return
	}
	stackID := webhooks.StackID(stack.ID, stack.CreatedAt)
	old, err := h.Webhooks.BackupTrigger(r.Context(), stackID)
	if err != nil {
		refuse(http.StatusServiceUnavailable, "The current schedule cannot be read.")
		return
	}
	name := "Backup of " + stack.Name
	t := webhooks.Trigger{Name: name[:min(len(name), 100)], StackID: stackID, TargetID: targets.BackupTargetID(stack), Action: webhooks.ActionBackup, Enabled: true, Job: job, MaxAgeHours: hours,
		Schedule: &webhooks.DailySchedule{At: r.PostFormValue("at"), Zone: strings.TrimSpace(r.PostFormValue("zone")), Day: r.PostFormValue("day")}}
	if old == nil {
		refuse(http.StatusConflict, "A new schedule goes in the stack file.")
		return
	}
	t.ID, t.Version = old.ID, old.Version
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if h.Triggers.Validate(ctx, t) != nil {
		refuse(http.StatusForbidden, "This stack cannot run a backup on its target now.")
		return
	}
	// A save reads the deployed stack file, which the run checks.
	if !data {
		if recipe := jobs(); recipe.Problem != "" {
			refuse(http.StatusServiceUnavailable, "The stack file cannot be read, so its jobs are unknown.")
			return
		} else if recipe.lacks(job) {
			refuse(http.StatusBadRequest, NoJob(job))
			return
		}
	}
	made, ok := h.changing(w, r, stack.ID)
	if !ok {
		return
	}
	defer made()
	switch _, _, err := h.Webhooks.SaveTrigger(r.Context(), t); {
	case errors.Is(err, webhooks.ErrInvalid):
		refuse(http.StatusBadRequest, "Check the job name, the time, the IANA time zone and the limit.")
	case errors.Is(err, webhooks.ErrConflict):
		refuse(http.StatusConflict, "The schedule changed meanwhile.")
	case err != nil:
		refuse(http.StatusServiceUnavailable, "The schedule could not be stored.")
	default:
		h.renderBackups(w, r, stack, jobs, http.StatusOK, "Schedule saved.", "")
	}
}

func (h *backupPages) removeStackBackup(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.backupChange(w, r)
	if !ok {
		return
	}
	defer release()
	made, ok := h.changing(w, r, stack.ID)
	if !ok {
		return
	}
	defer made()
	t, err := h.Webhooks.BackupTrigger(r.Context(), webhooks.StackID(stack.ID, stack.CreatedAt))
	if err == nil && t != nil {
		err = h.Webhooks.DeleteTrigger(r.Context(), t.ID, t.Version)
	}
	if err != nil {
		h.renderBackups(w, r, stack, h.jobsOnce(r, stack), http.StatusServiceUnavailable, "", "The schedule could not be removed.")
		return
	}
	h.renderBackups(w, r, stack, h.jobsOnce(r, stack), http.StatusOK, "Schedule removed. A backup already running is not stopped, and no data is deleted.", "")
}

// noBackupMessage is the menu that hides the stack's No backup, or how it is
// hidden. Both are nil for a stack that needs no backup by what was read.
func (h *backupPages) noBackupMessage(r *http.Request, stack *store.Stack) (*hideMenu, *hiddenEntry) {
	snap := h.home.readAttention(r)
	of := func(i attentionItem) bool { return i.code == findings.StackNoBackup && i.about.StackID == stack.ID }
	if n := slices.IndexFunc(snap.Items, of); n >= 0 {
		menu := snap.Items[n].Hide
		if menu != nil {
			menu.ID, menu.Outline = "hide-backup", true
		}
		return menu, nil
	}
	if n := slices.IndexFunc(snap.Hidden, of); n >= 0 {
		return nil, &h.hiddenEntries(r, snap.Hidden[n:n+1])[0]
	}
	return nil, nil
}

// backUpNow runs the stack's backup now and says why when it cannot: one run of
// its backup schedule, queued, or without one what its recipe's schedules back it
// up with. A recipe that cannot be read is left to the run, which reads it before
// it sends anything and records why it did not.
func (h *backupPages) backUpNow(r *http.Request, stack *store.Stack, jobs func() stackJobsData) (map[string]string, int, string) {
	var t *webhooks.Trigger
	if h.Webhooks != nil {
		var err error
		if t, err = h.Webhooks.BackupTrigger(r.Context(), webhooks.StackID(stack.ID, stack.CreatedAt)); err != nil {
			return nil, http.StatusServiceUnavailable, "The backup schedule cannot be read."
		}
	}
	if t == nil {
		return h.backUpByRecipe(r, stack)
	}
	if !t.SavesData() && jobs().lacks(t.Job) {
		return nil, http.StatusConflict, NoJob(t.Job)
	}
	run, err := h.Webhooks.BackUpNow(r.Context(), t.ID)
	switch {
	case errors.Is(err, webhooks.ErrBusy):
		return nil, http.StatusConflict, "A request for this stack is queued, running or unresolved."
	case errors.Is(err, webhooks.ErrConflict):
		return nil, http.StatusConflict, "The backup schedule is off or changed."
	case err != nil:
		return nil, http.StatusServiceUnavailable, "The run could not be queued."
	}
	return map[string]string{"request_id": run.ID, "backup_id": run.BackupID}, http.StatusAccepted, ""
}

func (h *backupPages) runStackBackup(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	jobs := h.jobsOnce(r, stack)
	started, code, problem := h.backUpNow(r, stack, jobs)
	if problem != "" {
		if !strings.HasSuffix(problem, " Nothing was started.") && code != http.StatusBadGateway {
			problem += " Nothing was started."
		}
		h.renderBackups(w, r, stack, jobs, code, "", problem)
		return
	}
	notice := "Backup started. Refresh to see its result."
	if started["backup_id"] != "" {
		notice = "Backup queued. Refresh to see its result."
	}
	h.renderBackups(w, r, stack, jobs, http.StatusOK, notice, "")
}

// ---------------------------------------------------------------- API

// backupAPI is GET and POST /api/stacks/{host}/{name}/backup: the stack's backup
// schedule and backup job, and "Back up now". The owner's session and token may use
// it, as they may run a job.
func (h *backupPages) backupAPI(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.backupAccess(w, r, false)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		started, code, problem := h.backUpNow(r, stack, h.jobsOnce(r, stack))
		if problem != "" {
			if !strings.HasSuffix(problem, " Nothing was started.") && code != http.StatusBadGateway {
				problem += " Nothing was started."
			}
			hooksReply(w, code, map[string]string{"error": problem})
			return
		}
		hooksReply(w, code, started)
		return
	}
	if h.Webhooks == nil {
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": h.noWebhooks()})
		return
	}
	b, err := h.readStackBackup(r.Context(), stack)
	if err != nil {
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": "The backup schedule and its records cannot be read."})
		return
	}
	// No restore is ever tested, so none is proven.
	out := map[string]any{"configured": b != nil, "backup_job": stack.BackupJob, "restore_proven": false}
	if b != nil {
		if job := h.Deploys.SeenJob(stack, stack.BackupJob); job != nil {
			b.JobSucceeded = job.Succeeded
		}
		t := b.Schedule
		// job is empty for a backup of the stack's data, and day for a daily one.
		out["job"], out["at"], out["zone"], out["max_age_hours"], out["enabled"] = t.Job, t.Schedule.At, t.Schedule.Zone, t.MaxAgeHours, t.Enabled
		out["day"] = t.Schedule.Day
		out["last"] = nil
		if last := b.Last; last != nil {
			out["last"] = map[string]any{"request_id": last.ID, "backup_id": last.BackupID, "status": last.Status, "outcome": last.Outcome, "reason": last.Reason, "at": last.CreatedAt, "updated_at": last.UpdatedAt}
		}
		var concerns []string
		if _, kind, _, _, concern := stackBackupConcern(*b, time.Now()); concern {
			concerns = append(concerns, kind)
		}
		out["attention"] = slices.Clip(concerns)
	}
	hooksReply(w, http.StatusOK, out)
}
