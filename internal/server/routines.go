package server

// routineDoes makes each item of a routine's run an ordinary request of its
// stack. One started by hand is planned and applied as the stack's page does it;
// a scheduled one is queued. A backup is what "Backup" on the stack's Backups tab
// runs, and a job what Run on its Jobs tab runs, sent as those are.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

type routineDoes struct{ s *Server }

var _ routines.Does = routineDoes{}

// member finds the stack a routine named, and not a later one of its name.
func (r routineDoes) member(m routines.Target) (*store.Stack, string, bool) {
	st, err := r.s.Stacks.Get(m.Stack)
	if err != nil || webhookStackID(st) != m.Identity {
		return nil, "", false
	}
	host := ""
	if st.Host != "" {
		host = r.s.web.HostName(st.Host)
	}
	return st, host, true
}

// as is the item in another state, with the fixed word for why.
func as(it routines.Item, state routines.State, reason string) routines.Item {
	it.State, it.Reason = state, reason
	return it
}

func refusedItem(it routines.Item, reason string) routines.Item {
	if reason == webhooks.ReasonApprovalWaiting {
		return as(it, routines.Waiting, reason)
	}
	return as(it, routines.Refused, reason)
}

// refusalWords is what the API and a routine say of err, in the stack page's
// words. A refusal over secret files is named in full by its reason, so nothing
// is added to it.
func (s *Server) refusalWords(ctx context.Context, stack store.StackID, err error) string {
	if _, ok := errors.AsType[*secretfiles.Error](err); ok {
		return ""
	}
	return s.web.RefusalWords(ctx, stack, err)
}

func (r routineDoes) refusedBy(ctx context.Context, it routines.Item, err error) routines.Item {
	switch {
	case errors.Is(err, hostdeploy.ErrFilesChanged):
		return refusedItem(it, "files_changed")
	case errors.Is(err, hostdeploy.ErrBindingsChanged):
		return refusedItem(it, "bindings_changed")
	case errors.Is(err, hostdeploy.ErrNotFound):
		return refusedItem(it, "review_replaced")
	}
	reason := r.s.deploys.ReasonInFull(ctx, err)
	it.Words = r.s.refusalWords(ctx, it.ID, err)
	return refusedItem(it, reason)
}

// backup is the job that backs the stack up by its recipe's schedules, "" for a
// save of its data, or why a routine cannot use it.
func (r routineDoes) backup(st *store.Stack) (job, why string) {
	job, backed, err := r.s.deploys.RecipeBackup(st)
	switch {
	case err != nil:
		return "", "backup_unreadable"
	case !backed:
		return "", "no_backup"
	}
	return job, ""
}

// noJob is why the stack has no job of the name to start, "" when it has one.
func (r routineDoes) noJob(st *store.Stack, job string) string {
	on, ok := r.s.deploys.Host(st)
	if !ok {
		return "host_not_deployable"
	}
	jobs, err := r.s.deploys.Requests.DeployedJobs(st.ID, on)
	switch {
	case err != nil:
		return "jobs_unreadable"
	case !slices.Contains(jobs, job):
		return "no_job"
	}
	return ""
}

// stopped passes over the update of a stack that is not to be updated, as it is
// right now. One that the routine stopped itself is updated all the same. A
// state that cannot be read refuses it.
func (r routineDoes) stopped(ctx context.Context, st *store.Stack, it *routines.Item, before routines.Before) bool {
	if it.Action != routines.Update {
		return false
	}
	why, crashed := r.s.deploys.UpdateState(ctx, st)
	switch {
	case why == "":
		it.Crashed = crashed
		return false
	case why == deploys.StackStopped && before.Stopped:
		return false
	case why == deploys.StackNotRead:
		*it = refusedItem(*it, why)
	default:
		*it = as(*it, routines.Skipped, why)
	}
	return true
}

