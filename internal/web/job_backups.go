package web

// Stack → Backups: a save of the stack's data, or one manual job of the stack,
// run daily or weekly as its backup. The schedule and queue are the webhook
// schedules', and the run is the save or the job action's. Brine knows only
// whether it succeeded, and nothing of where or how a job keeps data.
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

// stackBackup is a stack's backup schedule and its newest recorded run.
type stackBackup struct {
	Stack    string
	Schedule webhooks.Trigger
	Last     *webhooks.IncomingRequest
	// Success is the newest run that succeeded, read only when the last one was
	// skipped, which says nothing of how old the last backup is.
	Success *webhooks.IncomingRequest
	// Moved is set when the stack's target is no longer the schedule's.
	Moved bool
}

// backupResult is a run in the page's words. Anything but a reported success is
// not one.
func backupResult(r *webhooks.IncomingRequest) (tone, label, why string) {
	switch {
	case r.Status == "accepted":
		return "run", "Queued", ""
	case r.Status == "running":
		return "run", "Running", ""
	case r.Status == "completed" && r.Outcome == "success":
		tone, label = "ok", "Succeeded"
		if r.Binding.SavesData() {
			label = "Saved"
		}
	case notRunning(r):
		tone, label = "warn", "Skipped"
	case r.Status == "completed" && r.Outcome == "failure":
		tone, label = "err", "Failed"
	case r.Status == "rejected":
		tone, label = "err", "Did not run"
	case r.Status == "cancelled":
		tone, label = "warn", "Skipped"
	default:
		tone, label = "unknown", "Unknown"
	}
	return tone, label, backupReason(r)
}

var backupReasons = map[string]string{
	"schedule_busy":              "An earlier request for this stack has no confirmed outcome.",
	"schedule_missed":            "Brine was not running, or not watching, within an hour of the scheduled time.",
	"queued_too_long":            "It could not start within an hour, so it was not sent.",
	"schedule_queue_full":        "Too many requests were queued.",
	"trigger_changed":            "The schedule changed before it ran.",
	"trigger_revoked":            "The schedule changed before it ran.",
	"trigger_target_changed":     "The stack's target changed. Save the schedule again.",
	"admission_denied":           "The stack or its target did not admit it. Check that the stack can run a job, then save the schedule again.",
	"host_unavailable":           "The host was not connected.",
	"host_busy":                  "The host was busy with other uploads.",
	"host_not_deployable":        "The host does not take deploys. Check its access on the Hosts page.",
	"engine_mismatch":            "The stack file is for another engine than the host's.",
	"engine_changed":             "The host's engine changed since the stack was deployed.",
	"source_unavailable":         "The stack's files could not be read.",
	"project_does_not_evaluate":  "The stack file does not evaluate.",
	"variables_unavailable":      "The stack's variables could not be read.",
	"secrets_unavailable":        "A secret of the stack could not be provided.",
	"registry_logins_unreadable": "The saved registry logins could not be read.",
	"backup_source_not_approved": "Skipped: the stack's files or variables are not those last approved and deployed.",
	// Only a save of the stack's data has these.
	"never_deployed":                 "Deploy the stack first.",
	"last_deploy_unsuccessful":       "Deploy the stack again: the last deploy did not succeed.",
	"recovered_since_deploy":         "Deploy the stack again: it was recovered since the last deploy.",
	"deployed_files_gone":            "Deploy the stack again: the host no longer has its files.",
	"variables_changed_since_deploy": "Deploy the stack: its variables changed.",
	"secrets_changed_since_deploy":   "Deploy the stack: its secrets changed.",
	"no_snapshot_block":              "Add a snapshot block to a service and deploy the stack.",
	"nothing_running":                "Start the stack: no service to save is running.",
	"agent_source_not_planned":       "Skipped: an agent wrote the stack's source, and nobody has applied a plan of it yet. Press Plan on the stack's page.",
	"source_restored":                "Skipped: an earlier version of the stack's files was restored, and nobody has applied a plan of it yet. Press Plan on the stack's page.",
	"repository_moved":               "Skipped: the stack's repository has another address, branch or folder, and nobody has applied a plan of the stack since. Press Plan on the stack's page.",
	"agent_source_unknown":           "Skipped: whether an agent wrote the stack's source could not be read.",
	"deploy_state_unreadable":        "What was last deployed could not be read.",
	"not_deployed_by_brine":          "The stack was not deployed by Brine. Deploy it from its page first.",
	"broker_stack":                   "The stack's containers carry Dill's secret broker or secret-enabled labels.",
	"review_replaced":                "A newer request on this stack took its place.",
	"plan_refused":                   "Dill refused the plan. Run the job from the stack's page to see why.",
	"deploy_refused":                 "It was refused before anything was sent. Run the job from the stack's page to see why.",
	"operation_journal_capacity":     "The operation journal is full.",
	"stack_busy":                     "The stack was busy.",
	"unresolved_request":             "An earlier request on this stack has no confirmed outcome. Inspect it in History.",
	"job_retry_required":             "The job's last attempt has no known exit. Check what it changed, then retry it once with the stack's Run job action.",
	"unknown_job":                    "The stack has no job of this name.",
	"take_over_needs_review":         "The stack was not deployed by Brine. Deploy it from its page first.",
	"execution_failed":               "The job failed. See History.",
	"execution_unconfirmed":          "No final answer was received. It is not sent again.",
	"restart_requires_inspection":    "Brine restarted while it ran. It is not sent again.",
	"operator_inspected":             "Marked as inspected. The outcome stays unknown.",
}

