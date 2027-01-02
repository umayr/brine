package web

// What backs a stack up: by the schedules of its last deploy, the saves of its
// services' data and the job that the owner chose as its backup, and the
// routines that run those. The choice is Brine's and is kept on the stack; the
// schedules are the recipe's.

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// backupLine is one thing that backs a stack up: the scheduled save of a
// service's data, the chosen job, or a routine.
type backupLine struct {
	// Name is the service's, the job's or the routine's.
	Name string
	Save bool
	// Routine is set on a routine's line, which has no result of its own. Who may
	// not open the routine gets no RoutineID, and "Routine" for its Name.
	Routine   bool
	RoutineID string
	// Tone and Label are the result of its newest run, and At its time.
	Tone, Label string
	At          hostStamp
	// Next is when it runs next, in words, and NextExact the time itself.
	Next, NextExact string
	Paused          bool
}

func (l *backupLine) next(known deploys.Scheduled, now time.Time) {
	switch {
	case known.Paused != nil:
		l.Paused, l.Next = true, "Paused"
	case known.Next.IsZero():
		l.Next = "Unknown"
	default:
		l.Next, l.NextExact = nextWords(known.Next, now), known.Next.Format("2006-01-02 15:04 MST")
	}
}

// backupChoice is a deployed job that can be chosen as the stack's backup.
type backupChoice struct{ Value, Label string }

// recipeBackup is the recipe's part of the Backups tab.
type recipeBackup struct {
	// Lines are what backs the stack up, paused or not, and Single shows the one
	// there is as rows of its own.
	Lines  []backupLine
	Single bool
	// BackedUp says that one of them is not paused, and ByRoutine that one is a
	// routine.
	BackedUp, ByRoutine bool
	// Runnable says that Backup is offered.
	Runnable bool
	// Following says that a run of one of them waits or runs, so the page reads
	// them again.
	Following bool
	// Jobs are the jobs of the last deploy, and Chosen the stack's backup job,
	// which ChosenName says in words. ChosenState says why it backs nothing up.
	Jobs                            []backupChoice
	Chosen, ChosenName, ChosenState string
	// SchedulesUnread says that what Brine keeps of the schedules cannot be
	// read, where the stack may have some.
	SchedulesUnread bool
	// RoutinesUnread is the same of the routines.
	RoutinesUnread bool
	// NoSchedule says that the last deploy gave neither a job nor a save one.
	NoSchedule bool
	// succeeded is when the chosen job last did, as its host says now.
	succeeded time.Time
}

// readRecipeBackup reads it. The host is asked only where the chosen job has a
// schedule, for its runs.
func (h *backupPages) readRecipeBackup(ctx context.Context, stack *store.Stack) recipeBackup {
	p := h.readScheduledBackup(ctx, stack)
	_, runnable, _ := h.Deploys.RecipeBackup(stack)
	p.Runnable = runnable || len(p.Lines) > 0
	h.addRoutines(ctx, stack, &p)
	p.BackedUp = slices.ContainsFunc(p.Lines, func(l backupLine) bool { return !l.Paused })
	p.Following = slices.ContainsFunc(p.Lines, func(l backupLine) bool { return l.Tone == "info" || l.Tone == "running" })
	return p
}

// backingRoutines are the routines with a schedule that back stack up.
func backingRoutines(all []routines.View, stack *store.Stack) []routines.View {
	identity := webhooks.StackID(stack.ID, stack.CreatedAt)
	return slices.DeleteFunc(slices.Clone(all), func(v routines.View) bool { return !v.BacksUp(stack.ID, identity, stack.BackupJob) })
}