// Plan sends nothing and changes nothing the stack runs.
func (r routineDoes) Plan(ctx context.Context, who routines.Person, m routines.Target, it routines.Item, before routines.Before) routines.Item {
	it.State = routines.Planned
	st, host, ok := r.member(m)
	if !ok {
		return refusedItem(it, "stack_gone")
	}
	it.Stack, it.Host = st.Name, host
	// Bounded as the stack's own update is: a pull that hangs refuses the item.
	ctx, cancel := context.WithTimeout(ctx, r.s.Config.DeployTimeout)
	defer cancel()
	switch it.Action {
	case routines.Backup:
		job, why := r.backup(st)
		if why != "" {
			return refusedItem(it, why)
		}
		it.Job, it.Changes = job, []string{"run job " + job}
		if job == "" {
			it.Changes = []string{"save the stack's data"}
		}
		return it
	case routines.Job:
		// A deploy ahead of it may be what brings the job.
		if why := r.noJob(st, it.Job); why != "" && !before.Deploys {
			return refusedItem(it, why)
		}
		it.Changes = []string{"run job " + it.Job}
		return it
	}
	if !r.s.deploys.Ready() {
		return refusedItem(it, "host_not_deployable")
	}
	if r.stopped(ctx, st, &it, before) {
		return it
	}
	if before.Reviewed {
		ctx = hostdeploy.Beside(ctx)
	}
	review, err := r.s.deploys.PlanStep(ctx, st.ID, who.Name, deployAction(it.Action))
	if err != nil {
		return r.refusedBy(ctx, it, err)
	}
	plan, err := hostdeploy.PlanOf(review.Record)
	if err != nil {
		return refusedItem(it, "plan_refused")
	}
	// After the routine's own stop an update is sent also with nothing newer: it
	// is what brings the stack up.
	if it.Action == routines.Update && !before.Stopped && review.Record.PulledFirst() && deploys.NothingToDo(plan) && !review.Unsettled {
		r.s.deploys.Discard(st.ID, review.Record.RequestID)
		return as(it, routines.UpToDate, "")
	}
	it.RequestID = review.Record.RequestID
	it.Changes = planChanges(plan)
	return it
}

func (r routineDoes) Discard(it routines.Item) { r.s.deploys.Discard(it.ID, it.RequestID) }

// planChanges is what a plan would do, by resource, without values.
func planChanges(plan *agentapi.DeployPlan) (out []string) {
	for _, c := range plan.GetChanges() {
		if v := c.GetVerb(); v != "none" && v != "keep" {
			out = append(out, v+" "+c.GetResource().GetKind()+" "+c.GetResource().GetName())
		}
	}
	for _, j := range plan.GetJobs() {
		out = append(out, j.Verb()+" job "+j.GetJob())
	}
	for _, s := range plan.GetSaveSchedules() {
		out = append(out, s.Verb()+" save schedule "+s.GetService())
	}
	for _, hook := range plan.GetHooks() {
		kind := "job"
		if hook.GetPhase() == "check" {
			kind = "check"
		}
		line := "run " + kind + " " + hook.GetJob()
		if when := hostdeploy.HookWhen(hook.GetPhase()); when != "" {
			line = when + ": " + hook.GetJob()
		}
		out = append(out, line)
	}
	for _, ask := range plan.GetAsks() {
		out = append(out, ask.GetService()+" asks first: "+strings.Join(ask.GetJobs(), ", "))
	}
	return out
}

// sameWork reports whether two plans of a stack would do the same to the same
// resources, with the same images and jobs. How containers that are there are
// brought up or down is left out, as an earlier step of the routine changes it.
func sameWork(was, now *hostdeploy.Record) bool {
	a, errA := hostdeploy.PlanOf(was)
	b, errB := hostdeploy.PlanOf(now)
	return errA == nil && errB == nil && was.Host == now.Host && was.EngineID == now.EngineID &&
		was.VariablesDigest == now.VariablesDigest && was.BindingsRevision == now.BindingsRevision &&
		slices.Equal(work(a), work(b)) && sameImages(a.GetImages().GetItems(), b.GetImages().GetItems())
}

// ownerStopped is Dill's reason to replace a container that shares the network of
// one that is stopped.
const ownerStopped = "shared with a stopped service"