// notRunning is a save that was skipped since none of its services ran.
func notRunning(r *webhooks.IncomingRequest) bool {
	return r.Status == "rejected" && r.Reason == webhooks.ReasonNothingRunning
}

// saveReasons are the reasons of a save of the stack's data that backupReasons
// words for a job, or not at all.
var saveReasons = map[string]string{
	"admission_denied":           "The stack or its target did not admit it. Save the schedule again.",
	"backup_source_not_approved": "Deploy the stack with a second person's approval.",
	"check_failed":               "A check failed on the host. See History.",
	"deploy_refused":             "It was refused before anything was sent. Deploy the stack again.",
	"engine_changed":             "The host's engine changed. Deploy the stack again.",
	"execution_failed":           "Saving failed. See History.",
	"plan_refused":               "Dill refused it. Deploy the stack again.",
	"target_declined":            "The host refused it before changing anything. See History.",
}

func backupReason(r *webhooks.IncomingRequest) string {
	if why, ok := saveReasons[r.Reason]; ok && r.Binding.SavesData() {
		return why
	}
	if why, ok := backupReasons[r.Reason]; ok {
		return why
	}
	if r.Reason == "" {
		return "No reason was recorded."
	}
	return "Reason: " + r.Reason + "."
}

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
		tone, label, _ := backupResult(last)
		if tone != "ok" || here(last) {
			if tone == "ok" { // a save's word is the page's; the series says what a job's does
				label = "Succeeded"
			}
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
	t, last := b.Schedule, b.Last
	switch {
	case b.Moved:
		return attentionWarn, "Backup schedule is for another target", "The stack's target changed. Save the schedule again.", t.UpdatedAt, true
	case !t.Enabled:
		return attentionWarn, "Backup schedule is off", "No backup runs until the schedule is saved again.", t.UpdatedAt, true
	}
	if last != nil && notRunning(last) {
		return skippedConcern(b, now)
	}
	if last == nil {
		if now.Sub(t.CreatedAt) <= t.MaxAge() {
			return
		}
		return attentionWarn, "No backup recorded", "Nothing has run within the limit of " + strconv.Itoa(t.MaxAgeHours) + " hours.", t.CreatedAt, true
	}
	tone, label, detail := backupResult(last)
	switch tone {
	case "err":
		return attentionErr, "Backup " + strings.ToLower(label), detail, last.CreatedAt, true
	case "warn":
		return attentionWarn, "Backup skipped", detail, last.CreatedAt, true
	case "unknown":
		return attentionUnknown, "Backup outcome unknown", detail, last.CreatedAt, true
	case "ok":
		if now.Sub(last.CreatedAt) > t.MaxAge() {
			return overdueBackup(t, last.CreatedAt)
		}
	}
	return
}

