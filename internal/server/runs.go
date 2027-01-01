package server

// runSteps makes each step of a run an ordinary request of its stack. A step
// started by hand is planned and applied as the stack's page does it; a
// scheduled one is queued. A backup is what "Backup" on the stack's Backups tab
// runs, sent as that is.

import (
	"cmp"
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

type runSteps struct{ s *Server }

var _ runs.Steps = runSteps{}

// name is what the run's stack is called now, or was when it was saved.
func (r runSteps) name(m runs.Member) string {
	if st, _, ok := r.member(m); ok {
		return st.Name
	}
	return cmp.Or(m.Name, string(m.Stack))
}

// member finds the stack a run listed, and not a later one of its name.
func (r runSteps) member(m runs.Member) (*store.Stack, string, bool) {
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

func refusedStep(step runs.Step, reason string) runs.Step {
	if reason == webhooks.ReasonApprovalWaiting {
		return step.As(runs.Waiting, reason)
	}
	return step.As(runs.Refused, reason)
}

// refusalWords is what the API and a run say of err, in the stack page's words.
// A refusal over secret files is named in full by its reason, so nothing is
// added to it.
func (s *Server) refusalWords(ctx context.Context, stack store.StackID, err error) string {
	if _, ok := errors.AsType[*secretfiles.Error](err); ok {
		return ""
	}
	return s.web.RefusalWords(ctx, stack, err)
}

func (r runSteps) refusedBy(ctx context.Context, step runs.Step, err error) runs.Step {
	switch {
	case errors.Is(err, hostdeploy.ErrFilesChanged):
		return refusedStep(step, "files_changed")
	case errors.Is(err, hostdeploy.ErrBindingsChanged):
		return refusedStep(step, "bindings_changed")
	case errors.Is(err, hostdeploy.ErrNotFound):
		return refusedStep(step, "review_replaced")
	}
	reason := r.s.deploys.ReasonInFull(ctx, err)
	step.Words = r.s.refusalWords(ctx, step.Ref(), err)
	return refusedStep(step, reason)
}

// backup is the job that backs the stack up by its recipe's schedules, "" for a
// save of its data, or why a run cannot use it.
func (r runSteps) backup(st *store.Stack) (job, why string) {
	job, backed, err := r.s.deploys.RecipeBackup(st)
	switch {
	case err != nil:
		return "", "backup_unreadable"
	case !backed:
		return "", "no_backup"
	}
	return job, ""
}

// stopped passes over the step of an update whose stack is not to be updated,
// as it is right now. A state that cannot be read refuses it.
func (r runSteps) stopped(ctx context.Context, action string, st *store.Stack, step *runs.Step) bool {
	if action != runs.Update {
		return false
	}
	why, crashed := r.s.deploys.UpdateState(ctx, st)
	switch why {
	case "":
		step.Crashed = crashed
		return false
	case deploys.StackNotRead:
		*step = refusedStep(*step, why)
	default:
		*step = step.As(runs.Skipped, why)
	}
	return true
}

// Plan sends nothing and changes nothing the stack runs.
func (r runSteps) Plan(ctx context.Context, who runs.Person, action string, m runs.Member) runs.Step {
	step := runs.Step{Stack: cmp.Or(m.Name, string(m.Stack)), ID: m.Stack, State: runs.Planned}
	st, host, ok := r.member(m)
	if !ok {
		return refusedStep(step, "stack_gone")
	}
	step.Stack, step.Host = st.Name, host
	// Bounded as the stack's own update is: a pull that hangs refuses the step.
	ctx, cancel := context.WithTimeout(ctx, r.s.Config.DeployTimeout)
	defer cancel()
	if action == runs.Backup {
		job, why := r.backup(st)
		if why != "" {
			return refusedStep(step, why)
		}
		step.Job, step.Changes = job, []string{"run job " + job}
		if job == "" {
			step.Changes = []string{"save the stack's data"}
		}
		return step
	}
	if !r.s.deploys.Ready() {
		return refusedStep(step, "host_not_deployable")
	}
	if r.stopped(ctx, action, st, &step) {
		return step
	}
	review, err := r.s.deploys.PlanStep(ctx, st.ID, who.Name, deployAction(action))
	if err != nil {
		return r.refusedBy(ctx, step, err)
	}
	plan, err := hostdeploy.PlanOf(review.Record)
	if err != nil {
		return refusedStep(step, "plan_refused")
	}
	if action == runs.Update && review.Record.PulledFirst() && deploys.NothingToDo(plan) && !review.Unsettled {
		r.s.deploys.Discard(st.ID, review.Record.RequestID)
		return step.As(runs.UpToDate, "")
	}
	step.RequestID = review.Record.RequestID
	for _, c := range plan.GetChanges() {
		if v := c.GetVerb(); v != "none" && v != "keep" {
			step.Changes = append(step.Changes, v+" "+c.GetResource().GetKind()+" "+c.GetResource().GetName())
		}
	}
	for _, j := range plan.GetJobs() {
		step.Changes = append(step.Changes, j.Verb()+" job "+j.GetJob())
	}
	for _, s := range plan.GetSaveSchedules() {
		step.Changes = append(step.Changes, s.Verb()+" save schedule "+s.GetService())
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
		step.Changes = append(step.Changes, line)
	}
	for _, ask := range plan.GetAsks() {
		step.Changes = append(step.Changes, ask.GetService()+" asks first: "+strings.Join(ask.GetJobs(), ", "))
	}
	return step
}

func (r runSteps) Apply(ctx context.Context, who runs.Person, action string, m runs.Member, step runs.Step, sent func(string)) runs.Step {
	st, _, ok := r.member(m)
	if !ok {
		return refusedStep(step, "stack_gone")
	}
	ctx, cancel := context.WithTimeout(ctx, r.s.Config.DeployTimeout)
	defer cancel()
	// Skipped at the review, so there is no plan to send, whatever it is now.
	if step.State == runs.Skipped {
		if why, _ := r.s.deploys.UpdateState(ctx, st); why == "" {
			step.Words = "It was stopped at the plan and has been started since. Plan the run again to update it."
		}
		return step
	}
	planned := step.RequestID
	if r.stopped(ctx, action, st, &step) {
		if planned != "" {
			r.s.deploys.Discard(st.ID, planned)
			step.RequestID, step.Changes = "", nil
		}
		return step
	}
	done := r.audit(who, action, st)
	var out runs.Step
	if action == runs.Backup {
		out = r.backUp(ctx, who, st, step, sent)
	} else {
		out = r.apply(ctx, who, action, st, step)
	}
	done(out.State != runs.Refused && out.State != runs.Waiting)
	return out
}

func (r runSteps) apply(ctx context.Context, who runs.Person, action string, st *store.Stack, step runs.Step) runs.Step {
	out, err := r.s.deploys.ApplyStep(ctx, st.ID, who.Name, deployAction(action), step.RequestID)
	switch {
	case err != nil && !out.Sent:
		return r.refusedBy(ctx, step, err)
	case out.Record == nil:
		return step.As(runs.Unknown, webhooks.ReasonUnconfirmed)
	}
	rec := out.Record
	if !rec.Final() {
		// The connection was lost: ask until there is an answer or Brine stops.
		if rec, err = r.s.deploys.Requests.Await(r.s.workers.ctx, st.ID, rec.RequestID); err != nil {
			return step.As(runs.Running, "")
		}
	}
	return recordStep(step, rec)
}

// deployAction is a run's action as a stack's deploy request names it.
func deployAction(action string) hostdeploy.Action {
	if action == runs.Deploy {
		return hostdeploy.ActionUp
	}
	return hostdeploy.Action(action)
}

// backUpByRecipe runs what the recipe's schedules back the stack up with, named
// by job as RecipeBackup has it, and follows it to its end. A scheduled one asks
// a host that is not ready again, as a stack's schedule does.
func (r runSteps) backUpByRecipe(ctx context.Context, by string, scheduled bool, st *store.Stack, job string, step runs.Step, sent func(string)) runs.Step {
	send := func(ask func() (hostdeploy.AutomateResult, error)) (hostdeploy.AutomateResult, error) {
		if scheduled {
			return askAgain(ctx, hostPause, ask)
		}
		return ask()
	}
	if job != "" {
		id, err := deploys.Started(send(func() (hostdeploy.AutomateResult, error) { return r.s.deploys.DeployedJob(ctx, st.ID, by, job) }))
		// With ErrHostSilent there may be such a run, which the host is asked for.
		if err != nil && !errors.Is(err, deploys.ErrHostSilent) {
			return r.refusedBy(ctx, step, err)
		}
		step.RequestID = id
		sent(id)
		return r.awaitJob(r.s.workers.ctx, step, job)
	}
	out, err := send(func() (hostdeploy.AutomateResult, error) { return r.s.deploys.SaveDataNow(ctx, st.ID, by) })
	switch {
	case errors.Is(err, hostdeploy.ErrNothingRunning) && !out.Sent:
		return step.As(runs.Skipped, webhooks.ReasonNothingRunning)
	case err != nil && !out.Sent:
		return r.refusedBy(ctx, step, err)
	case out.Record == nil:
		return step.As(runs.Unknown, webhooks.ReasonUnconfirmed)
	}
	step.RequestID = out.Record.RequestID
	sent(step.RequestID)
	rec, err := r.s.deploys.Requests.Await(r.s.workers.ctx, st.ID, step.RequestID)
	if err != nil {
		return step.As(runs.Running, "")
	}
	return recordStep(step, rec)
}

// awaitJob asks the host for the step's run of the job until it has ended, less
// often the longer it takes. A host that does not answer is asked again.
func (r runSteps) awaitJob(ctx context.Context, step runs.Step, job string) runs.Step {
	for pause := 200 * time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		if _, err := r.s.Stacks.Get(step.Ref()); err != nil {
			return step.As(runs.Unknown, "stack_gone")
		}
		if now := r.jobStep(ctx, step, job); now.State != runs.Running {
			return now
		}
		select {
		case <-ctx.Done():
			return step.As(runs.Running, "")
		case <-time.After(pause):
		}
	}
}

// jobStep is a step as its host has its run of the job now, and running where
// the host does not say.
func (r runSteps) jobStep(ctx context.Context, step runs.Step, job string) runs.Step {
	run, err := r.s.deploys.JobRun(ctx, step.Ref(), job, step.RequestID)
	switch {
	case errors.Is(err, deploys.ErrNoRun):
		return step.As(runs.Unknown, webhooks.ReasonUnconfirmed)
	case err != nil || !run.State.Ended():
		return step.As(runs.Running, "")
	case run.State == host.JobRunSucceeded:
		return step.As(runs.Succeeded, "")
	case run.State == host.JobRunFailed:
		step.Words = "The job failed. See the stack's Jobs tab."
		return step.As(runs.Failed, string(run.Reason))
	case run.State == host.JobRunStopped:
		step.Words = "The job was stopped. See the stack's Jobs tab."
		return step.As(runs.Failed, "job_stopped")
	}
	return step.As(runs.Unknown, webhooks.ReasonUnconfirmed)
}

// recordStep is a sent step as its deploy record has it.
func recordStep(step runs.Step, rec *hostdeploy.Record) runs.Step {
	result, _, _, _, _ := recordResult(rec)
	if no := rec.NotNowDeclined(); no != nil {
		step.Words = no.Error()
	}
	return requestStep(step, webhooks.IncomingRequest{Status: result.Status, Outcome: result.Outcome, Reason: result.Reason})
}

// requestStep is a step as its request's status, outcome and reason have it.
// Anything but a reported success is not one.
func requestStep(step runs.Step, q webhooks.IncomingRequest) runs.Step {
	switch {
	case q.Status == webhooks.StatusAccepted || q.Status == webhooks.StatusRunning:
		return step.As(runs.Running, "")
	case q.Status == webhooks.StatusCompleted && q.Outcome == webhooks.OutcomeSuccess:
		return step.As(runs.Succeeded, "")
	case q.Status == webhooks.StatusCompleted && q.Outcome == webhooks.OutcomeFailure:
		return step.As(runs.Failed, q.Reason)
	case q.Status == webhooks.StatusRejected && q.Reason == webhooks.ReasonNothingRunning:
		return step.As(runs.Skipped, q.Reason)
	case q.Status == webhooks.StatusRejected || q.Status == webhooks.StatusCancelled:
		return refusedStep(step, q.Reason)
	}
	return step.As(runs.Unknown, q.Reason)
}

func (r runSteps) backUp(ctx context.Context, who runs.Person, st *store.Stack, step runs.Step, sent func(string)) runs.Step {
	job, why := r.backup(st)
	if why != "" {
		return refusedStep(step, why)
	}
	// What backs the stack up is not what was reviewed.
	if job != step.Job {
		return refusedStep(step, webhooks.ReasonTriggerChanged)
	}
	return r.backUpByRecipe(ctx, who.Name, false, st, job, step, sent)
}

// await follows a queued request to its end. It reads Brine's own database
// only, less often the longer it takes.
func (r runSteps) await(ctx context.Context, step runs.Step, id string, sent func(string)) runs.Step {
	step.RequestID = id
	sent(id)
	for pause := 200 * time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		q, err := r.s.webhooks.Request(ctx, id)
		if errors.Is(err, webhooks.ErrNotFound) {
			return step.As(runs.Unknown, webhooks.ReasonUnconfirmed)
		}
		if err == nil {
			if now := requestStep(step, q); now.State != runs.Running {
				return now
			}
		}
		select {
		case <-ctx.Done():
			return step.As(runs.Running, "")
		case <-time.After(pause):
		}
	}
}

