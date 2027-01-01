package web

// Stack → Jobs: the jobs of a deployed stack, their runs and their schedules.
// The page only shows what StackJobs says and passes on what a person asks.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// StackJobs is what the Jobs tab needs to know and do. An error is an unknown
// answer, never "no jobs" or "not done": ErrJobsNoAnswer says that the host did
// not answer, and a JobRefusal that nothing was done, and why.
type StackJobs interface {
	// Has is whether the last deploy had jobs, from what Brine keeps of it: the
	// host is not asked. It is true where that cannot be told.
	Has(stack *store.Stack) bool
	// Jobs are the jobs of the stack as it was last deployed.
	Jobs(ctx context.Context, stack *store.Stack) ([]StackJob, error)
	// Runs are those of one job, newest first.
	Runs(ctx context.Context, stack *store.Stack, job string) ([]host.JobRunRecord, error)
	// Log is what one run wrote, so far where it has not ended.
	Log(ctx context.Context, stack *store.Stack, job, run string) (JobOutput, error)
	Run(ctx context.Context, stack *store.Stack, job, actor string) error
	Stop(ctx context.Context, stack *store.Stack, job, run, actor string) error
	// Pause keeps the job's schedule from starting it until Resume.
	Pause(ctx context.Context, stack *store.Stack, job, actor string) error
	Resume(ctx context.Context, stack *store.Stack, job string) error
	// PauseSave and ResumeSave are Pause and Resume of the save of a service's
	// data. A service may have a job's name.
	PauseSave(ctx context.Context, stack *store.Stack, service, actor string) error
	ResumeSave(ctx context.Context, stack *store.Stack, service string) error
}

// StackJob is a job with what Brine itself keeps of it, or the scheduled save of
// a service's data, whose Name is the service's.
type StackJob struct {
	host.JobStatus
	// Save marks a save. Its Current and Last say how its newest save goes or
	// went, and SaveUnread that Brine's records of it cannot be read.
	Save, SaveUnread bool
	// Schedule is the schedule in words, and empty for a job that is run by hand.
	Schedule string
	// Next is when the schedule runs it next, in the schedule's time zone, and
	// zero where that is not known.
	Next time.Time
	// Off says why the schedule does not run.
	Off string
	// InRecipe is a schedule of the recipe, which can be paused, and Zone the
	// time zone that counts for it.
	InRecipe bool
	Zone     string
	// Paused is who paused the schedule and when, or nil.
	Paused *deploys.Pause
	// Due is the last time of the schedule that did not start, in its time zone,
	// or zero, and DueWhy the reason's code.
	Due    time.Time
	DueWhy string
	// Unstoppable says that the current run cannot be stopped from here.
	Unstoppable bool
}

// JobOutput is what a run wrote, or why it cannot be shown.
type JobOutput struct {
	Text  string
	State host.JobLogState
	// Why says more of one that is unavailable.
	Why string
}

// ErrJobsNotKnown is a host that keeps no deploy to tell the jobs by.
var ErrJobsNotKnown = errors.New("the host keeps no deploy of the stack")

// ErrJobsNoAnswer is a host that did not answer.
var ErrJobsNoAnswer = errors.New("the host did not answer")

// ErrJobRetry refuses a job whose last attempt has no known exit: it is run
// again only from a reviewed plan.
var ErrJobRetry = JobRefusal("The last attempt has no known exit, so it may already have run. Check what it changed, then plan a retry.")

// JobRefusal is a whole sentence, fit to be shown, on why nothing was done.
type JobRefusal string

func (r JobRefusal) Error() string { return string(r) }

const (
	jobsReadTimeout = 15 * time.Second
	jobsActTimeout  = 25 * time.Second
)

type jobPages struct{ *Handler }

func (h *jobPages) routes(r router) {
	const tab = "/web/stacks/{host}/{name}/job-tab"
	r.short.Get(tab, h.list)
	r.short.Get(tab+"/{job}/runs/{run}/log", h.log)
	r.Post(tab+"/{job}/run", h.act(h.runNow))
	r.Post(tab+"/{job}/stop", h.act(h.stop))
	r.Post(tab+"/{job}/pause", h.act(h.pause))
	r.Post(tab+"/{job}/resume", h.act(h.resume))
	const saves = "/web/stacks/{host}/{name}/save-tab/{service}"
	r.Post(saves+"/pause", h.act(h.pause))
	r.Post(saves+"/resume", h.act(h.resume))
}

