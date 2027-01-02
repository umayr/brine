package server

// routineDoes makes each item of a routine's run an ordinary request of its
// stack. One started by hand is planned and applied as the stack's page does it;
// a scheduled one is queued. A backup is what "Backup" on the stack's Backups tab
// runs, and a job what Run on its Jobs tab runs, sent as those are.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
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

// backup is the job that backs the stack up by its recipe, "" for a save of its
// data, or why a routine cannot use it.
func (r routineDoes) backup(st *store.Stack) (job, why string) {
	job, backed, err := r.s.deploys.RecipeBackup(st)
	switch {
	case errors.Is(err, hostdeploy.ErrSaveDeployFailed), errors.Is(err, hostdeploy.ErrSaveRecovered):
		return "", r.s.deploys.Reason(err)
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
	if it.Reviewed = reviewedOf(review.Record); it.Reviewed == "" {
		return refusedItem(it, "plan_refused")
	}
	it.RequestID = review.Record.RequestID
	it.Changes = planChanges(plan)
	if hostdeploy.IsDeploy(review.Record.ActionName()) && !review.Record.Rollback() && len(it.Changes) > 0 {
		it.Changes = append(it.Changes, "without rollback the old containers are not put back if it fails")
	}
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

// reviewed is what a plan would do, as an item keeps it: what has to be the
// same for a later plan to be sent in its place.
type reviewed struct {
	// Work is a digest of the host, what the stack has and what is done to each
	// resource.
	Work   string          `json:"work"`
	Images []reviewedImage `json:"images,omitempty"`
	// Rollback is that the plan put the previous containers back if it failed.
	Rollback bool `json:"rollback,omitempty"`
}

type reviewedImage struct {
	Reference string   `json:"reference"`
	Platform  string   `json:"platform"`
	ID        string   `json:"id,omitempty"`
	Services  []string `json:"services,omitempty"`
	Jobs      []string `json:"jobs,omitempty"`
}

// reviewedOf is rec as an item keeps it, "" where its plan cannot be read.
func reviewedOf(rec *hostdeploy.Record) string {
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return ""
	}
	whole, err := json.Marshal([]any{rec.Host, rec.EngineID, rec.VariablesDigest, rec.BindingsRevision, rec.ArchiveDigest, work(plan)})
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(whole)
	out := reviewed{Work: hex.EncodeToString(digest[:]), Rollback: rec.Rollback()}
	for _, i := range plan.GetImages().GetItems() {
		out.Images = append(out.Images, reviewedImage{i.GetReference(), i.GetPlatform(), i.GetId(), i.GetServices(), i.GetJobs()})
	}
	data, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(data)
}

// sameWork reports whether a plan would do what was reviewed: to the same
// resources, with the same images and jobs. How containers that are there are
// brought up or down is left out, as an earlier step of the routine changes it.
// An image that was not there at the review may have been pulled since, for
// another stack. A rollback that was reviewed may not be missing.
func sameWork(was string, now *hostdeploy.Record) bool {
	var a, b reviewed
	if json.Unmarshal([]byte(was), &a) != nil || json.Unmarshal([]byte(reviewedOf(now)), &b) != nil {
		return false
	}
	return a.Work == b.Work && (b.Rollback || !a.Rollback) && slices.EqualFunc(a.Images, b.Images, func(a, b reviewedImage) bool {
		return a.Reference == b.Reference && a.Platform == b.Platform && (a.ID == "" || a.ID == b.ID) &&
			slices.Equal(a.Services, b.Services) && slices.Equal(a.Jobs, b.Jobs)
	})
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

// awaitHost waits for a host that is not connected, as no paired host is just
// after Brine starts, for as long as a trigger asks one that is not ready. One
// that stays away is left to be refused. It reports false where goOn says, while
// waiting, that nothing more may be sent.
func (r routineDoes) awaitHost(host string, goOn func() bool) bool {
	for until := time.Now().Add(notReadyTries * hostPause); time.Now().Before(until); {
		_, err := r.s.deploys.Client(host)
		if !errors.Is(err, hosts.ErrNotConnected) && !errors.Is(err, hosts.ErrChecking) {
			break
		}
		if !goOn() {
			return false
		}
		// Often, so that a run that is stopped, or Brine stopping, ends it soon.
		time.Sleep(time.Second)
	}
	return true
}

func (r routineDoes) Apply(ctx context.Context, who routines.Person, m routines.Target, it routines.Item, before routines.Before, sent func(routines.Item) bool) routines.Item {
	st, _, ok := r.member(m)
	if !ok {
		return refusedItem(it, "stack_gone")
	}
	// Nothing is sent for one that was skipped at the review.
	if host, ok := r.s.deploys.Host(st); ok && it.State != routines.Skipped && !r.awaitHost(host, func() bool { return sent(it) }) {
		return as(it, routines.NotRun, "")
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
	// Both leave the reviewed plan of a later step that deploys the stack.
	case routines.Backup:
		out = r.backUp(hostdeploy.Beside(ctx), who, st, it, sent)
	case routines.Job:
		out = r.startJob(hostdeploy.Beside(ctx), who.Name, false, st, it.Job, it, sent)
	default:
		out = r.apply(ctx, who, st, it, before, sent)
	}
	done(out.State != routines.Refused && out.State != routines.Waiting && out.State != routines.NotRun)
	return out
}

func (r routineDoes) apply(ctx context.Context, who routines.Person, st *store.Stack, it routines.Item, before routines.Before, sent func(routines.Item) bool) routines.Item {
	action := deployAction(it.Action)
	// was is the reviewed plan, nil for an item that is tried again.
	var was *hostdeploy.Record
	if it.RequestID != "" {
		var err error
		if was, err = r.s.deploys.Requests.Store.Load(st.ID, it.RequestID); err != nil {
			return r.refusedBy(ctx, it, err)
		}
	}
	expired := was != nil && was.Expired(time.Now())
	if expired && before.Resumed {
		r.s.deploys.Discard(st.ID, was.RequestID)
		it.RequestID = ""
		it.Words = "The reviewed plan is more than 7 days old. Plan the routine again."
		return refusedItem(it, "plan_expired")
	}
	// A plan is sent as it is only by who made it, so that sending it is never
	// an approval of it, and only while it is of what is there: an earlier step
	// may have changed the containers, and Dill refuses a plan of other ones.
	// Otherwise plan again, and send that if it does what was reviewed.
	by, _, person := auth.Who(ctx)
	if was == nil || expired || before.Touched || person && was.PlannedBy != by {
		drop := func() {
			if was != nil {
				r.s.deploys.Discard(st.ID, was.RequestID)
			}
		}
		if was != nil {
			if err := r.s.deploys.Requests.StillOfStack(ctx, was); err != nil {
				return r.refusedBy(ctx, it, err)
			}
		}
		review, err := r.s.deploys.PlanStep(hostdeploy.Beside(ctx), st.ID, who.Name, action)
		if err != nil {
			drop()
			it.RequestID = ""
			return r.refusedBy(ctx, it, err)
		}
		now := review.Record
		if !sameWork(it.Reviewed, now) {
			r.s.deploys.Discard(st.ID, now.RequestID)
			drop()
			it.RequestID = ""
			it.Words = "What it would do is no longer what you reviewed. Plan the routine again."
			return refusedItem(it, "plan_changed")
		}
		// Named before the old review goes, so that the item always names one.
		it.RequestID = now.RequestID
		goOn := sent(it)
		drop()
		if !goOn {
			r.s.deploys.Discard(st.ID, now.RequestID)
			it.RequestID = ""
			return as(it, routines.NotRun, "")
		}
	}
	return r.sendStep(ctx, who, st, action, it)
}

// sendStep sends the saved plan that the item names and waits for how it ends.
func (r routineDoes) sendStep(ctx context.Context, who routines.Person, st *store.Stack, action hostdeploy.Action, it routines.Item) routines.Item {
	out, err := r.s.deploys.ApplyStep(ctx, st.ID, who.Name, action, it.RequestID)
	return r.stepEnded(ctx, st, it, out, err)
}

// stepEnded is how the request that the item names ended, once it has.
func (r routineDoes) stepEnded(ctx context.Context, st *store.Stack, it routines.Item, out hostdeploy.AutomateResult, err error) routines.Item {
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

// errNotToBeSent is a request that the run says may no longer be sent.
var errNotToBeSent = errors.New("the routine was stopped before this was sent")

// named has a request's ID written into the item before anything of it is sent.
// stopped is set where nothing may be.
func named(it *routines.Item, stopped *bool, sent func(routines.Item) bool) func(*hostdeploy.Record) error {
	return func(rec *hostdeploy.Record) error {
		it.RequestID = rec.RequestID
		if !sent(*it) {
			*stopped = true
			return errNotToBeSent
		}
		return nil
	}
}

// startJob starts the job as last deployed and follows it to its end.
func (r routineDoes) startJob(ctx context.Context, by string, scheduled bool, st *store.Stack, job string, it routines.Item, sent func(routines.Item) bool) routines.Item {
	stopped := false
	name := named(&it, &stopped, sent)
	if scheduled {
		tell := name
		name = func(rec *hostdeploy.Record) error {
			// Stop all may have come since Schedule asked.
			if r.s.maintained(st) {
				return deploys.ErrMaintained
			}
			return tell(rec)
		}
	}
	id, err := deploys.Started(send(ctx, scheduled, func() (hostdeploy.AutomateResult, error) { return r.s.deploys.DeployedJob(ctx, st.ID, by, job, name) }))
	switch {
	case stopped:
		it.RequestID = ""
		return as(it, routines.NotRun, "")
	case errors.Is(err, deploys.ErrMaintained):
		return as(it, routines.Skipped, webhooks.ReasonMaintenance)
	// With ErrHostSilent there may be such a run, which the host is asked for.
	case err != nil && !errors.Is(err, deploys.ErrHostSilent):
		it.RequestID = ""
		return r.refusedBy(ctx, it, err)
	}
	it.RequestID = id
	return r.awaitJob(r.s.workers.ctx, it, job)
}

// backUpByRecipe backs the stack up by what its recipe has, named by job as
// RecipeBackup has it, and follows it to its end.
func (r routineDoes) backUpByRecipe(ctx context.Context, by string, scheduled bool, st *store.Stack, job string, it routines.Item, sent func(routines.Item) bool) routines.Item {
	if job != "" {
		return r.startJob(ctx, by, scheduled, st, job, it, sent)
	}
	stopped := false
	name := named(&it, &stopped, sent)
	out, err := send(ctx, scheduled, func() (hostdeploy.AutomateResult, error) { return r.s.deploys.SaveDataNow(ctx, st.ID, by, name) })
	if !out.Sent {
		it.RequestID = ""
	}
	switch {
	case stopped:
		return as(it, routines.NotRun, "")
	case errors.Is(err, hostdeploy.ErrNothingRunning) && !out.Sent:
		return as(it, routines.Skipped, webhooks.ReasonNothingRunning)
	case err != nil && !out.Sent:
		return r.refusedBy(ctx, it, err)
	case out.Record == nil:
		return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
	}
	it.RequestID = out.Record.RequestID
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
		it.Words = hostdeploy.NotNowSaid(no.Asked)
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
	case q.Status == webhooks.StatusCancelled && q.Reason == webhooks.ReasonRoutineStopped:
		it.RequestID = ""
		return as(it, routines.NotRun, "")
	case q.Status == webhooks.StatusRejected && q.Reason == webhooks.ReasonNothingRunning:
		return as(it, routines.Skipped, q.Reason)
	case q.Status == webhooks.StatusRejected || q.Status == webhooks.StatusCancelled:
		// From here the plan that was left waiting is what says how it went.
		it.RequestID = cmp.Or(q.Plan, it.RequestID)
		return refusedItem(it, q.Reason)
	}
	return as(it, routines.Unknown, q.Reason)
}

func (r routineDoes) backUp(ctx context.Context, who routines.Person, st *store.Stack, it routines.Item, sent func(routines.Item) bool) routines.Item {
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
func (r routineDoes) await(ctx context.Context, it routines.Item) routines.Item {
	for pause := 200 * time.Millisecond; ; pause = min(2*pause, 5*time.Second) {
		q, err := r.s.webhooks.Request(ctx, it.RequestID)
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

// Schedule sends an item that nobody watches. One that was refused here has no
// request or record to tell of it, so it is told as a skipped run, unless the
// routine asks a person about it.
func (r routineDoes) Schedule(ctx context.Context, routine routines.Routine, m routines.Target, it routines.Item, before routines.Before, sent func(routines.Item) bool) routines.Item {
	out := r.schedule(ctx, routine, m, it, before, sent)
	if out.State == routines.Refused && out.RequestID == "" && it.OnFailure != routines.Ask {
		r.skipped(ctx, m, it.Action, out.Reason)
	}
	return out
}

func (r routineDoes) schedule(ctx context.Context, routine routines.Routine, m routines.Target, it routines.Item, before routines.Before, sent func(routines.Item) bool) routines.Item {
	st, host, ok := r.member(m)
	if !ok {
		return refusedItem(it, "stack_gone")
	}
	it.Stack, it.Host = st.Name, host
	// A step that stops leaves it too: its stop would count as somebody's, and
	// the next start would take the stack out of maintenance.
	if r.s.maintained(st) {
		return as(it, routines.Skipped, webhooks.ReasonMaintenance)
	}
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
	// Named before it is queued, so that after a restart it is not queued twice.
	it.RequestID = webhooks.NewRequestID()
	if !sent(it) {
		it.RequestID = ""
		return as(it, routines.NotRun, "")
	}
	_, err := r.s.webhooks.QueueStepAs(ctx, it.RequestID, t)
	if err != nil {
		it.RequestID = ""
	}
	switch {
	case errors.Is(err, webhooks.ErrBusy):
		return refusedItem(it, webhooks.ReasonScheduleBusy)
	case err != nil:
		return refusedItem(it, "not_queued")
	}
	// A stop that came while it was being queued did not find it there. As Brine
	// stops it stays queued, for after the restart.
	if !sent(it) && ctx.Err() == nil {
		r.Withdraw(it)
	}
	return r.await(ctx, it)
}

// Withdraw cancels a queued request. One that is a deploy record's, or claimed,
// is further than the queue.
func (r routineDoes) Withdraw(it routines.Item) {
	if r.s.webhooks == nil || it.RequestID == "" || hostdeploy.ValidRequestID(it.RequestID) {
		return
	}
	if err := r.s.webhooks.CancelStep(context.Background(), it.RequestID); err != nil {
		log.Print("A stopped routine's queued step could not be cancelled; it may still run")
	}
}

func (r routineDoes) Outcome(ctx context.Context, it routines.Item) routines.Item {
	if it.RequestID == "" {
		return it
	}
	if hostdeploy.ValidRequestID(it.RequestID) {
		rec, err := r.s.deploys.Requests.Store.Load(it.ID, it.RequestID)
		// A plan that was left for a second person waits until it is sent, and
		// then its record says how it went.
		if it.State == routines.Waiting {
			switch {
			case err != nil || rec.State == hostdeploy.StateReviewed:
				return it
			case !rec.Final():
				return as(it, routines.Running, "")
			}
			it.Words = ""
			return recordItem(it, rec)
		}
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
	switch {
	// One that was never queued. Requests are kept far longer than a day.
	case errors.Is(err, webhooks.ErrNotFound) && time.Since(it.Started) < 24*time.Hour:
		return as(it, routines.NotRun, "")
	case err != nil:
		return it
	}
	return requestItem(it, q)
}

func (r routineDoes) Await(ctx context.Context, it routines.Item) routines.Item {
	if !hostdeploy.ValidRequestID(it.RequestID) {
		if r.s.webhooks == nil {
			return it
		}
		return r.await(ctx, it)
	}
	rec, err := r.s.deploys.Requests.Store.Load(it.ID, it.RequestID)
	if err != nil {
		return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
	}
	if rec.ActionName() == hostdeploy.ActionJobStart {
		job, _ := rec.Job()
		return r.awaitJob(ctx, it, job)
	}
	if rec, err = r.s.deploys.Requests.Await(ctx, it.ID, it.RequestID); err != nil {
		return as(it, routines.Running, "")
	}
	if rec == nil {
		return as(it, routines.Unknown, webhooks.ReasonUnconfirmed)
	}
	return recordItem(it, rec)
}

// Resume is the standing of who started or answered a run, read again.
func (r routineDoes) Resume(ctx context.Context, who routines.Person) (context.Context, bool) {
	if r.s.Auth == nil {
		return ctx, false
	}
	return r.s.Auth.ResumeAll(ctx, who.Grant)
}

// Asked publishes one event for each question. Its ID and time are the
// question's, so that saying it again after a restart tells no one twice.
func (r routineDoes) Asked(ctx context.Context, routine routines.Routine, run routines.Run) {
	if r.s.webhooks == nil {
		return
	}
	it := run.Items[run.Question.Item]
	e := webhooks.Event{ID: fmt.Sprintf("%s:%d:asking", run.ID, run.Question.Number), SchemaVersion: 1, Type: webhooks.RoutineAsking,
		OccurredAt: cmp.Or(it.Ended, run.At), Stack: webhooks.Resource{Name: it.Stack, Kind: "stack"},
		Source: webhooks.Resource{ID: routine.ID, Name: routine.Name, Kind: "routine"}, Action: it.Action, Reason: it.Reason}
	if st, err := r.s.Stacks.Get(it.ID); err == nil {
		e.Stack.ID, e.Stack.Name = webhookStackID(st), st.Name
		e.Target.ID = (&webhookDispatcher{s: r.s}).BackupTargetID(st)
	}
	if err := r.s.webhooks.Publish(ctx, e); err != nil {
		log.Print("That a routine waits for an answer could not be published; its page shows it")
	}
}

func (r routineDoes) CanSchedule() bool { return r.s.webhooks != nil }

// Missed publishes what a missed schedule of each stack would.
func (r routineDoes) Missed(ctx context.Context, routine routines.Routine, reason string) {
	told := map[string]bool{}
	for _, step := range routine.Steps {
		for _, m := range step.On {
			if key := step.Action + " " + m.Identity; told[key] {
				continue
			} else {
				told[key] = true
			}
			r.skipped(ctx, m, step.Action, reason)
		}
	}
}

// skipped publishes that a scheduled step did not reach its stack.
func (r routineDoes) skipped(ctx context.Context, m routines.Target, action, reason string) {
	if r.s.webhooks == nil {
		return
	}
	name := cmp.Or(m.Name, string(m.Stack))
	if st, _, ok := r.member(m); ok {
		name = st.Name
	}
	err := r.s.webhooks.Publish(ctx, webhooks.Event{ID: webhooks.NewOperationID() + ":skipped", SchemaVersion: 1, Type: "schedule.skipped", OccurredAt: time.Now(),
		Stack: webhooks.Resource{ID: m.Identity, Name: name, Kind: "stack"}, Target: webhooks.Resource{ID: m.TargetID}, Action: action, Reason: reason})
	if err != nil {
		log.Print("A skipped run could not be published; the routine's history shows it")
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

// StartRoutine starts the run that a request to a routine's address asks for.
func (d *webhookDispatcher) StartRoutine(_ context.Context, id string) (string, error) {
	run, err := d.s.routines.Webhook(id)
	switch {
	case errors.Is(err, routines.ErrActive):
		return "", webhooks.ErrBusy
	case errors.Is(err, routines.ErrNotFound):
		return "", webhooks.ErrNotFound
	}
	return run, err
}