func (r runSteps) Schedule(ctx context.Context, run runs.Run, m runs.Member, sent func(string)) runs.Step {
	step := runs.Step{Stack: cmp.Or(m.Name, string(m.Stack)), ID: m.Stack}
	st, host, ok := r.member(m)
	if !ok {
		return refusedStep(step, "stack_gone")
	}
	step.Stack, step.Host = st.Name, host
	if r.stopped(ctx, run.Action, st, &step) {
		return step
	}
	if r.s.webhooks == nil {
		return refusedStep(step, "schedules_off")
	}
	if run.Action == runs.Backup {
		job, why := r.backup(st)
		if why == "" && (&webhookDispatcher{s: r.s}).BackupTargetID(st) != m.TargetID {
			why = HostStackAutomationReason
		}
		if why != "" {
			return refusedStep(step, why)
		}
		sending, cancel := context.WithTimeout(ctx, r.s.Config.DeployTimeout)
		defer cancel()
		return r.backUpByRecipe(sending, deploys.BackupActor, true, st, job, step, sent)
	}
	t := webhooks.Trigger{ID: run.ID, Name: run.Name, StackID: m.Identity, TargetID: m.TargetID, Action: run.Action, Enabled: true, NoEndDate: true, Schedule: run.Schedule}
	q, err := r.s.webhooks.QueueStep(ctx, t)
	switch {
	case errors.Is(err, webhooks.ErrBusy):
		return refusedStep(step, webhooks.ReasonScheduleBusy)
	case err != nil:
		return refusedStep(step, "not_queued")
	}
	return r.await(ctx, step, q.ID, sent)
}