// hasTab is whether a stack's page has the Jobs tab: it has jobs, or whether it
// has is not known. The host is not asked.
func (h *jobPages) hasTab(stack *store.Stack) bool {
	return h.StackJobs != nil && h.StackJobs.Has(stack)
}

// ---------------------------------------------------------------- views

type jobTabData struct {
	// Problem says that the jobs are not known, and Why adds to it.
	Problem, Why string
	// Refusal is said here where the job's row cannot be drawn.
	Refusal string
	Jobs    []jobRow
}

type jobRow struct {
	may
	// Save is a row of the save of a service's data, and Saved when it was last
	// saved.
	Save        bool
	Saved       hostStamp
	Ref, Name   string
	Mark, Label string
	Schedule    string
	// Note says what is wrong or waited for. LastSuccess follows it as a time.
	Note            string
	LastSuccess     hostStamp
	Next, NextExact string
	// Pausable is a schedule that can be paused, or resumed where PausedBy says
	// who paused it.
	Pausable bool
	PausedBy string
	PausedAt hostStamp
	Zone     string
	// NotStarted says why a job that a deploy stopped was not started again.
	NotStarted string
	// Current is the run that waits or runs.
	Current string
	// Stopping is a current run that was asked to end and has not yet.
	Stopping bool
	// Unstoppable is a current run that is not offered to be stopped.
	Unstoppable bool
	// Removed says that the last deploy no longer has the job, so that it is not
	// run again.
	Removed bool
	Refusal string
	// Retry offers the form that leads to a retry, beside the refusal.
	Retry bool
	Usual string
	// OnDeploy is what a deploy does with a run.
	OnDeploy string
	// LeftOut is a time of the schedule that was left out on purpose, and why.
	LeftOut string
	Runs    []jobRunRow
	// RunsUnread says that the runs are not known.
	RunsUnread bool
}

type jobRunRow struct {
	ID, Mark, Word string
	// By is who or what started or ended it; Deploy is the time of the deploy
	// that By names.
	By     string
	Deploy hostStamp
	// Said is how long it took, or why it did not start.
	Said  string
	At    hostStamp
	Facts []jobFact
	// Log is kept, cut, unavailable, none or live, and empty for a run that
	// waits.
	Log string
}

// jobFact is one fact of a run. Clock is a time of day shown before Value.
type jobFact struct {
	Name, Value string
	Clock       hostStamp
}

// row is a job's row, with what its runs say.
func (h *jobPages) row(ctx context.Context, r *http.Request, stack *store.Stack, job StackJob, now time.Time) jobRow {
	var runs []host.JobRunRecord
	unread := job.SaveUnread
	if !job.Save {
		var err error
		if runs, err = h.StackJobs.Runs(ctx, stack, job.Name); err != nil {
			slog.Warn("the runs of a job cannot be read", "stack", stack.Name, "job", job.Name, "err", err)
		}
		unread = err != nil
	}
	row := newJobRow(job, runs, unread, now)
	row.Ref, row.may = h.at(stack), mayOf(r)
	if h.Deploys != nil && !job.Save {
		if why, not := h.Deploys.NotStartedAgain(stack.ID)[job.Name]; not {
			row.notStarted(why)
		}
	}
	return row
}

// notStarted notes on the row of a job that does not run that a deploy stopped
// it and it was not started again.
func (row *jobRow) notStarted(why string) {
	if row.Current == "" {
		row.Note, row.LastSuccess, row.NotStarted = "not started again", hostStamp{}, waitReason(why)
	}
}