func overdueBackup(t webhooks.Trigger, last time.Time) (sev, kind, why string, at time.Time, ok bool) {
	return attentionWarn, "Backup overdue", "The last backup is older than the limit of " + strconv.Itoa(t.MaxAgeHours) + " hours.", last, true
}

// skippedConcern is stackBackupConcern of a save skipped since nothing ran,
// which is no concern of its own: only the age of the last backup is.
func skippedConcern(b stackBackup, now time.Time) (sev, kind, why string, at time.Time, ok bool) {
	t := b.Schedule
	since := t.CreatedAt
	if b.Success != nil {
		since = b.Success.CreatedAt
	}
	switch {
	case now.Sub(since) <= t.MaxAge():
		return
	case b.Success == nil:
		return attentionWarn, "No backup recorded", "Nothing was saved within the limit of " + strconv.Itoa(t.MaxAgeHours) + " hours.", since, true
	}
	return overdueBackup(t, since)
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
	if notRunning(b.Last) {
		return &backupFact{Level: levelOff, Text: "Skipped", At: b.Last.CreatedAt}
	}
	if tone, label, _ := backupResult(b.Last); tone != "ok" {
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
	if last != nil && notRunning(last) {
		if b.Success, err = h.hooks().LastBackupSuccess(ctx, t.ID); err != nil {
			return nil, err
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
	// Off says why backups cannot be shown or set; nothing else is then known.
	Off      string
	Unread   bool // Off because the records could not be read
	Notice   string
	Error    string
	Schedule *webhooks.Trigger
	// The form's values. Of is "data" or "job", and empty while what is backed
	// up has to be chosen, as Job is while a job has to. Day is "" for daily.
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
	if day := p.Schedule.Schedule.Day; day != "" {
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

// OfData says that the page is about the stack's data: that is what is
// scheduled, or what is chosen while nothing is.
func (p backupPanel) OfData() bool {
	if p.Schedule != nil {
		return p.Schedule.SavesData()
	}
	return p.Of == "data"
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
			p.Day, p.Of = t.Schedule.Day, "job"
			if t.SavesData() {
				p.Of = "data"
			}
			why := ""
			if b.Last != nil {
				p.Last = b.Last
				p.Tone, p.Label, why = backupResult(b.Last)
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
		}
		if p.CanOwn() {
			p.Data = h.backupData(r.Context(), stack, p.Schedule != nil && p.Schedule.SavesData(), p.Recipe)
		}
	}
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
	// Where nothing is scheduled the stack's data is chosen, else a job. What a
	// schedule is of is never changed for the owner.
	if p.Of == "" && p.Schedule == nil {
		p.Of = "job"
		if p.Data.Offered {
			p.Of = "data"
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
	old, err := h.hooks().BackupTrigger(r.Context(), stackID)
	if err != nil {
		refuse(http.StatusServiceUnavailable, "The current schedule cannot be read.")
		return
	}
	name := "Backup of " + stack.Name
	t := webhooks.Trigger{Name: name[:min(len(name), 100)], StackID: stackID, TargetID: targets.BackupTargetID(stack), Action: webhooks.ActionBackup, Enabled: true, Job: job, MaxAgeHours: hours,
		Schedule: &webhooks.DailySchedule{At: r.PostFormValue("at"), Zone: strings.TrimSpace(r.PostFormValue("zone")), Day: r.PostFormValue("day")}}
	if old != nil {
		t.ID, t.Version = old.ID, old.Version
	}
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
	if !t.SavesData() && jobs().lacks(t.Job) {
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