// work is the sorted list of what a plan does, but for its images.
func work(plan *agentapi.DeployPlan) (out []string) {
	for _, c := range plan.GetChanges() {
		verb, fields := c.GetVerb(), c.GetFields()
		if verb == "recreate" && len(fields) == 1 && fields[0].GetBefore() == ownerStopped {
			verb, fields = "none", nil
		}
		if c.GetResource().GetKind() == "container" && slices.Contains([]string{"none", "start", "stop", "restart"}, verb) {
			verb = ""
		}
		line := []string{"change", c.GetResource().GetKind(), c.GetResource().GetService(), c.GetResource().GetName(), verb}
		for _, f := range fields {
			line = append(line, f.GetName(), f.GetBefore(), f.GetAfter())
		}
		out = append(out, fmt.Sprintf("%q", line))
	}
	for _, j := range plan.GetJobs() {
		out = append(out, fmt.Sprintf("%q", []string{"job", j.GetJob(), j.GetChange()}))
	}
	for _, h := range plan.GetHooks() {
		// Those around a stop and a start go with the containers that are there.
		if hostdeploy.HookWhen(h.GetPhase()) != "" {
			continue
		}
		out = append(out, fmt.Sprintf("%q", []string{"hook", h.GetPhase(), h.GetJob()}))
	}
	for _, s := range plan.GetSnapshots() {
		out = append(out, fmt.Sprintf("%q", []string{"data", s.GetService(), s.GetAction()}))
	}
	for _, s := range plan.GetSaveSchedules() {
		out = append(out, fmt.Sprintf("%q", []string{"schedule", s.GetService(), s.GetChange()}))
	}
	slices.Sort(out)
	return out
}

// sameImages reports whether the images now are those reviewed. One that was not
// there at the review may have been pulled since, for another stack.
func sameImages(was, now []*agentapi.PlannedImage) bool {
	return slices.EqualFunc(was, now, func(a, b *agentapi.PlannedImage) bool {
		return a.GetReference() == b.GetReference() && a.GetPlatform() == b.GetPlatform() && (a.GetId() == "" || a.GetId() == b.GetId()) &&
			slices.Equal(a.GetServices(), b.GetServices()) && slices.Equal(a.GetJobs(), b.GetJobs())
	})
}

func (r routineDoes) Apply(ctx context.Context, who routines.Person, m routines.Target, it routines.Item, before routines.Before, sent func(string) bool) routines.Item {
	st, _, ok := r.member(m)
	if !ok {
		return refusedItem(it, "stack_gone")
	}
	ctx, cancel := context.WithTimeout(ctx, r.s.Config.DeployTimeout)
	defer cancel()
	// Skipped at the review, so there is no plan to send, whatever it is now.
	if it.State == routines.Skipped {
		if why, _ := r.s.deploys.UpdateState(ctx, st); why == "" {
			it.Words = "It was stopped at the plan and has been started since. Plan the routine again to update it."
		}
		return it
	}
	planned := it.RequestID
	if r.stopped(ctx, st, &it, before) {
		if planned != "" {
			r.s.deploys.Discard(st.ID, planned)
			it.RequestID, it.Changes = "", nil
		}
		return it
	}
	done := r.audit(who, it, st)
	var out routines.Item
	switch it.Action {
	case routines.Backup:
		out = r.backUp(ctx, who, st, it, sent)
	case routines.Job:
		out = r.startJob(ctx, who.Name, false, st, it.Job, it, sent)
	default:
		out = r.apply(ctx, who, st, it, before, sent)
	}
	done(out.State != routines.Refused && out.State != routines.Waiting && out.State != routines.NotRun)
	return out
}

func (r routineDoes) apply(ctx context.Context, who routines.Person, st *store.Stack, it routines.Item, before routines.Before, sent func(string) bool) routines.Item {
	action := deployAction(it.Action)
	// An earlier step may have changed the containers, and Dill refuses a plan
	// of other ones: plan again, and send that if it does what was reviewed.
	if before.Touched {
		was, err := r.s.deploys.Requests.Store.Load(st.ID, it.RequestID)
		if err != nil {
			return r.refusedBy(ctx, it, err)
		}
		if err := r.s.deploys.Requests.StillOfStack(ctx, was); err != nil {
			return r.refusedBy(ctx, it, err)
		}
		review, err := r.s.deploys.PlanStep(hostdeploy.Beside(ctx), st.ID, who.Name, action)
		if err != nil {
			r.s.deploys.Discard(st.ID, was.RequestID)
			return r.refusedBy(ctx, it, err)
		}
		now := review.Record
		if !sameWork(was, now) {
			r.s.deploys.Discard(st.ID, now.RequestID)
			r.s.deploys.Discard(st.ID, was.RequestID)
			it.Words = "What it would do is no longer what you reviewed. Plan the routine again."
			return refusedItem(it, "plan_changed")
		}
		// Named before the old review goes, so that the item always names one.
		it.RequestID = now.RequestID
		goOn := sent(now.RequestID)
		r.s.deploys.Discard(st.ID, was.RequestID)
		if !goOn {
			r.s.deploys.Discard(st.ID, now.RequestID)
			it.RequestID = ""
			return as(it, routines.NotRun, "")
		}
	}
	out, err := r.s.deploys.ApplyStep(ctx, st.ID, who.Name, action, it.RequestID)
	switch {
	case err != nil && !out.Sent:
		return r.refusedBy(ctx, it, err)
	case out.Record == nil:
		return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
	}
	rec := out.Record
	if !rec.Final() {
		// The connection was lost: ask until there is an answer or Brine stops.
		if rec, err = r.s.deploys.Requests.Await(r.s.workers.ctx, st.ID, rec.RequestID); err != nil {
			return as(it, routines.Running, "")
		}
	}
	return recordItem(it, rec)
}