// addRoutines adds a line for each routine that backs the stack up.
func (h *backupPages) addRoutines(ctx context.Context, stack *store.Stack, p *recipeBackup) {
	if h.Routines == nil {
		return
	}
	all, err := h.Routines.List()
	if err != nil {
		p.RoutinesUnread = stack.BackupJob != "" || h.Deploys.MaySaveData(stack)
		return
	}
	now := time.Now()
	for _, v := range backingRoutines(all, stack) {
		// One whose next time cannot be told says so.
		next, _ := v.Schedule.Next(now)
		line := backupLine{Name: "Routine", Routine: true}
		if auth.Opens(ctx, "/routines/"+v.ID) {
			line.Name, line.RoutineID = v.Name, v.ID
		}
		line.next(deploys.Scheduled{Next: next}, now)
		p.Lines, p.ByRoutine = append(p.Lines, line), true
	}
	// The chosen job has no schedule of its own and needs none.
	if p.ByRoutine && p.ChosenState == "Not scheduled" {
		p.ChosenState = ""
	}
}

// readScheduledBackup is what the schedules of the last deploy say of it.
func (h *backupPages) readScheduledBackup(ctx context.Context, stack *store.Stack) recipeBackup {
	p := recipeBackup{Chosen: stack.BackupJob, ChosenName: cmp.Or(stack.BackupJob, "None")}
	if h.Deploys.SchedulesUnread() != nil {
		p.SchedulesUnread = p.Chosen != "" || h.Deploys.HasSaveSchedules(stack)
		if p.Chosen != "" {
			p.ChosenState = "Schedule not readable"
			p.Jobs = []backupChoice{{p.Chosen, p.Chosen}}
		}
		return p
	}
	jobs, saves := h.Deploys.Schedules(stack)
	p.NoSchedule = len(jobs)+len(saves) == 0
	deployed, unread := h.Deploys.DeployedJobNames(stack)
	names := slices.AppendSeq(slices.Clone(deployed), maps.Keys(jobs))
	slices.Sort(names)
	names = slices.Compact(names)
	for _, name := range names {
		choice := backupChoice{name, name}
		if schedule, ok := jobs[name]; ok {
			choice.Label += ": " + recipeSchedule(schedule)
		}
		p.Jobs = append(p.Jobs, choice)
		if name == p.Chosen {
			p.ChosenName = choice.Label
		}
	}
	now := time.Now()
	if len(saves) > 0 {
		records, err := h.Deploys.SeenRecords(ctx, stack.ID)
		if err != nil {
			slog.Warn("the saves of a stack cannot be read", "stack", stack.Name, "err", err)
		}
		for _, service := range slices.Sorted(maps.Keys(saves)) {
			line := backupLine{Name: service, Save: true, Tone: "off", Label: "Not saved yet"}
			switch last, _ := deploys.LastSaves(records, service); {
			case err != nil:
				line.Tone, line.Label = "unknown", "Saves not readable"
			case last != nil:
				line.Tone, line.Label = runMark(saveRun(last))
				if line.Label == "Succeeded" {
					line.Label = "Saved"
				}
				line.At = timeStamp(last.Sent())
			}
			line.next(h.Deploys.SaveScheduleOf(stack, service, saves[service]), now)
			p.Lines = append(p.Lines, line)
		}
	}
	if schedule, ok := jobs[p.Chosen]; ok {
		line := backupLine{Name: p.Chosen}
		h.jobResult(ctx, stack, &line, &p.succeeded)
		line.next(h.Deploys.ScheduleOf(stack, p.Chosen, schedule), now)
		p.Lines = append(p.Lines, line)
	} else if p.Chosen != "" {
		switch {
		case unread != nil:
			p.ChosenState = "Schedule not readable"
		case slices.Contains(deployed, p.Chosen):
			p.ChosenState = "Not scheduled"
		default:
			p.ChosenState = "Job gone"
		}
		if !slices.Contains(names, p.Chosen) {
			p.Jobs = append(p.Jobs, backupChoice{p.Chosen, p.Chosen})
		}
	}
	return p
}

