package server

// runSteps makes each step of a run an ordinary request of its stack. A step
// started by hand is planned and applied as the stack's page does it; a
// scheduled one is queued as the stack's own schedule would be. A backup is
// "Back up now".

import (
	"context"
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/runs"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

type runSteps struct{ s *Server }

var _ runs.Steps = runSteps{}

// enableRuns opens the saved runs. It is startup-only, after hosts and Brine's
// own agent are set up.
func (s *Server) enableRuns() {
	if s.web == nil || s.store == nil || s.cfg.DataDir == "" {
		return
	}
	s.runLife, s.endRunLife = context.WithCancel(context.Background())
	s.runs = runs.Open(filepath.Join(s.cfg.DataDir, "runs.json"), runSteps{s})
	s.web.EnableRuns(s.runs)
}

// startRuns runs the scheduled runs until ctx ends. A stopping Brine waits for
// the step in flight to be written down.
func (s *Server) startRuns(ctx context.Context) {
	if s.runs == nil {
		return
	}
	done := make(chan struct{})
	s.stopping = append(s.stopping, stoppingWorker{"a run", done})
	go func() {
		defer close(done)
		s.runs.Schedule(ctx)
		s.endRunLife()
		s.runs.Wait()
	}()
}

// member finds the stack a run listed, and not a later one of its name.
func (r runSteps) member(m runs.Member) (*store.Stack, string, bool) {
	st, err := r.s.store.Get(m.Stack)
	if err != nil || webhookStackID(st) != m.StackID {
		return nil, "", false
	}
	host := ""
	if st.Host != "" {
		host = r.s.web.HostName(st.Host)
	}
	return st, host, true
}

func refusedStep(step runs.Step, reason, words string) runs.Step {
	step.State, step.Reason, step.Words = runs.Refused, reason, words
	if reason == "waiting_for_approval" {
		step.State = runs.Waiting
	}
	return step
}

func (r runSteps) refusedBy(step runs.Step, err error) runs.Step {
	switch {
	case errors.Is(err, hostdeploy.ErrFilesChanged):
		return refusedStep(step, "files_changed", "")
	case errors.Is(err, hostdeploy.ErrBindingsChanged):
		return refusedStep(step, "bindings_changed", "")
	case errors.Is(err, hostdeploy.ErrNotFound):
		return refusedStep(step, "review_replaced", "")
	}
	reason := apiRefusalReason(r.s.deploys, err)
	return refusedStep(step, reason, apiRefusalWords(r.s.web, step.Stack, err))
}

// backup is the stack's backup schedule, or why a run cannot use it.
func (r runSteps) backup(ctx context.Context, st *store.Stack) (*webhooks.Trigger, string) {
	if r.s.webhooks == nil {
		return nil, "schedules_off"
	}
	// The job would be refused when it is sent; the plan says so already.
	if held, _ := hostdeploy.HeldReason(r.s.deploys.Requests.AgentSourceHeld(st.Name)); held != "" {
		return nil, held
	}
	t, err := r.s.webhooks.BackupTrigger(ctx, webhookStackID(st))
	d := &webhookDispatcher{s: r.s}
	switch {
	case err != nil:
		return nil, "backup_unreadable"
	case t == nil:
		return nil, "no_backup_schedule"
	case !t.Enabled:
		return nil, "backup_schedule_off"
	case t.TargetID != d.BackupTargetID(st):
		return nil, HostStackAutomationReason
	}
	return t, ""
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
		*step = refusedStep(*step, why, "")
	default:
		step.State, step.Reason = runs.Skipped, why
	}
	return true
}

// Plan sends nothing and changes nothing the stack runs.
func (r runSteps) Plan(ctx context.Context, who runs.Person, action string, m runs.Member) runs.Step {
	step := runs.Step{Stack: m.Stack, State: runs.Planned}
	st, host, ok := r.member(m)
	if !ok {
		return refusedStep(step, "stack_gone", "")
	}
	step.Host = host
	// Bounded as the stack's own update is: a pull that hangs refuses the step.
	ctx, cancel := context.WithTimeout(ctx, r.s.cfg.DeployTimeout)
	defer cancel()
	if action == runs.Backup {
		t, why := r.backup(ctx, st)
		if why != "" {
			return refusedStep(step, why, "")
		}
		step.Job, step.Grant, step.Changes = t.Job, t.Version, []string{"run job " + t.Job}
		return step
	}
	if !r.s.deploys.Ready() {
		return refusedStep(step, "host_not_deployable", "")
	}
	if r.stopped(ctx, action, st, &step) {
		return step
	}
	review, err := r.s.web.PlanRunStep(ctx, st.Name, who.Name, deployAction(action))
	if err != nil {
		return r.refusedBy(step, err)
	}
	plan, err := hostdeploy.PlanOf(review.Record)
	if err != nil {
		return refusedStep(step, "plan_refused", "")
	}
	if action == runs.Update && review.Record.PulledFirst() && nothingToDo(plan) && !review.Unsettled {
		r.s.web.DiscardUpdate(st.Name, review.Record.RequestID)
		step.State = runs.UpToDate
		return step
	}
	step.RequestID = review.Record.RequestID
	for _, c := range plan.GetChanges() {
		if v := c.GetVerb(); v != "none" && v != "keep" {
			step.Changes = append(step.Changes, v+" "+c.GetResource().GetKind()+" "+c.GetResource().GetName())
		}
	}
	for _, hook := range plan.GetHooks() {
		step.Changes = append(step.Changes, "run job "+hook.GetJob())
	}
	return step
}

