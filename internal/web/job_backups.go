package web

// Stack → Backups: one manual job of a stack, run daily as its backup. The
// schedule, queue and run are the webhook schedules' and the job action's.
// Brine knows only whether the job succeeded, never where or how data is kept.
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
// adds one stack's samples. A stack with no schedule has none.
func (h *backupPages) backupMetrics() func(e exposition, st *store.Stack, labels ...string) {
	if h.hooks() == nil {
		return func(exposition, *store.Stack, ...string) {}
	}
	ctx := context.Background()
	all, listErr := h.hooks().Triggers(ctx)
	schedules := backupSchedules(all)
	return func(e exposition, st *store.Stack, labels ...string) {
		if listErr != nil {
			e.flag("brine_stack_backup_readable", false, labels...)
			return
		}
		t, ok := schedules[webhooks.StackID(st.ID, st.CreatedAt)]
		if !ok {
			return
		}
		last, lastErr := h.hooks().LastBackup(ctx, t.ID)
		success, successErr := h.hooks().LastBackupSuccess(ctx, t.ID)
		e.flag("brine_stack_backup_readable", lastErr == nil && successErr == nil, labels...)
		if lastErr != nil || successErr != nil || last == nil {
			return
		}
		// A success from before the stack moved says nothing of where it is now.
		here := func(r *webhooks.IncomingRequest) bool {
			targets, ok := h.Triggers.(backupTargets)
			return !ok || r.Binding.TargetID == targets.BackupTargetID(st)
		}
		tone, label, _ := findings.BackupResult(last)
		if tone != "ok" || here(last) {
			result := strings.ReplaceAll(strings.ToLower(label), " ", "_")
			e.add("brine_stack_last_backup_info", 1, append(slices.Clone(labels), "result", result)...)
			e.add("brine_stack_last_backup_timestamp_seconds", last.CreatedAt.Unix(), labels...)
		}
		if success != nil && here(success) {
			e.add("brine_stack_last_backup_success_timestamp_seconds", success.CreatedAt.Unix(), labels...)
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
	t, err := h.hooks().BackupTrigger(ctx, webhooks.StackID(stack.ID, stack.CreatedAt))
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
	if h.hooks() == nil {
		return nil
	}
	b, err := h.readStackBackup(ctx, stack)
	if err != nil {
		return &backupFact{Level: levelUnknown, Text: "Unknown"}
	}
	if b == nil {
		return nil
	}
	if sev, kind, _, at, ok := stackBackupConcern(*b, time.Now()); ok {
		return &backupFact{Level: noticeLevel(sev, kind), Text: capitalize(strings.TrimPrefix(strings.TrimPrefix(kind, "Backup "), "backup ")), At: at}
	}
	if b.Last == nil {
		return &backupFact{Level: levelOff, Text: "None yet"}
	}
	if tone, label, _ := findings.BackupResult(b.Last); tone != "ok" {
		return &backupFact{Level: levelRunning, Text: label, At: b.Last.CreatedAt}
	}
	return &backupFact{At: b.Last.CreatedAt}
}

func (h *backupPages) stackBackupOf(ctx context.Context, stack *store.Stack, t webhooks.Trigger) (*stackBackup, error) {
	last, err := h.hooks().LastBackup(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	b := &stackBackup{Stack: h.at(stack), Schedule: t, Last: last}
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
	// Off says why backups cannot be shown or set; nothing else is then known.
	Off      string
	Unread   bool // Off because the records could not be read
	Notice   string
	Error    string
	Schedule *webhooks.Trigger
	// The form's values. Job is empty while one has to be chosen.
	Job, At, Zone string
	MaxAge        int
	// Recipe is the jobs to choose from, read only for who may run one.
	Recipe stackJobsData
	// Gone says that the recipe no longer has the scheduled job.
	Gone string
	// Last is nil when no run is recorded.
	Last            *webhooks.IncomingRequest
	Tone, Label     string
	ConcernKind     string
	ConcernReason   string
	ConcernTone     string
	BlockedByUnsure bool
	// Destination is the owner's choice of where the recipe's blocks copy to.
	Destination *stackDestination
	may
}

const backupsOff = "Scheduled backups use Brine's schedules, which need webhooks to be enabled in the server configuration."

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
	if h.hooks() == nil {
		p.Off = backupsOff
	} else if b, err := h.readStackBackup(r.Context(), stack); err != nil {
		p.Off, p.Unread = "The backup schedule and its records cannot be read, so nothing is known about backups.", true
	} else {
		if p.CanOwn() || p.CanRun() && b != nil {
			p.Recipe = jobs()
		}
		if b != nil {
			t := b.Schedule
			p.Schedule, p.Job, p.At, p.Zone, p.MaxAge = &t, t.Job, t.Schedule.At, t.Schedule.Zone, t.MaxAgeHours
			if b.Last != nil {
				p.Last = b.Last
				p.Tone, p.Label, _ = findings.BackupResult(b.Last)
				p.BlockedByUnsure = b.Last.Status == "unknown" || b.Last.Reason == "schedule_busy"
			}
			if sev, kind, why, _, ok := stackBackupConcern(*b, time.Now()); ok {
				p.ConcernTone, p.ConcernKind, p.ConcernReason = sev, kind, why
			}
			if p.CanRun() && p.Recipe.lacks(t.Job) {
				p.Gone = NoJob(t.Job)
				if p.CanOwn() && len(p.Recipe.Jobs) > 0 {
					p.Gone += " Choose another below."
				}
			}
		}
	}
	// A refused save keeps what was typed.
	if code != http.StatusOK && r.PostForm.Has("job") {
		p.Job, p.At, p.Zone = r.PostForm.Get("job"), r.PostForm.Get("at"), r.PostForm.Get("zone")
		if hours, err := strconv.Atoi(r.PostForm.Get("max_age_hours")); err == nil {
			p.MaxAge = hours
		}
	}
	// The only job is chosen; of several, none is chosen for the owner.
	if !slices.Contains(p.Recipe.Jobs, p.Job) {
		p.Job = ""
		if len(p.Recipe.Jobs) == 1 {
			p.Job = p.Recipe.Jobs[0]
		}
	}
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
	if ok && h.hooks() == nil {
		release()
		h.renderBackups(w, r, stack, h.jobsOnce(r, stack), http.StatusServiceUnavailable, "", backupsOff)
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
	job := strings.TrimSpace(r.PostFormValue("job"))
	if err != nil || hours < 1 || job == "" {
		refuse(http.StatusBadRequest, "Choose a job and a limit of at least one hour.")
		return
	}
	targets, ok := h.Triggers.(backupTargets)
	if !ok {
		refuse(http.StatusServiceUnavailable, "This stack's target cannot run a backup.")
		return
	}
	stackID := webhooks.StackID(stack.ID, stack.CreatedAt)
	old, err := h.hooks().BackupTrigger(r.Context(), stackID)
	if err != nil {
		refuse(http.StatusServiceUnavailable, "The current schedule cannot be read.")
		return
	}
	name := "Backup of " + stack.Name
	t := webhooks.Trigger{Name: name[:min(len(name), 100)], StackID: stackID, TargetID: targets.BackupTargetID(stack), Action: webhooks.ActionBackup, Enabled: true, Job: job, MaxAgeHours: hours,
		Schedule: &webhooks.DailySchedule{At: r.PostFormValue("at"), Zone: strings.TrimSpace(r.PostFormValue("zone"))}}
	if old != nil {
		t.ID, t.Version = old.ID, old.Version
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if h.Triggers.Validate(ctx, t) != nil {
		refuse(http.StatusForbidden, "This stack cannot run a backup job on its target now.")
		return
	}
	if recipe := jobs(); recipe.Problem != "" {
		refuse(http.StatusServiceUnavailable, "The stack file cannot be read, so its jobs are unknown.")
		return
	} else if recipe.lacks(job) {
		refuse(http.StatusBadRequest, NoJob(job))
		return
	}
	made, ok := h.changing(w, r, stack.ID)
	if !ok {
		return
	}
	defer made()
	switch _, _, err := h.hooks().SaveTrigger(r.Context(), t); {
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
	t, err := h.hooks().BackupTrigger(r.Context(), webhooks.StackID(stack.ID, stack.CreatedAt))
	if err == nil && t != nil {
		err = h.hooks().DeleteTrigger(r.Context(), t.ID, t.Version)
	}
	if err != nil {
		h.renderBackups(w, r, stack, h.jobsOnce(r, stack), http.StatusServiceUnavailable, "", "The schedule could not be removed.")
		return
	}
	h.renderBackups(w, r, stack, h.jobsOnce(r, stack), http.StatusOK, "Schedule removed. A backup already running is not stopped, and no data is deleted.", "")
}

// backUpNow queues one run of the stack's backup and says why when it cannot.
// A recipe that cannot be read is left to the run, which reads it before it
// sends anything and records why it did not.
func (h *backupPages) backUpNow(ctx context.Context, stack *store.Stack, jobs func() stackJobsData) (webhooks.IncomingRequest, int, string) {
	var none webhooks.IncomingRequest
	t, err := h.hooks().BackupTrigger(ctx, webhooks.StackID(stack.ID, stack.CreatedAt))
	if err != nil {
		return none, http.StatusServiceUnavailable, "The backup schedule cannot be read."
	}
	if t == nil {
		return none, http.StatusConflict, "This stack has no backup schedule."
	}
	if jobs().lacks(t.Job) {
		return none, http.StatusConflict, NoJob(t.Job)
	}
	run, err := h.hooks().BackUpNow(ctx, t.ID)
	switch {
	case errors.Is(err, webhooks.ErrBusy):
		return none, http.StatusConflict, "A request for this stack is queued, running or unresolved."
	case errors.Is(err, webhooks.ErrConflict):
		return none, http.StatusConflict, "The backup schedule is off or changed."
	case err != nil:
		return none, http.StatusServiceUnavailable, "The run could not be queued."
	}
	return run, http.StatusAccepted, ""
}

func (h *backupPages) runStackBackup(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.backupChange(w, r)
	if !ok {
		return
	}
	defer release()
	jobs := h.jobsOnce(r, stack)
	if _, code, problem := h.backUpNow(r.Context(), stack, jobs); problem != "" {
		h.renderBackups(w, r, stack, jobs, code, "", problem+" Nothing was started.")
		return
	}
	h.renderBackups(w, r, stack, jobs, http.StatusOK, "Backup queued. Refresh to see its result.", "")
}

// ---------------------------------------------------------------- API

// backupAPI is GET and POST /api/stacks/{host}/{name}/backup: the stack's backup as
// the page shows it, and "Back up now". The owner's session and token may use
// it, as they may run a job.
func (h *backupPages) backupAPI(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.backupAccess(w, r, false)
	if !ok {
		return
	}
	if h.hooks() == nil {
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": backupsOff})
		return
	}
	if r.Method == http.MethodPost {
		run, code, problem := h.backUpNow(r.Context(), stack, h.jobsOnce(r, stack))
		if problem != "" {
			hooksReply(w, code, map[string]string{"error": problem + " Nothing was started."})
			return
		}
		hooksReply(w, code, map[string]string{"request_id": run.ID, "backup_id": run.BackupID})
		return
	}
	b, err := h.readStackBackup(r.Context(), stack)
	if err != nil {
		hooksReply(w, http.StatusServiceUnavailable, map[string]string{"error": "The backup schedule and its records cannot be read."})
		return
	}
	// No restore is ever tested, so none is proven.
	out := map[string]any{"configured": b != nil, "restore_proven": false}
	if b != nil {
		t := b.Schedule
		out["job"], out["at"], out["zone"], out["max_age_hours"], out["enabled"] = t.Job, t.Schedule.At, t.Schedule.Zone, t.MaxAgeHours, t.Enabled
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