func newJobRow(job StackJob, runs []host.JobRunRecord, unread bool, now time.Time) jobRow {
	row := jobRow{Name: job.Name, Schedule: job.Schedule, Removed: job.Removed, RunsUnread: unread,
		Usual: cmp.Or(jobLength(job.Usual), "not known"), OnDeploy: onDeployWords(job.OnDeploy)}
	row.Mark, row.Label = "off", "No runs"
	current, last := job.Current, job.Last
	switch {
	case current != nil:
		row.Current, row.Stopping, row.Unstoppable = current.ID, stopping(*current), job.Unstoppable
		row.Mark, row.Label = runMark(*current)
		if current.State == host.JobRunWaiting {
			row.Note = "waits for " + waitsFor(current.WaitsFor)
		}
	case last != nil && (last.State == host.JobRunFailed || last.State == host.JobRunUnknown):
		row.Mark, row.Label = runMark(*last)
		row.Note = wrongWords(*last)
		row.LastSuccess = timeStamp(job.Succeeded)
	case last != nil:
		row.Mark, row.Label = runMark(*last)
	case !job.Succeeded.IsZero():
		row.Mark, row.Label = "ok", "Succeeded"
	case unread:
		row.Mark, row.Label = "unknown", "Runs not readable"
	}
	what := "runs"
	if job.Save {
		row.Save, row.Saved, what = true, timeStamp(job.Succeeded), "saves"
		switch row.Label {
		case "No runs":
			row.Label = "Not saved yet"
		case "Runs not readable":
			row.Label = "Saves not readable"
		}
	}
	row.ofSchedule(job, now)
	// What the line says may then not be of the newest run.
	if unread && row.Note == "" {
		row.Note, row.LastSuccess = what+" not readable", hostStamp{}
	}
	switch {
	case row.Stopping:
		row.Next = "stopping"
	case current != nil && current.State == host.JobRunWaiting:
		row.Next = "waiting"
	case current != nil:
		row.Next = strings.TrimSpace("running " + jobSince(current.Started, now))
	case job.Removed:
		row.Next = "removed"
	case job.Paused != nil:
		row.Next = "paused"
	case job.Off != "":
		row.Next = job.Off
	case job.Schedule == "":
		row.Next = "by hand"
	case job.Next.IsZero():
		row.Next = "next unknown"
	default:
		row.Next, row.NextExact = nextWords(job.Next, now), job.Next.Format("2006-01-02 15:04 MST")
	}
	byID := map[string]host.JobRunRecord{}
	for _, run := range runs {
		byID[run.ID] = run
	}
	for _, run := range runs {
		row.Runs = append(row.Runs, newJobRunRow(run, byID, now))
	}
	return row
}

// ofSchedule notes on the row what is known of the recipe's schedule. What a run
// that waits or runs, or one asked for after the missed time, says goes before
// it.
func (row *jobRow) ofSchedule(job StackJob, now time.Time) {
	if !job.InRecipe {
		return
	}
	row.Pausable, row.Zone = !job.Removed, job.Zone
	quiet := job.Current == nil && (row.Mark == "ok" || row.Mark == "off")
	if job.Paused != nil {
		row.PausedBy, row.PausedAt = cmp.Or(job.Paused.By, "someone"), timeStamp(job.Paused.At)
		if quiet {
			row.Mark, row.Label = "off", "Paused"
		}
		return
	}
	if job.Due.IsZero() || job.DueWhy == "" {
		return
	}
	switch at := findings.PastTime(job.Due, now); {
	case job.DueWhy == "job_running":
		row.LeftOut = at + ", still ran"
	case job.DueWhy == "held_for_deploy" && job.Save:
		row.LeftOut = at + ", the stack was held for a deploy"
	case job.DueWhy == "held_for_deploy":
		row.LeftOut = at + ", a deploy waited"
	case job.DueWhy == "nothing_running":
		row.LeftOut = at + ", nothing was running"
	case job.DueWhy == webhooks.ReasonMaintenance:
		row.LeftOut = at + ", stopped for maintenance"
	case job.Current != nil, job.Last != nil && job.Last.Asked.After(job.Due):
	default:
		row.Mark, row.Label = "unknown", "Missed"
		row.Note, row.LastSuccess = "missed "+at+", "+waitReason(job.DueWhy), hostStamp{}
	}
}