func (r runSteps) Outcome(ctx context.Context, step runs.Step) runs.Step {
	if step.RequestID == "" {
		return step
	}
	if hostdeploy.ValidRequestID(step.RequestID) {
		rec, err := r.s.deploys.Requests.Store.Load(step.Ref(), step.RequestID)
		switch {
		case errors.Is(err, hostdeploy.ErrNotFound):
			return step.As(runs.Unknown, webhooks.ReasonUnconfirmed)
		case err != nil:
		case rec.State == hostdeploy.StateReviewed:
			return step.As(runs.NotRun, "")
		case rec.ActionName() == hostdeploy.ActionJobStart:
			// Its record ends once the job is started.
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			job, _ := rec.Job()
			return r.jobStep(ctx, step, job)
		case rec.Final():
			return recordStep(step, rec)
		}
		return step
	}
	if r.s.webhooks == nil {
		return step
	}
	q, err := r.s.webhooks.Request(ctx, step.RequestID)
	if err != nil {
		return step
	}
	return requestStep(step, q)
}

func (r runSteps) CanSchedule() bool { return r.s.webhooks != nil }

// Missed publishes what a missed schedule of each stack would.
func (r runSteps) Missed(ctx context.Context, run runs.Run, reason string) {
	if r.s.webhooks == nil {
		return
	}
	for _, m := range run.Stacks {
		err := r.s.webhooks.Publish(ctx, webhooks.Event{ID: webhooks.NewOperationID() + ":skipped", SchemaVersion: 1, Type: "schedule.skipped", OccurredAt: time.Now(),
			Stack: webhooks.Resource{ID: m.Identity, Name: r.name(m), Kind: "stack"}, Target: webhooks.Resource{ID: m.TargetID}, Action: run.Action, Reason: reason})
		if err != nil {
			log.Print("A missed run could not be published; its history shows it")
		}
	}
}

// audit records a step sent by hand as the stack's own request would be. A
// scheduled one is recorded as schedules are, in Activity and History.
func (r runSteps) audit(who runs.Person, action string, st *store.Stack) func(sent bool) {
	name := map[string]string{runs.Deploy: "stack.deploy", runs.Update: "stack.deploy", runs.Restart: "stack.restart",
		runs.Stop: "stack.stop", runs.Start: "stack.start", runs.Backup: "stack.backup.run"}[action]
	host := st.Host
	if host == "" {
		host = audit.LocalHost
	}
	e := audit.Entry{Time: time.Now(), Actor: who.Name, Via: who.Via, Below: who.Below, Action: name, Object: st.Name, Stack: st.Name, StackID: st.ID, Host: host, Result: audit.ResultStarted, Op: audit.NewOp()}
	r.s.audit.Record(e)
	return func(sent bool) {
		e.Time, e.Result, e.Status = time.Now(), audit.ResultAccepted, http.StatusOK
		if !sent {
			e.Result, e.Status = audit.ResultInvalid, http.StatusConflict
		}
		r.s.audit.Record(e)
	}
}