// deployAction is a routine's action as a stack's deploy request names it.
func deployAction(action string) hostdeploy.Action {
	if action == routines.Deploy {
		return hostdeploy.ActionUp
	}
	return hostdeploy.Action(action)
}

// send sends what is not planned first. A scheduled request asks a host that is
// not ready again, as a stack's schedule does.
func send(ctx context.Context, scheduled bool, ask func() (hostdeploy.AutomateResult, error)) (hostdeploy.AutomateResult, error) {
	if scheduled {
		return askAgain(ctx, hostPause, ask)
	}
	return ask()
}

// startJob starts the job as last deployed and follows it to its end.
func (r routineDoes) startJob(ctx context.Context, by string, scheduled bool, st *store.Stack, job string, it routines.Item, sent func(string) bool) routines.Item {
	id, err := deploys.Started(send(ctx, scheduled, func() (hostdeploy.AutomateResult, error) { return r.s.deploys.DeployedJob(ctx, st.ID, by, job) }))
	// With ErrHostSilent there may be such a run, which the host is asked for.
	if err != nil && !errors.Is(err, deploys.ErrHostSilent) {
		return r.refusedBy(ctx, it, err)
	}
	it.RequestID = id
	sent(id)
	return r.awaitJob(r.s.workers.ctx, it, job)
}

// backUpByRecipe runs what the recipe's schedules back the stack up with, named
// by job as RecipeBackup has it, and follows it to its end.
func (r routineDoes) backUpByRecipe(ctx context.Context, by string, scheduled bool, st *store.Stack, job string, it routines.Item, sent func(string) bool) routines.Item {
	if job != "" {
		return r.startJob(ctx, by, scheduled, st, job, it, sent)
	}
	out, err := send(ctx, scheduled, func() (hostdeploy.AutomateResult, error) { return r.s.deploys.SaveDataNow(ctx, st.ID, by) })
	switch {
	case errors.Is(err, hostdeploy.ErrNothingRunning) && !out.Sent:
		return as(it, routines.Skipped, webhooks.ReasonNothingRunning)
	case err != nil && !out.Sent:
		return r.refusedBy(ctx, it, err)
	case out.Record == nil:
		return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
	}
	it.RequestID = out.Record.RequestID
	sent(it.RequestID)
	rec, err := r.s.deploys.Requests.Await(r.s.workers.ctx, st.ID, it.RequestID)
	if err != nil {
		return as(it, routines.Running, "")
	}
	return recordItem(it, rec)
}

// awaitJob asks the host for the item's run of the job until it has ended, less
// often the longer it takes. A host that does not answer is asked again.
func (r routineDoes) awaitJob(ctx context.Context, it routines.Item, job string) routines.Item {
	for pause := 200 * time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		if _, err := r.s.Stacks.Get(it.ID); err != nil {
			return as(it, routines.Unknown, "stack_gone")
		}
		if now := r.jobItem(ctx, it, job); now.State != routines.Running {
			return now
		}
		select {
		case <-ctx.Done():
			return as(it, routines.Running, "")
		case <-time.After(pause):
		}
	}
}