func newJobRunRow(run host.JobRunRecord, byID map[string]host.JobRunRecord, now time.Time) jobRunRow {
	out := jobRunRow{ID: run.ID, By: startedBy(run)}
	out.Mark, out.Word = runMark(run)
	neverStarted := run.State == host.JobRunFailed && run.Started.IsZero()
	switch {
	case run.State == host.JobRunStopped && run.StoppedByDeploy != "":
		// The record names the deploy's request and not its time: that the run
		// ended then is what says when.
		out.By, out.Deploy = "by the deploy", timeStamp(cmp.Or(run.Ended, run.Asked))
		if !run.Ended.IsZero() {
			out.By = "by the deploy of"
		} else {
			out.Deploy = hostStamp{}
		}
	case run.State == host.JobRunStopped:
		out.By = "by " + cmp.Or(run.StoppedBy, "someone")
	case run.State == host.JobRunRunning:
		if so := jobSince(run.Started, now); so != "" {
			out.Said = so + " so far"
		}
	case run.State == host.JobRunWaiting:
		out.Said = "waits for " + waitsFor(run.WaitsFor)
	case neverStarted:
		out.Said = findings.ReasonWords(run.Reason)
	default:
		out.Said = jobLength(run.Length())
	}
	if run.State.Ended() {
		out.At = timeStamp(cmp.Or(run.Ended, run.Asked))
	}
	add := func(name, value string) {
		if value != "" {
			out.Facts = append(out.Facts, jobFact{Name: name, Value: value})
		}
	}
	if run.ExitCode != nil {
		add("Exit code", strconv.Itoa(*run.ExitCode))
	}
	if run.Attempts > 1 || run.Attempt > 1 {
		add("Attempt", fmt.Sprintf("%d of %d", run.Attempt, max(run.Attempts, run.Attempt)))
	}
	if run.Replacement != "" {
		fact := jobFact{Name: "Started again", Value: "after the deploy"}
		if next, ok := byID[run.Replacement]; ok && !next.Started.IsZero() {
			fact.Clock = timeStamp(next.Started)
		}
		out.Facts = append(out.Facts, fact)
	}
	if neverStarted && run.About != nil {
		add(aboutWord(run.About.Kind), cmp.Or(run.About.Name, run.About.Service))
	}
	if run.State == host.JobRunFailed || run.State == host.JobRunUnknown {
		why := run.Detail
		// The line above a run that did not start says the reason already, and
		// an exit code says it of one that exited.
		if why == "" && !neverStarted && run.Reason != host.ReasonExited {
			why = findings.ReasonWords(run.Reason)
		}
		// The line above gives the exit code already.
		if run.ExitCode == nil || why != "exit code "+strconv.Itoa(*run.ExitCode) {
			add("Reason", why)
		}
	}
	switch {
	case run.State == host.JobRunWaiting:
	case run.State == host.JobRunRunning:
		out.Log = "live"
	case run.Log == host.JobLogKept, run.Log == host.JobLogCut, run.Log == host.JobLogUnavailable:
		out.Log = string(run.Log)
	default:
		out.Log = "none"
	}
	return out
}

// stopping is whether a run that has not ended was asked to.
func stopping(run host.JobRunRecord) bool {
	return !run.State.Ended() && (run.StoppedBy != "" || run.StoppedByDeploy != "")
}

func runMark(run host.JobRunRecord) (mark, word string) {
	switch run.State {
	case host.JobRunWaiting:
		return "info", "Waiting" // for another job; it starts by itself
	case host.JobRunRunning:
		if stopping(run) {
			return "running", "Stopping"
		}
		return "running", "Running"
	case host.JobRunSucceeded:
		return "ok", "Succeeded"
	case host.JobRunFailed:
		if run.Started.IsZero() {
			return "wrong", "Did not start"
		}
		return "wrong", "Failed"
	case host.JobRunStopped:
		return "off", "Stopped"
	}
	return "unknown", "Unknown"
}

func startedBy(run host.JobRunRecord) string {
	switch run.Cause {
	case host.JobRunBySchedule:
		return "schedule"
	case host.JobRunAfterJob:
		return "after another job"
	case host.JobRunAfterDeploy:
		return "after a deploy"
	}
	return cmp.Or(run.Actor, "by hand")
}

func waitsFor(what *host.Resource) string {
	switch {
	case what == nil:
		return "something not reported"
	case what.Kind == host.JobRun:
		return "job " + what.Name
	case what.Kind == host.Container || what.Service != "":
		return "service " + cmp.Or(what.Service, what.Name)
	}
	return "another request"
}

func aboutWord(kind host.ResourceKind) string {
	switch kind {
	case host.Image:
		return "Image"
	case host.Volume:
		return "Volume"
	case host.Network:
		return "Network"
	case host.Folder, host.Bind:
		return "Folder"
	case host.File:
		return "File"
	case host.JobRun:
		return "Job"
	case host.Container:
		return "Service"
	}
	return "About"
}

// wrongWords is the row's note of a last run that failed or is unknown.
func wrongWords(run host.JobRunRecord) string {
	switch {
	case run.State == host.JobRunUnknown:
		return "outcome unknown"
	case run.ExitCode != nil && *run.ExitCode != 0 && (run.Reason == host.ReasonExited || run.Reason == ""):
		return "exited with " + strconv.Itoa(*run.ExitCode)
	}
	return cmp.Or(findings.ReasonWords(run.Reason), "failed")
}

func onDeployWords(on host.JobOnDeploy) string {
	switch on {
	case host.JobAsk:
		return "asks"
	case host.JobRestart:
		return "restarts it"
	case host.JobWait:
		return "waits"
	}
	return "not known"
}