func (r runSteps) Apply(ctx context.Context, who runs.Person, action string, m runs.Member, step runs.Step, sent func(string)) runs.Step {
	st, _, ok := r.member(m)
	if !ok {
		return refusedStep(step, "stack_gone", "")
	}
	ctx, cancel := context.WithTimeout(ctx, r.s.cfg.DeployTimeout)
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
			r.s.web.DiscardUpdate(st.Name, planned)
			step.RequestID, step.Changes = "", nil
		}
		return step
	}
	done := r.audit(who, action, st)
	var out runs.Step
	if action == runs.Backup {
		out = r.backUp(ctx, st, step, sent)
	} else {
		out = r.apply(ctx, who, action, st, step)
	}
	done(out.State != runs.Refused && out.State != runs.Waiting)
	return out
}

func (r runSteps) apply(ctx context.Context, who runs.Person, action string, st *store.Stack, step runs.Step) runs.Step {
	out, err := r.s.web.ApplyRunStep(ctx, st.Name, who.Name, deployAction(action), step.RequestID)
	switch {
	case err != nil && !out.Sent:
		return r.refusedBy(step, err)
	case out.Record == nil:
		step.State, step.Reason = runs.Unknown, "execution_unconfirmed"
		return step
	}
	rec := out.Record
	if !rec.Final() {
		// The connection was lost: ask until there is an answer or Brine stops.
		if rec, err = r.s.deploys.Requests.Await(r.s.runLife, st.Name, rec.RequestID); err != nil {
			step.State = runs.Running
			return step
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

// recordStep is a sent step as its deploy record has it.
func recordStep(step runs.Step, rec *hostdeploy.Record) runs.Step {
	result, _, _, _, _ := recordResult(rec)
	return requestStep(step, webhooks.IncomingRequest{Status: result.Status, Outcome: result.Outcome, Reason: result.Reason})
}

// requestStep is a step as its request's status, outcome and reason have it.
// Anything but a reported success is not one.
func requestStep(step runs.Step, q webhooks.IncomingRequest) runs.Step {
	step.Reason = q.Reason
	switch {
	case q.Status == "accepted" || q.Status == "running":
		step.State, step.Reason = runs.Running, ""
	case q.Status == "completed" && q.Outcome == "success":
		step.State, step.Reason = runs.Succeeded, ""
	case q.Status == "completed" && q.Outcome == "failure":
		step.State = runs.Failed
	case q.Status == "rejected" || q.Status == "cancelled":
		return refusedStep(step, q.Reason, "")
	default:
		step.State = runs.Unknown
	}
	return step
}

func (r runSteps) backUp(ctx context.Context, st *store.Stack, step runs.Step, sent func(string)) runs.Step {
	t, why := r.backup(ctx, st)
	if why != "" {
		return refusedStep(step, why, "")
	}
	if t.Version != step.Grant || t.Job != step.Job {
		return refusedStep(step, "trigger_changed", "")
	}
	d := &webhookDispatcher{s: r.s}
	if d.Validate(ctx, *t) != nil {
		return refusedStep(step, "admission_denied", "")
	}
	q, err := r.s.webhooks.BackUpNow(ctx, t.ID)
	if err != nil {
		return refusedStep(step, queueRefusal(err), "")
	}
	return r.await(r.s.runLife, step, q.ID, sent)
}

func queueRefusal(err error) string {
	switch {
	case errors.Is(err, webhooks.ErrBusy):
		return "stack_busy"
	case errors.Is(err, webhooks.ErrConflict):
		return "trigger_changed"
	}
	return "not_queued"
}

// await follows a queued request to its end. It reads Brine's own database
// only, less often the longer it takes.
func (r runSteps) await(ctx context.Context, step runs.Step, id string, sent func(string)) runs.Step {
	step.RequestID = id
	sent(id)
	for pause := 200 * time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		q, err := r.s.webhooks.Request(ctx, id)
		if errors.Is(err, webhooks.ErrNotFound) {
			step.State, step.Reason = runs.Unknown, "execution_unconfirmed"
			return step
		}
		if err == nil {
			if now := requestStep(step, q); now.State != runs.Running {
				return now
			}
		}
		select {
		case <-ctx.Done():
			step.State = runs.Running
			return step
		case <-time.After(pause):
		}
	}
}

func (r runSteps) Schedule(ctx context.Context, run runs.Run, m runs.Member, sent func(string)) runs.Step {
	step := runs.Step{Stack: m.Stack}
	st, host, ok := r.member(m)
	if !ok {
		return refusedStep(step, "stack_gone", "")
	}
	step.Host = host
	if r.stopped(ctx, run.Action, st, &step) {
		return step
	}
	if r.s.webhooks == nil {
		return refusedStep(step, "schedules_off", "")
	}
	t := webhooks.Trigger{ID: run.ID, Name: run.Name, StackID: m.StackID, TargetID: m.TargetID, Action: run.Action, Enabled: true, NoEndDate: true, Schedule: run.Schedule}
	if run.Action == runs.Backup {
		backup, why := r.backup(ctx, st)
		if why == "" && backup.TargetID != m.TargetID {
			why = HostStackAutomationReason
		}
		if why != "" {
			return refusedStep(step, why, "")
		}
		t = *backup
	}
	q, err := r.s.webhooks.QueueStep(ctx, t)
	switch {
	case errors.Is(err, webhooks.ErrBusy):
		return refusedStep(step, "schedule_busy", "")
	case err != nil:
		return refusedStep(step, queueRefusal(err), "")
	}
	return r.await(ctx, step, q.ID, sent)
}

func (r runSteps) Outcome(ctx context.Context, step runs.Step) runs.Step {
	if step.RequestID == "" {
		return step
	}
	if hostdeploy.ValidRequestID(step.RequestID) {
		if r.s.deploys == nil {
			return step
		}
		rec, err := r.s.deploys.Requests.Store.Load(step.Stack, step.RequestID)
		switch {
		case errors.Is(err, hostdeploy.ErrNotFound):
			step.State, step.Reason = runs.Unknown, "execution_unconfirmed"
		case err != nil:
		case rec.State == hostdeploy.StateReviewed:
			step.State = runs.NotRun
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

func (r runSteps) CanSchedule() bool { return r.s.webhooks != nil && r.s.webhookDispatcher != nil }

// Missed publishes what a missed schedule of each stack would.
func (r runSteps) Missed(ctx context.Context, run runs.Run, reason string) {
	if r.s.webhooks == nil {
		return
	}
	for _, m := range run.Stacks {
		err := r.s.webhooks.Publish(ctx, webhooks.Event{ID: webhooks.NewOperationID() + ":skipped", SchemaVersion: 1, Type: "schedule.skipped", OccurredAt: time.Now(),
			Stack: webhooks.Resource{ID: m.StackID, Name: m.Stack, Kind: "stack"}, Target: webhooks.Resource{ID: m.TargetID}, Action: run.Action, Reason: reason})
		if err != nil {
			log.Print("A missed run could not be published; its history shows it")
		}
	}
}

// audit records a step sent by hand as the stack's own request would be. A
// scheduled one is recorded as schedules are, in Activity and History.
func (r runSteps) audit(who runs.Person, action string, st *store.Stack) func(sent bool) {
	if r.s.audit == nil {
		return func(bool) {}
	}
	name := map[string]string{runs.Deploy: "stack.deploy", runs.Update: "stack.deploy", runs.Restart: "stack.restart",
		runs.Stop: "stack.stop", runs.Start: "stack.start", runs.Backup: "stack.backup.run"}[action]
	host := st.Host
	if host == "" {
		host = audit.LocalHost
	}
	e := audit.Entry{Time: time.Now(), Actor: who.Name, Via: who.Via, Below: who.Below, Action: name, Object: st.Name, Stack: st.Name, Host: host, Result: audit.ResultStarted, Op: audit.NewOp()}
	r.s.audit.Record(e)
	return func(sent bool) {
		e.Time, e.Result, e.Status = time.Now(), audit.ResultAccepted, http.StatusOK
		if !sent {
			e.Result, e.Status = audit.ResultInvalid, http.StatusConflict
		}
		r.s.audit.Record(e)
	}
}