// jobItem is an item as its host has its run of the job now, and running where
// the host does not say.
func (r routineDoes) jobItem(ctx context.Context, it routines.Item, job string) routines.Item {
	run, err := r.s.deploys.JobRun(ctx, it.ID, job, it.RequestID)
	switch {
	case errors.Is(err, deploys.ErrNoRun):
		return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
	case err != nil || !run.State.Ended():
		return as(it, routines.Running, "")
	case run.State == host.JobRunSucceeded:
		return as(it, routines.Succeeded, "")
	case run.State == host.JobRunFailed:
		it.Words = "The job failed. See the stack's Jobs tab."
		return as(it, routines.Failed, string(run.Reason))
	case run.State == host.JobRunStopped:
		it.Words = "The job was stopped. See the stack's Jobs tab."
		return as(it, routines.Failed, "job_stopped")
	}
	return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
}

// recordItem is a sent item as its deploy record has it.
func recordItem(it routines.Item, rec *hostdeploy.Record) routines.Item {
	result, _, _, _, _ := recordResult(rec)
	if no := rec.NotNowDeclined(); no != nil {
		it.Words = no.Error()
	}
	return requestItem(it, webhooks.IncomingRequest{Status: result.Status, Outcome: result.Outcome, Reason: result.Reason})
}

// requestItem is an item as its request's status, outcome and reason have it.
// Anything but a reported success is not one.
func requestItem(it routines.Item, q webhooks.IncomingRequest) routines.Item {
	switch {
	case q.Status == webhooks.StatusAccepted || q.Status == webhooks.StatusRunning:
		return as(it, routines.Running, "")
	case q.Status == webhooks.StatusCompleted && q.Outcome == webhooks.OutcomeSuccess:
		return as(it, routines.Succeeded, "")
	case q.Status == webhooks.StatusCompleted && q.Outcome == webhooks.OutcomeFailure:
		return as(it, routines.Failed, q.Reason)
	case q.Status == webhooks.StatusRejected && q.Reason == webhooks.ReasonNothingRunning:
		return as(it, routines.Skipped, q.Reason)
	case q.Status == webhooks.StatusRejected || q.Status == webhooks.StatusCancelled:
		return refusedItem(it, q.Reason)
	}
	return as(it, routines.Unknown, q.Reason)
}

func (r routineDoes) backUp(ctx context.Context, who routines.Person, st *store.Stack, it routines.Item, sent func(string) bool) routines.Item {
	job, why := r.backup(st)
	if why != "" {
		return refusedItem(it, why)
	}
	// What backs the stack up is not what was reviewed.
	if job != it.Job {
		return refusedItem(it, webhooks.ReasonTriggerChanged)
	}
	return r.backUpByRecipe(ctx, who.Name, false, st, job, it, sent)
}

// await follows a queued request to its end. It reads Brine's own database
// only, less often the longer it takes.
func (r routineDoes) await(ctx context.Context, it routines.Item, id string, sent func(string) bool) routines.Item {
	it.RequestID = id
	sent(id)
	for pause := 200 * time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		q, err := r.s.webhooks.Request(ctx, id)
		if errors.Is(err, webhooks.ErrNotFound) {
			return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
		}
		if err == nil {
			if now := requestItem(it, q); now.State != routines.Running {
				return now
			}
		}
		select {
		case <-ctx.Done():
			return as(it, routines.Running, "")
		case <-time.After(pause):
		}
	}
}

func (r routineDoes) Schedule(ctx context.Context, routine routines.Routine, m routines.Target, it routines.Item, before routines.Before, sent func(string) bool) routines.Item {
	st, host, ok := r.member(m)
	if !ok {
		return refusedItem(it, "stack_gone")
	}
	it.Stack, it.Host = st.Name, host
	if r.stopped(ctx, st, &it, before) {
		return it
	}
	if r.s.webhooks == nil {
		return refusedItem(it, "schedules_off")
	}
	// What Brine sends itself, without a queued request: to where the stack was
	// when the routine was saved, and nowhere else.
	if it.Action == routines.Backup || it.Action == routines.Job {
		var why string
		job := it.Job
		if it.Action == routines.Backup {
			job, why = r.backup(st)
		}
		if why == "" && (&webhookDispatcher{s: r.s}).BackupTargetID(st) != m.TargetID {
			why = HostStackAutomationReason
		}
		if why != "" {
			return refusedItem(it, why)
		}
		sending, cancel := context.WithTimeout(ctx, r.s.Config.DeployTimeout)
		defer cancel()
		if it.Action == routines.Job {
			return r.startJob(sending, web.ScheduleActor+routine.Name, true, st, job, it, sent)
		}
		it.Job = job
		return r.backUpByRecipe(sending, deploys.BackupActor, true, st, job, it, sent)
	}
	// There is no plan to say what a stop would stop: note that it runs, so that
	// a later update knows that the routine stopped it.
	if it.Action == routines.Stop {
		if why, _ := r.s.deploys.UpdateState(ctx, st); why == "" {
			it.Changes = []string{"stop the stack"}
		}
	}
	t := webhooks.Trigger{ID: routine.ID, Name: routine.Name, StackID: m.Identity, TargetID: m.TargetID, Action: it.Action,
		Enabled: true, NoEndDate: true, Schedule: routine.Schedule, Stopped: before.Stopped}
	q, err := r.s.webhooks.QueueStep(ctx, t)
	switch {
	case errors.Is(err, webhooks.ErrBusy):
		return refusedItem(it, webhooks.ReasonScheduleBusy)
	case err != nil:
		return refusedItem(it, "not_queued")
	}
	return r.await(ctx, it, q.ID, sent)
}