// jobLength is a length of time in the words of a run, and empty for none.
func jobLength(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Minute:
		return fmt.Sprintf("%d s", max(1, int(d.Round(time.Second)/time.Second)))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	return fmt.Sprintf("%d h %02d min", int(d/time.Hour), int(d%time.Hour/time.Minute))
}

// jobSince is the length of what began at a time, and empty where that is not
// known.
func jobSince(at, now time.Time) string {
	if at.IsZero() {
		return ""
	}
	return jobLength(max(now.Sub(at), time.Second))
}

// nextWords is a time to come, by the days of its own time zone.
func nextWords(at, now time.Time) string {
	clock := at.Format("15:04")
	switch days := findings.DaysTo(at, now); {
	case !at.After(now):
		return "due"
	case days == 0:
		return "today " + clock
	case days == 1:
		return "tomorrow " + clock
	case days < 7:
		return strings.ToLower(at.Weekday().String()) + " " + clock
	}
	return at.Format("2 Jan ") + clock
}

// ---------------------------------------------------------------- handlers

// access admits a signed-in account, whose role the route already checked, and
// for a change only its browser session.
func (h *jobPages) access(w http.ResponseWriter, r *http.Request, write bool) (*store.Stack, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if !auth.Authenticated(r) {
		http.Error(w, "Authentication is required", http.StatusUnauthorized)
		return nil, false
	}
	if !auth.IsAccount(r) || (write && !auth.CookieAuthenticated(r)) {
		http.Error(w, "This takes a signed-in browser session", http.StatusForbidden)
		return nil, false
	}
	if h.StackJobs == nil {
		http.Error(w, "Jobs are not available", http.StatusNotFound)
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

func jobsUnread(err error) jobTabData {
	switch {
	case errors.Is(err, ErrJobsNoAnswer):
		return jobTabData{Problem: "Host does not answer", Why: "What its jobs are doing is not known."}
	case errors.Is(err, ErrJobsNotKnown):
		return jobTabData{Problem: "Jobs not known", Why: "The host keeps no deploy of this stack."}
	}
	return jobTabData{Problem: "Jobs not readable", Why: "The stack may have jobs that are not shown."}
}

func (h *jobPages) list(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.access(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), jobsReadTimeout)
	defer cancel()
	h.render(w, "job-tab", h.tab(ctx, r, stack))
}

// tab is the list of a stack's jobs as it is now.
func (h *jobPages) tab(ctx context.Context, r *http.Request, stack *store.Stack) jobTabData {
	jobs, err := h.StackJobs.Jobs(ctx, stack)
	if err != nil {
		slog.Warn("the jobs of a stack cannot be read", "stack", stack.Name, "err", err)
		return jobsUnread(err)
	}
	data, now := jobTabData{}, time.Now()
	for _, job := range jobs {
		data.Jobs = append(data.Jobs, h.row(ctx, r, stack, job, now))
	}
	return data
}

// find is the job of the stack that the address names. One it does not have is
// not found, so that nothing is asked of another stack's.
func (h *jobPages) find(ctx context.Context, r *http.Request, stack *store.Stack) (StackJob, error) {
	jobs, err := h.StackJobs.Jobs(ctx, stack)
	if err != nil {
		return StackJob{}, err
	}
	name, save := chi.URLParam(r, "job"), false
	if service := chi.URLParam(r, "service"); service != "" {
		name, save = service, true
	}
	at := slices.IndexFunc(jobs, func(j StackJob) bool { return j.Name == name && j.Save == save })
	if at < 0 {
		return StackJob{}, errNoSuchJob
	}
	return jobs[at], nil
}

var errNoSuchJob = errors.New("the stack has no such job")

type jobLogData struct {
	Path, Text, Problem string
	// Gone says why there is no log to show.
	Gone string
	// Cut says so of a run that has not ended; of one that has, its row does.
	Cut bool
}

func (h *jobPages) log(w http.ResponseWriter, r *http.Request) {
	stack, ok := h.access(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), jobsReadTimeout)
	defer cancel()
	data := jobLogData{Path: r.URL.EscapedPath()}
	fail := func(err error) {
		slog.Warn("the log of a job cannot be read", "stack", stack.Name, "job", chi.URLParam(r, "job"), "err", err)
		data.Problem = "Log not readable"
		if errors.Is(err, ErrJobsNoAnswer) {
			data.Problem = "Host does not answer"
		}
		h.render(w, "job-log", data)
	}
	job, err := h.find(ctx, r, stack)
	if errors.Is(err, errNoSuchJob) {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	} else if err != nil {
		fail(err)
		return
	}
	runs, err := h.StackJobs.Runs(ctx, stack, job.Name)
	run := chi.URLParam(r, "run")
	at := slices.IndexFunc(runs, func(x host.JobRunRecord) bool { return x.ID == run })
	if at < 0 {
		// The run may be among those that could not be read.
		if err != nil {
			fail(err)
			return
		}
		http.Error(w, "Run not found", http.StatusNotFound)
		return
	}
	out, err := h.StackJobs.Log(ctx, stack, job.Name, run)
	if err != nil {
		fail(err)
		return
	}
	switch out.State {
	case host.JobLogUnavailable:
		data.Gone = "Log unavailable"
		if out.Why != "" {
			data.Gone += ": " + out.Why
		}
	case host.JobLogNone:
		data.Gone = "No log kept"
	default:
		data.Text, data.Cut = out.Text, out.State == host.JobLogCut && runs[at].State == host.JobRunRunning
	}
	h.render(w, "job-log", data)
}