// jobResult fills the line of the chosen job with what its host says of its runs.
func (h *backupPages) jobResult(ctx context.Context, stack *store.Stack, line *backupLine, succeeded *time.Time) {
	line.Tone, line.Label = "unknown", "Runs not readable"
	if h.StackJobs == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, jobsReadTimeout)
	defer cancel()
	jobs, err := h.StackJobs.Jobs(ctx, stack)
	if err != nil {
		slog.Warn("the jobs of a stack cannot be read", "stack", stack.Name, "err", err)
		if errors.Is(err, ErrJobsNoAnswer) {
			line.Label = "Host does not answer"
		}
		return
	}
	at := slices.IndexFunc(jobs, func(j StackJob) bool { return !j.Save && j.Name == line.Name })
	if at < 0 {
		return
	}
	job := jobs[at]
	*succeeded = job.Succeeded
	switch run := cmp.Or(job.Current, job.Last); {
	case run != nil:
		line.Tone, line.Label = runMark(*run)
		line.At = timeStamp(cmp.Or(run.Ended, run.Started, run.Asked))
	case !job.Succeeded.IsZero():
		line.Tone, line.Label, line.At = "ok", "Succeeded", timeStamp(job.Succeeded)
	default:
		line.Tone, line.Label = "off", "No run yet"
	}
}

// chooseBackupJob saves which deployed job is the stack's backup, or none.
func (h *backupPages) chooseBackupJob(w http.ResponseWriter, r *http.Request) {
	stack, r, release, ok := h.ownerChange(w, r)
	if !ok {
		return
	}
	defer release()
	unlock, admitted := h.admitStack(w, r, stack.ID)
	if !admitted {
		return
	}
	defer unlock()
	r.Body = http.MaxBytesReader(w, r.Body, maxHostForm)
	refuse := func(code int, why string) {
		h.renderBackups(w, r, stack, code, "", why+" Nothing was saved.")
	}
	if r.ParseForm() != nil || !r.PostForm.Has("job") {
		refuse(http.StatusBadRequest, "Choose a job or None.")
		return
	}
	job := r.PostForm.Get("job")
	if job != "" {
		if h.Deploys.SchedulesUnread() != nil {
			refuse(http.StatusServiceUnavailable, "The saved schedules cannot be read.")
			return
		}
		if jobs, _ := h.Deploys.Schedules(stack); jobs[job] == (host.JobSchedule{}) {
			switch names, err := h.Deploys.DeployedJobNames(stack); {
			case err != nil:
				refuse(http.StatusServiceUnavailable, findings.BackupReason("deploy_state_unreadable"))
				return
			case !slices.Contains(names, job):
				refuse(http.StatusBadRequest, NoJob(job))
				return
			}
		}
	}
	if err := h.Stacks.SetBackupJob(stack.ID, job); err != nil {
		refuse(http.StatusInternalServerError, "The choice could not be saved.")
		return
	}
	stack.BackupJob = job
	h.renderBackups(w, r, stack, http.StatusOK, "Saved.", "")
}

// backUpByRecipe backs the stack up now by what its recipe has: the chosen job
// where it has one, else a save of the stack's data. It answers what was
// started, or why nothing was.
func (h *backupPages) backUpByRecipe(r *http.Request, stack *store.Stack) (map[string]string, int, string) {
	job, backed, err := h.Deploys.RecipeBackup(stack)
	switch {
	case errors.Is(err, deploys.ErrSchedulesUnread):
		return nil, http.StatusServiceUnavailable, "The saved schedules cannot be read."
	case errors.Is(err, hostdeploy.ErrSaveDeployFailed), errors.Is(err, hostdeploy.ErrSaveRecovered):
		return nil, http.StatusConflict, findings.SaveReason(h.Deploys.Reason(err)) + " Nothing was started."
	case err != nil:
		return nil, http.StatusServiceUnavailable, findings.BackupReason("deploy_state_unreadable")
	case !backed:
		return nil, http.StatusConflict, "This stack has no backup."
	case job != "":
		if h.StackJobs == nil {
			return nil, http.StatusServiceUnavailable, "Jobs are not available."
		}
		ctx, cancel := context.WithTimeout(r.Context(), jobsActTimeout)
		defer cancel()
		if err := h.StackJobs.Run(ctx, stack, job, auth.Identity(r)); err != nil {
			var refusal JobRefusal
			if errors.As(err, &refusal) {
				return nil, http.StatusConflict, string(refusal)
			}
			return nil, http.StatusBadGateway, "Whether it was started is not known."
		}
		return map[string]string{"backup_job": job}, http.StatusAccepted, ""
	}
	out, err := h.Deploys.SaveDataNow(r.Context(), stack.ID, auth.Identity(r))
	switch {
	case err != nil && out.Sent:
		return nil, http.StatusBadGateway, "Whether it was started is not known."
	case err != nil:
		slog.Warn("a save was not started", "stack", stack.Name, "err", err)
		return nil, http.StatusConflict, findings.SaveReason(h.Deploys.Reason(err)) + " Nothing was started."
	}
	return map[string]string{"request_id": out.Record.RequestID}, http.StatusAccepted, ""
}

