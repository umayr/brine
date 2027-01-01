package hostdeploy

import (
	"context"
	"crypto/hmac"
	"errors"
	"io"
	"slices"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// readBound limits how long Brine reads one Apply stream. The operation itself is
// bounded by Dill; when the bound passes, Status tells the rest.
const readBound = 2 * time.Hour

// saveReadBound is readBound of a save. Each service's save may take as long as
// its block's own timeout, which no plan says, and a first one can be long.
const saveReadBound = 24 * time.Hour

// ApplyInput is what a review is sent with.
type ApplyInput struct {
	Stack     store.StackID
	RequestID string
	Host      string // the stack's current host; never taken from the request
	Actor     string
	Variables map[string]string
	TakeOver  bool // the operator confirmed taking over a stack Brine did not deploy
	// Seen says the plan was on the page this comes from. Only a person's own
	// press of its button sets it.
	Seen bool
	SendOptions
}

// SendOptions is what a request is sent with.
type SendOptions struct {
	// Confirm is the stack name the operator typed. A teardown, restore or
	// accept is sent only when it is the stack's exact name; a trigger never has
	// one.
	Confirm string
	// RestoreUnrecorded are the IDs of the snapshots the operator confirmed
	// restoring though no record of this stack saved them.
	RestoreUnrecorded []string
	// BeforeSend, when set, runs once every check has passed and before the
	// request is saved as sending. If it fails, nothing is sent.
	BeforeSend func() error
	// WriteSource, when set, runs after BeforeSend: it writes the planned files
	// to the stack, which has them only now. If it fails, nothing is sent.
	WriteSource func() error
	// StopRuns are the IDs of the runs a person agreed to stop. Nothing that
	// works by itself sets them.
	StopRuns []string
	// StopAnyway are the services a person agreed to stop though they said not
	// now. Nothing that works by itself sets them.
	StopAnyway []string
	// Unasked asks no service whether it may be stopped. Only the keeper sets
	// it: a broken app would never say yes.
	Unasked bool
	// AfterDeploy marks the start of a job that a deploy stopped. Only Brine
	// sets it, and Waited, which marks the send of a review that waited.
	AfterDeploy, Waited bool
	// Scheduled marks the start of a job at a time of its schedule. Its plan
	// replaces no review that a person has open. Only Brine sets it.
	Scheduled bool
}

// reviewed is the record in asks to send, with nothing left to confirm or
// approve. The host is not asked. The caller holds the stack's lock.
func (s *Service) reviewed(ctx context.Context, in ApplyInput) (*Record, error) {
	born, err := s.mayAct(ctx, in.Stack)
	if err != nil {
		return nil, err
	}
	rec, err := s.Store.Load(in.Stack, in.RequestID)
	if err != nil {
		return nil, err
	}
	if rec.CreatedAt.Before(born) { // a review of a deleted stack of this name
		return nil, ErrNotReviewed
	}
	noteRecord(ctx, rec)
	// A deployer may send a review an owner made, so the record is asked too.
	if (rec.ActionName() == ActionTeardown || rec.DeletesData() || len(rec.Restores())+len(rec.Accepts())+len(rec.Skips())+len(rec.Unrecorded)+len(in.RestoreUnrecorded) > 0 || rec.TakeOver || in.TakeOver) && !auth.OwnerAct(ctx) {
		return nil, ErrOwnerOnly
	}
	// The loop may hold a review that was replaced or cancelled since it read it.
	if rec.State != StateReviewed || in.Waited && rec.Waits == nil {
		return nil, ErrNotReviewed
	}
	// Nor does an API token send the take-over a person reviewed.
	if len(rec.TakesOver()) > 0 && !personHere(ctx) {
		return nil, ErrReplaceByPerson
	}
	// A held person does not send one either, whoever reviewed it.
	if len(rec.TakesOver()) > 0 && !auth.MayTakeOver(ctx) {
		return nil, ErrOwnerOnly
	}
	if err := s.agentSource(ctx, rec, in.Seen); err != nil {
		return nil, err
	}
	if rec.ApprovedBy, err = s.mayApply(ctx, rec); err != nil {
		return nil, err
	}
	// The plan has the name in it, which another stack may have now.
	if name, err := s.nameOf(in.Stack); err != nil {
		return nil, err
	} else if rec.Stack != name {
		return nil, NewNotSent("the stack's name changed since the review")
	}
	if rec.Host != in.Host {
		return nil, NewNotSent("the stack's host changed since the review")
	}
	if err := s.unblocked(in.Stack, born); err != nil {
		return nil, err
	}
	if !in.TakeOver {
		if err := rec.NeedsTakeOver(); err != nil {
			return nil, err
		}
	}
	if rec.ConfirmedByName() && (rec.Stack == "" || in.Confirm != rec.Stack) {
		return nil, ErrConfirmStack
	}
	for _, u := range rec.Unrecorded {
		if !slices.Contains(in.RestoreUnrecorded, u.ID) {
			return nil, ErrUnrecordedSnapshot
		}
	}
	return rec, nil
}

// Apply sends a reviewed request. It saves the record as sending, durably,
// before the call and never sends the same ID again. The returned Run follows the
// output; the outcome is saved when Dill answers.
func (s *Service) Apply(ctx context.Context, in ApplyInput) (*Run, error) {
	unlock, err := s.lockCtx(ctx, in.Stack)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, err := s.reviewed(ctx, in)
	if err != nil {
		return nil, err
	}
	client, desc, err := s.describe(ctx, rec.Host)
	if err != nil {
		return nil, err
	}
	if desc.GetEngine().GetId() != rec.EngineID {
		return nil, ErrEngineChanged
	}
	req, err := s.Request(rec, in.Variables)
	if err != nil {
		return nil, err
	}
	plan, err := PlanOf(rec)
	if err != nil {
		return nil, ErrUnreadable // nothing was sent
	}
	in.StopRuns = agreedTo(ctx, in.StopRuns)
	if err := s.jobsInTheWay(ctx, rec, plan, in.StopRuns); err != nil {
		return nil, err
	}
	var anyway []NotNow
	if !in.Unasked {
		in.StopAnyway = anywayOf(ctx, in.StopAnyway)
		if anyway, err = s.goingAnyway(rec, in.StopAnyway); err != nil {
			return nil, err
		}
	}
	// Read now, not kept from the review: a login changed or removed since is
	// used as it is.
	pulls, err := s.pullPlan(rec, plan)
	if err != nil {
		return nil, err
	}
	logins, err := s.planLogins(rec.Host, supportOf(desc), pulls)
	if err != nil {
		return nil, err
	}
	switch rec.ActionName() {
	case ActionUp, ActionUpdate:
		if err := s.prepareSecrets(ctx, client, desc, rec, req); err != nil {
			return nil, err
		}
	case ActionStart, ActionRestart, ActionJob, ActionJobStart, ActionSave:
		// The files are written again, as the dill program writes them before a
		// start or restart. Only a deploy settles what the stack requires.
		if _, err := s.writeSecrets(ctx, client, desc, rec.StackID, rec.Host, req.GetRecipe()); err != nil {
			return nil, err
		}
	}
	if in.BeforeSend != nil {
		if err := in.BeforeSend(); err != nil {
			return nil, err
		}
	}
	if in.WriteSource != nil {
		if err = in.WriteSource(); err != nil {
			return nil, err
		}
	}
	// A person's next request takes the place of the review that waits. Only now,
	// so that a refused send leaves it, and before this one is saved as sending,
	// so that the two are never both sent.
	if in.Seen && !in.Waited {
		if err := s.replaceWaiting(rec); err != nil {
			return nil, err
		}
	}
	// From here the request may reach the host whatever happens to this call.
	if names := rec.TakesOver(); len(names) > 0 {
		audit.NoteOption(ctx, "take over")
		for _, name := range names {
			audit.NoteContainer(ctx, rec.Host, name)
		}
	}
	if rec.DeletesData() {
		audit.NoteOption(ctx, "delete data")
		audit.NoteVolumes(ctx, rec.DeletedVolumes())
	}
	if len(anyway) > 0 {
		audit.NoteOption(ctx, "stop anyway")
	}
	rec.Anyway, rec.Unasked = anyway, in.Unasked
	rec.State = StateSending
	if !in.Waited {
		rec.Waits = nil
	}
	rec.Actor = in.Actor
	rec.AppliedByPerson = in.Seen && personHere(ctx)
	sent := time.Now().UTC()
	rec.SentAt = &sent
	if err := s.Store.Save(rec); err != nil {
		return nil, err
	}
	var done func(*Record)
	if s.Journal != nil {
		done = s.Journal.Begin(ctx, rec)
	}
	run := newRun(rec.StackID, rec.RequestID)
	run.Action = rec.ActionName()
	s.mu.Lock()
	s.runs[rec.RequestID] = run
	s.mu.Unlock()
	// The operation does not end with the browser's connection.
	bound := readBound
	if rec.ActionName() == ActionSave {
		bound = saveReadBound
	}
	apply := &agentapi.ApplyRequest{RequestId: rec.RequestID, Request: req, Digest: plan.GetDigest(), Logins: logins, StopRuns: in.StopRuns, StopAnyway: in.StopAnyway}
	if in.Unasked {
		// Nor does a beforeStop job that fails on a broken app keep it broken.
		apply.StopAnyway = slices.Concat(plan.GetAsksFirst(), beforeStopOf(plan, ""))
		slices.Sort(apply.StopAnyway)
		apply.StopAnyway = slices.Compact(apply.StopAnyway)
	}
	if rec.ActionName() == ActionJobStart {
		// The run says who asked for it, which only the start can tell it.
		apply.Cause, apply.Actor = agentapi.JobRunCause_JOB_RUN_CAUSE_PERSON, ActorName(in.Actor)
		switch {
		case in.AfterDeploy:
			apply.Cause = agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_DEPLOY
		case in.Scheduled:
			apply.Cause = agentapi.JobRunCause_JOB_RUN_CAUSE_SCHEDULE
		}
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
	go func() {
		defer cancel()
		s.drive(callCtx, client, rec.StackID, apply, run, done)
		s.mu.Lock()
		delete(s.runs, rec.RequestID)
		s.mu.Unlock()
	}()
	return run, nil
}

// Request rebuilds the request a record was reviewed with, adding the current
// variables. It fails when they differ from the review.
func (s *Service) Request(r *Record, vars map[string]string) (*agentapi.DeployRequest, error) {
	req := r.request()
	if want := protoActions[r.ActionName()]; req == nil || req.Action != want || (req.Pull != pullPolicy(r.ActionName(), false) && req.Pull != pullPolicy(r.ActionName(), true)) {
		return nil, ErrUnreadable
	}
	if req.Recipe == nil {
		// Only a stop or down of the whole stack found by labels has no project,
		// and then there are no variables to have changed.
		if NeedsProject(r.ActionName()) || len(req.Services) > 0 {
			return nil, ErrUnreadable
		}
		return req, nil
	}
	digest, err := s.Store.Digest(vars)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal([]byte(digest), []byte(r.VariablesDigest)) {
		return nil, ErrVariables
	}
	req.Recipe.Variables = vars
	return req, nil
}

func (s *Service) drive(ctx context.Context, c agentapi.HostServiceClient, stack store.StackID, apply *agentapi.ApplyRequest, run *Run, done func(*Record)) {
	defer run.finish()
	id, req := apply.GetRequestId(), apply.GetRequest()
	// final is the record as saved when Dill's answer was kept; nil otherwise.
	var final *Record
	if done != nil {
		defer func() { done(final) }()
	}
	stream, err := c.Apply(ctx, apply)
	if err != nil {
		run.setError(err)
		return
	}
	// save applies Dill's answer to the record as it is now, under the lock.
	save := func(f func(rec *Record) error) {
		unlock := s.lock(stack)
		defer unlock()
		rec, err := s.Store.Load(stack, id)
		if err == nil {
			err = f(rec)
		}
		if err != nil {
			run.setError(err)
			return
		}
		final = rec
		if rec.Final() {
			s.retire(rec)
		}
	}
	for {
		m, err := stream.Recv()
		if err != nil {
			if err != io.EOF {
				run.setError(err)
			}
			return
		}
		switch {
		case m.GetEvent() != nil:
			run.add(m.GetEvent())
		case m.GetResult() != nil:
			var unknown *[]Unknown
			outcome := Outcome(m.GetResult().GetOutcome())
			touched := len(req.GetRestore())+len(req.GetAcceptData()) > 0 && outcome != OutcomeSucceeded && outcome != OutcomeDeclined
			// A declined result has the reason alone; the plan says whose.
			declined := Reason(m.GetResult().GetReason()) == ReasonDataUnknown
			if (touched || declined) && req.GetRecipe() != nil {
				unknown = s.askUnknown(ctx, c, req)
			}
			var held []HeldRun
			if outcome == OutcomeDeclined && Reason(m.GetResult().GetReason()) == host.ReasonJobRunning {
				held = runsNow(ctx, c, req.GetStack())
			}
			save(func(rec *Record) error {
				if unknown != nil && touched {
					rec.HostUnknown = unknown
				}
				rec.Held = held
				return s.keep(rec, m.GetResult())
			})
			if unknown != nil && declined && final != nil {
				s.note(ctx, c, stack, final.Host, *unknown, false)
			}
			run.setResult(m.GetResult())
			return
		case m.GetRefusal() != nil:
			ref := m.GetRefusal()
			reason := Reason(ref.GetReason())
			run.setRefusal(ref)
			if reason == host.ReasonRequestIDReused {
				return // an earlier call with this ID exists; Status tells which
			}
			var held []HeldRun
			if reason == host.ReasonJobRunning {
				held = runsNow(ctx, c, req.GetStack())
			}
			save(func(rec *Record) error {
				if rec.Final() {
					return nil
				}
				rec.State, rec.Outcome, rec.Reason = StateRecorded, OutcomeDeclined, reason
				rec.Held = held
				return s.Store.Save(rec)
			})
			if reason == ReasonDataUnknown && final != nil {
				s.note(ctx, c, stack, final.Host, unknownOf(ref.GetDataUnknown()), false)
			}
			return
		}
	}
}

// Journal hears each request Apply sends, whoever sent it. Begin runs once the
// request is saved as sending and before it is sent; the func it returns runs
// once when the request's drive ends, with the record as saved, or nil when no
// final answer was saved (an unknown outcome). Begin must not fail the request,
// and what it records never reaches Dill or the request's outcome.
type Journal interface {
	Begin(ctx context.Context, rec *Record) (done func(final *Record))
}

// keep saves what Dill answered. The caller holds the stack's lock and passes
// the record as it is on disk, so nothing another call saved is lost. A final
// outcome never goes back to running, and a success promotes the secret files
// the request needed, however Brine learned of it.
func (s *Service) keep(r *Record, res *agentapi.DeployResult) error {
	wasFinal := r.Final()
	outcome := Outcome(res.GetOutcome())
	if wasFinal && (outcome == OutcomeRunning || outcome == "") {
		return nil
	}
	// Dill drops the resources of old requests from its journal, so an answer
	// without them does not replace those kept here.
	if wasFinal && outcome == r.Outcome && len(res.GetResources()) == 0 {
		res.Resources, res.Steps = ResultOf(r).GetResources(), ResultOf(r).GetSteps()
	}
	// Dill does not keep why it declined, or why its checks failed: only the
	// answer of the Apply has it, and a later Status must not lose it.
	if before := ResultOf(r); (outcome == OutcomeDeclined || outcome == OutcomeFailed) && len(res.GetChecks()) == 0 && res.GetDetail() == "" && len(res.GetNotNow()) == 0 {
		res.Checks, res.Detail, res.Job, res.NotNow = before.GetChecks(), before.GetDetail(), before.GetJob(), before.GetNotNow()
	}
	// The detail repeats what the apps said, which not_now has by itself.
	if Reason(res.GetReason()) == host.ReasonNotNow {
		res.Detail = ""
	}
	// While a request runs, Dill's record holds a step that has begun as it
	// would read if the process ended in it: unknown, interrupted. It has not.
	if outcome == OutcomeRunning {
		for _, step := range res.GetResources() {
			if step.GetState() == string(host.ResourceUnknown) && step.GetReason() == string(host.ReasonInterrupted) {
				step.State, step.Reason, step.Detail = "running", "", ""
			}
		}
	}
	data, err := protojson.Marshal(res)
	if err != nil {
		return err
	}
	r.Result = data
	r.Outcome = outcome
	r.Reason = Reason(res.GetReason())
	r.Acknowledged = res.GetAcknowledged()
	if r.Outcome != "" {
		r.State = StateRecorded
	}
	if !wasFinal && r.Final() && r.PlannedBy == AutomaticPlanner && r.NotNowDeclined() != nil {
		r.NotNowSince = s.notNowSince(r)
	}
	if !wasFinal && r.Final() && s.OnEnded != nil {
		// Once it is saved.
		defer s.OnEnded(r)
	}
	if r.Final() && r.AfterSave == nil {
		r.AfterSave = s.afterSave(context.Background(), r)
	}
	if r.Final() && r.HostRemovals == nil {
		r.HostRemovals = s.hostRemovals(context.Background(), r)
	}
	if err := s.Store.Save(r); err != nil {
		return err
	}
	s.settleSecrets(r)
	s.settleChanges(r)
	s.settleAgentSource(r)
	return nil
}

// Refresh reads Dill's record of the request and saves it. found is false when
// Dill has no record of the ID, which does not prove it never will.
func (s *Service) Refresh(ctx context.Context, stack store.StackID, id, host string) (rec *Record, found bool, err error) {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	rec, err = s.Store.Load(stack, id)
	if err != nil {
		return nil, false, err
	}
	if rec.State == StateReviewed {
		return rec, false, nil
	}
	c, err := s.Dir.Client(rec.Host)
	if err != nil {
		return rec, false, err
	}
	resp, err := c.Status(ctx, &agentapi.StatusRequest{RequestId: id})
	if err != nil {
		return rec, false, err
	}
	return s.answer(rec, resp.GetAnswer())
}

func (s *Service) answer(rec *Record, a *agentapi.RecordAnswer) (*Record, bool, error) {
	if res := a.GetResult(); res != nil {
		return rec, true, s.keep(rec, res)
	}
	ref := a.GetRefusal()
	if Reason(ref.GetReason()) == host.ReasonNotFound {
		return rec, false, nil
	}
	return rec, false, &Refused{Refusal: ref}
}

// Cancel asks the host to cancel the request and saves the record it answers,
// which may still be running.
func (s *Service) Cancel(ctx context.Context, stack store.StackID, id string) (*Record, error) {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, err := s.loadSent(ctx, stack, id)
	if err != nil {
		return nil, err
	}
	c, err := s.Dir.Client(rec.Host)
	if err != nil {
		return rec, err
	}
	now := time.Now().UTC()
	rec.CancelRequestedAt = &now
	if err := s.Store.Save(rec); err != nil {
		return rec, err
	}
	resp, err := c.Cancel(ctx, &agentapi.CancelRequest{RequestId: id})
	if err != nil {
		return rec, err
	}
	rec, _, err = s.answer(rec, resp.GetAnswer())
	return rec, err
}

// Acknowledge records that an operator inspected the host after an unknown
// outcome. The outcome stays unknown.
func (s *Service) Acknowledge(ctx context.Context, stack store.StackID, id string) (*Record, error) {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, err := s.loadSent(ctx, stack, id)
	if err != nil {
		return nil, err
	}
	if rec.Outcome != OutcomeUnknown {
		return rec, errors.New("only an unknown outcome is acknowledged")
	}
	c, err := s.Dir.Client(rec.Host)
	if err != nil {
		return rec, err
	}
	resp, err := c.Acknowledge(ctx, &agentapi.AcknowledgeRequest{RequestId: id})
	if err != nil {
		return rec, err
	}
	rec, _, err = s.answer(rec, resp.GetAnswer())
	return rec, err
}

// Fence makes Dill refuse the ID forever, for a request whose send was lost and
// that Dill has no record of. It cannot be used on a request Dill is running.
func (s *Service) Fence(ctx context.Context, stack store.StackID, id string) (*Record, error) {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, err := s.loadSent(ctx, stack, id)
	if err != nil {
		return nil, err
	}
	if rec.State != StateSending {
		return rec, errors.New("only a request Dill never answered is fenced")
	}
	c, err := s.Dir.Client(rec.Host)
	if err != nil {
		return rec, err
	}
	resp, err := c.Fence(ctx, &agentapi.FenceRequest{RequestId: id})
	if err != nil {
		return rec, err
	}
	res := resp.GetAnswer().GetResult()
	if res == nil {
		return rec, &Refused{Refusal: resp.GetAnswer().GetRefusal()}
	}
	rec.Fenced = Reason(res.GetReason()) == host.ReasonFenced
	return rec, s.keep(rec, res)
}

func (s *Service) loadSent(ctx context.Context, stack store.StackID, id string) (*Record, error) {
	rec, err := s.Store.Load(stack, id)
	if err != nil {
		return nil, err
	}
	noteRecord(ctx, rec)
	if rec.State == StateReviewed {
		return nil, ErrNotReviewed
	}
	return rec, nil
}

// noteRecord names the record's host, stack and source revision in the audit
// entry of the request acting on it: the Git commit when there is one, or else
// the digest of the archive that was uploaded.
func noteRecord(ctx context.Context, rec *Record) {
	revision := rec.Revision
	if revision == "" && rec.ArchiveDigest != "" {
		revision = "sha256:" + rec.ArchiveDigest
	}
	audit.NoteTarget(ctx, rec.Host, rec.Stack, revision)
}