func (r routineDoes) Outcome(ctx context.Context, it routines.Item) routines.Item {
	if it.RequestID == "" {
		return it
	}
	if hostdeploy.ValidRequestID(it.RequestID) {
		rec, err := r.s.deploys.Requests.Store.Load(it.ID, it.RequestID)
		switch {
		case errors.Is(err, hostdeploy.ErrNotFound):
			return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
		case err != nil:
		case rec.State == hostdeploy.StateReviewed:
			return as(it, routines.NotRun, "")
		case rec.ActionName() == hostdeploy.ActionJobStart:
			// Its record ends once the job is started.
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			job, _ := rec.Job()
			return r.jobItem(ctx, it, job)
		case rec.Final():
			return recordItem(it, rec)
		}
		return it
	}
	if r.s.webhooks == nil {
		return it
	}
	q, err := r.s.webhooks.Request(ctx, it.RequestID)
	if err != nil {
		return it
	}
	return requestItem(it, q)
}

func (r routineDoes) CanSchedule() bool { return r.s.webhooks != nil }

// Missed publishes what a missed schedule of each stack would.
func (r routineDoes) Missed(ctx context.Context, routine routines.Routine, reason string) {
	if r.s.webhooks == nil {
		return
	}
	told := map[string]bool{}
	for _, step := range routine.Steps {
		for _, m := range step.On {
			if key := step.Action + " " + m.Identity; told[key] {
				continue
			} else {
				told[key] = true
			}
			name := cmp.Or(m.Name, string(m.Stack))
			if st, _, ok := r.member(m); ok {
				name = st.Name
			}
			err := r.s.webhooks.Publish(ctx, webhooks.Event{ID: webhooks.NewOperationID() + ":skipped", SchemaVersion: 1, Type: "schedule.skipped", OccurredAt: time.Now(),
				Stack: webhooks.Resource{ID: m.Identity, Name: name, Kind: "stack"}, Target: webhooks.Resource{ID: m.TargetID}, Action: step.Action, Reason: reason})
			if err != nil {
				log.Print("A missed run could not be published; its history shows it")
			}
		}
	}
}

// audit records an item sent by hand as the stack's own request would be. A
// scheduled one is recorded as schedules are, in Activity and History.
func (r routineDoes) audit(who routines.Person, it routines.Item, st *store.Stack) func(sent bool) {
	name := map[string]string{routines.Deploy: "stack.deploy", routines.Update: "stack.deploy", routines.Restart: "stack.restart",
		routines.Stop: "stack.stop", routines.Start: "stack.start", routines.Backup: "stack.backup.run", routines.Job: "stack.job"}[it.Action]
	object := st.Name
	if it.Action == routines.Job {
		object = strings.Join([]string{st.Name, it.Job}, "/")
	}
	host := cmp.Or(st.Host, audit.LocalHost)
	e := audit.Entry{Time: time.Now(), Actor: who.Name, Via: who.Via, Below: who.Below, Action: name, Object: object, Stack: st.Name, StackID: st.ID, Host: host, Result: audit.ResultStarted, Op: audit.NewOp()}
	r.s.audit.Record(e)
	return func(sent bool) {
		e.Time, e.Result, e.Status = time.Now(), audit.ResultAccepted, http.StatusOK
		if !sent {
			e.Result, e.Status = audit.ResultInvalid, http.StatusConflict
		}
		r.s.audit.Record(e)
	}
}