// recipeRuns is what Brine holds of the runs of what backs a stack up by the
// recipe's schedules. No host is asked.
type recipeRuns struct {
	// Any is set where the stack has such a backup, and Unread where what Brine
	// keeps of it cannot be read.
	Any, Unread bool
	// Last is the newest run that has a result, its Result in the words of the
	// metrics, and Success the newest that succeeded.
	Last    time.Time
	Result  string
	Success time.Time
}

// runResults are the results of a run as the metrics say them.
var runResults = map[host.JobRunState]string{
	host.JobRunWaiting: "waiting", host.JobRunRunning: "running", host.JobRunSucceeded: "succeeded",
	host.JobRunFailed: "failed", host.JobRunStopped: "skipped", host.JobRunUnknown: "unknown",
}

func (h *backupPages) recipeRuns(ctx context.Context, stack *store.Stack) recipeRuns {
	var out recipeRuns
	if h.Deploys.SchedulesUnread() != nil {
		out.Unread = stack.BackupJob != "" || h.Deploys.HasSaveSchedules(stack)
		out.Any = out.Unread
		return out
	}
	jobs, saves := h.Deploys.Schedules(stack)
	_, chosen := jobs[stack.BackupJob]
	services := slices.Collect(maps.Keys(saves))
	if !chosen && len(services) == 0 {
		// What a routine backs up needs no schedule of its own.
		job, saved, err := h.routineRuns(stack)
		if err != nil {
			out.Any, out.Unread = true, true
			return out
		}
		chosen, services = job, saved
	}
	out.Any = chosen || len(services) > 0
	note := func(run *host.JobRunRecord, succeeded time.Time) {
		if run != nil {
			if at := cmp.Or(run.Asked, run.Started); at.After(out.Last) {
				out.Last, out.Result = at, runResults[run.State]
				if run.State == host.JobRunFailed && run.Started.IsZero() {
					out.Result = "did_not_run"
				}
			}
		}
		if succeeded.After(out.Success) {
			out.Success = succeeded
		}
	}
	if len(services) > 0 {
		records, err := h.Deploys.SeenRecords(ctx, stack.ID)
		out.Unread = err != nil
		for _, service := range services {
			last, succeeded := deploys.LastSaves(records, service)
			var at time.Time
			if succeeded != nil {
				at = succeeded.Sent()
			}
			if last != nil {
				run := saveRun(last)
				note(&run, at)
			}
		}
	}
	if chosen {
		if job := h.Deploys.SeenJob(stack, stack.BackupJob); job != nil {
			note(cmp.Or(job.Current, job.Last), job.Succeeded)
		}
	}
	return out
}

// routineRuns are what a routine with a schedule runs to back the stack up, as
// last deployed: the chosen job, or else the services whose data it saves. err
// says that there may be such a routine and it cannot be told.
func (h *backupPages) routineRuns(stack *store.Stack) (job bool, services []string, err error) {
	if h.Routines == nil || stack.BackupJob == "" && !h.Deploys.MaySaveData(stack) {
		return false, nil, nil
	}
	all, err := h.Routines.List()
	if err != nil || len(backingRoutines(all, stack)) == 0 {
		return false, nil, err
	}
	name, runs, err := h.Deploys.RecipeBackup(stack)
	if err != nil || !runs || name != "" {
		return name != "", nil, err
	}
	services, _, err = h.Deploys.Requests.SavedServices(stack.ID, h.deployHost(stack))
	return false, services, err
}