// jobAct asks for one thing of a job.
type jobAct func(ctx context.Context, r *http.Request, stack *store.Stack, job StackJob) error

func (h *jobPages) runNow(ctx context.Context, r *http.Request, stack *store.Stack, job StackJob) error {
	return h.StackJobs.Run(ctx, stack, job.Name, auth.Identity(r))
}

// stop ends the run the page showed, and no run that began since.
func (h *jobPages) stop(ctx context.Context, r *http.Request, stack *store.Stack, job StackJob) error {
	run := r.PostFormValue("run")
	if job.Current == nil || job.Current.ID != run {
		return JobRefusal("That run has already ended.")
	}
	return h.StackJobs.Stop(ctx, stack, job.Name, run, auth.Identity(r))
}

func (h *jobPages) pause(ctx context.Context, r *http.Request, stack *store.Stack, job StackJob) error {
	if job.Save {
		return h.StackJobs.PauseSave(ctx, stack, job.Name, auth.Identity(r))
	}
	return h.StackJobs.Pause(ctx, stack, job.Name, auth.Identity(r))
}

func (h *jobPages) resume(ctx context.Context, _ *http.Request, stack *store.Stack, job StackJob) error {
	if job.Save {
		return h.StackJobs.ResumeSave(ctx, stack, job.Name)
	}
	return h.StackJobs.Resume(ctx, stack, job.Name)
}

// act does one thing to a job and answers with its row as it is then, with a
// sentence where it was not done or that is not known.
func (h *jobPages) act(do jobAct) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stack, ok := h.access(w, r, true)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), jobsActTimeout)
		defer cancel()
		job, err := h.find(ctx, r, stack)
		if errors.Is(err, errNoSuchJob) {
			http.Error(w, "Job not found", http.StatusNotFound)
			return
		}
		said, retry := "", false
		if err != nil {
			said = "Nothing was done: the job could not be read."
			if chi.URLParam(r, "service") != "" {
				said = "Nothing was done: the save could not be read."
			}
		} else {
			if err = do(ctx, r, stack, job); err != nil {
				var refusal JobRefusal
				retry = errors.Is(err, ErrJobRetry)
				switch {
				case errors.As(err, &refusal):
					said = string(refusal)
				case errors.Is(err, ErrJobsNoAnswer):
					said = "The host did not answer, so whether it was done is not known."
				default:
					said = "Whether it was done is not known."
				}
			}
		}
		if err != nil {
			slog.Warn("a job or save was not changed as asked", "stack", stack.Name, "job", chi.URLParam(r, "job"), "service", chi.URLParam(r, "service"), "err", err)
			audit.Failed(w)
		}
		// The row is read again, also where the request ran out of time.
		read, done := context.WithTimeout(context.WithoutCancel(r.Context()), jobsReadTimeout)
		defer done()
		job, err = h.find(read, r, stack)
		if err != nil {
			// The whole list then, which says what is not known, or no longer
			// has the job.
			data := h.tab(read, r, stack)
			data.Refusal = said
			w.Header().Set("HX-Retarget", "[data-job-tab]")
			w.Header().Set("HX-Reswap", "innerHTML")
			h.render(w, "job-tab", data)
			return
		}
		row := h.row(read, r, stack, job, time.Now())
		row.Refusal, row.Retry = said, retry
		h.render(w, "job-row", row)
	}
}
