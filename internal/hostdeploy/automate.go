package hostdeploy

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/store"
)

// AutomateResult is what an automated deploy knows when it returns.
type AutomateResult struct {
	// Record is the request as it is saved. Nil when nothing was planned.
	Record *Record
	// Sent is set once the request may have reached the host, whatever else
	// happened. Without it nothing was sent and nothing changed.
	Sent bool
}

// ErrReviewReplaced means the plan Automate made was removed before it was sent,
// because someone planned the stack in between. Nothing was sent.
var ErrReviewReplaced = Named("review_replaced", NewNotSent("the review was replaced before it was sent"))

// Automate does what a person does on the review page, without the person:
// it plans, applies the plan it just made and waits for the answer. It goes
// no further than a person could without a further word. A plan that needs the
// operator's take-over confirmation is discarded and ErrNeedsTakeOver is
// returned, unless in.TakeOverVolumes names the volumes, and a stack with
// an unresolved request is refused with a BlockedError. Nothing is queued or
// retried.
//
// before is called once, after the plan is accepted and before anything is
// sent; if it fails, nothing is sent.
//
// A down whose Confirm is the stack's exact name may run by labels: a person
// typed that name to delete the stack and its containers, which is what a down
// by labels removes. Nothing automated has the name, so automation never runs
// by labels.
func (s *Service) Automate(ctx context.Context, in PlanInput, before func() error) (AutomateResult, error) {
	if err := s.named(&in); err != nil {
		return AutomateResult{}, err
	}
	var out AutomateResult
	// A restore or an accept is only ever a person's: a trigger, a Git deploy
	// and a retry name no stack to confirm it.
	if in.data() && (in.Confirm == "" || in.Confirm != in.name) {
		return out, ErrConfirmStack
	}
	// Deleting data is never automatic, whatever confirms the request.
	if in.DeleteData {
		return out, ErrDeleteDataRequest
	}
	// Neither is removing what left the recipe: the review names it first.
	if in.RemoveServices {
		return out, ErrRemoveServicesRequest
	}
	if in.Recreate {
		return out, ErrRecreateRequest
	}
	if len(in.Replace) > 0 {
		return out, ErrReplaceByPerson
	}
	a, _ := normalAction(in.Action)
	labels := in.deletes(a)
	// Neither a recover nor a run of what is deployed reads the stack's source.
	if a != ActionRecover && a != ActionSave && !in.Deployed && !labels {
		if err := s.AgentSourceHeld(in.Stack); err != nil {
			return out, err
		}
	}
	if !NeedsProject(a) && a != ActionRecover && !in.scoped() && !in.Transient {
		// A stop or down that would run by labels is refused. Find that out
		// without saving anything, so a person's open review is not replaced by a
		// request that is then thrown away.
		probe := in
		probe.Transient = true
		pr, err := s.Plan(ctx, probe)
		if err != nil {
			return out, err
		}
		if pr.Fallback != "" && !labels {
			out.Record = pr
			return out, &FallbackError{Fallback: pr.Fallback}
		}
		if a == ActionDown && pr.NotDeployedByBrine {
			out.Record = pr
			return out, ErrNotDeployedByBrine
		}
	}
	rec, err := s.Plan(ctx, in)
	// Dill refuses the rollback of a bound file it cannot put back with the old
	// containers. A setting that asks for a rollback is not to hold the deploy back.
	var refused *Refused
	if in.RollbackBySetting && in.Rollback == Must && errors.As(err, &refused) && refused.Reason() == ReasonUnsupported &&
		strings.HasPrefix(refused.Refusal.GetDetail(), host.RollbackChangesFile) {
		in.Rollback, in.noRollback = Never, "Deployed without rollback: "+refused.Refusal.GetDetail()+"."
		rec, err = s.Plan(ctx, in)
	}
	if err != nil {
		return out, err
	}
	out.Record = rec
	if in.Check != nil {
		if err := in.Check(rec); err != nil {
			_ = s.Discard(in.Stack, rec.RequestID)
			return out, err
		}
	}
	if in.SkipUnchanged && s.unchanged(in, rec) {
		_ = s.Discard(in.Stack, rec.RequestID)
		return out, ErrNothingToUpdate
	}
	if err := rec.ConfirmTakeOver(in.TakeOverVolumes); err != nil {
		_ = s.Discard(in.Stack, rec.RequestID)
		return out, err
	}
	if a == ActionRecover {
		if plan, err := PlanOf(rec); err != nil || len(plan.GetChanges()) == 0 {
			_ = s.Discard(in.Stack, rec.RequestID)
			return out, cmp.Or(err, ErrNothingToRecover)
		}
	}
	// A person sees "without the project" before confirming a stop or down by
	// labels. A trigger has no one to show it to, so it sends nothing.
	if rec.Fallback != "" && !labels {
		_ = s.Discard(in.Stack, rec.RequestID)
		return out, &FallbackError{Fallback: rec.Fallback}
	}
	if (rec.ActionName() == ActionDown || rec.ActionName() == ActionTeardown) && rec.NotDeployedByBrine {
		_ = s.Discard(in.Stack, rec.RequestID)
		return out, ErrNotDeployedByBrine
	}
	// Asked before before, so that nothing is told the request is on its way.
	// Apply asks again.
	if err := s.agentSource(ctx, rec, false); err != nil {
		s.notSent(in.Stack, rec, err)
		return out, err
	}
	if _, err := s.mayApply(ctx, rec); err != nil {
		s.notSent(in.Stack, rec, err)
		return out, err
	}
	// Asked before before, as the approval is.
	plan, err := PlanOf(rec)
	if err != nil {
		_ = s.Discard(in.Stack, rec.RequestID)
		return out, ErrUnreadable
	}
	in.StopRuns = agreedTo(ctx, in.StopRuns)
	if err := s.jobsInTheWay(ctx, rec, plan, in.StopRuns); err != nil {
		_ = s.Discard(in.Stack, rec.RequestID)
		return out, err
	}
	if !in.Unasked {
		in.StopAnyway = anywayOf(ctx, in.StopAnyway)
		if _, err := s.goingAnyway(rec, in.StopAnyway); err != nil {
			_ = s.Discard(in.Stack, rec.RequestID)
			return out, err
		}
	}
	if before != nil {
		if err := before(); err != nil {
			_ = s.Discard(in.Stack, rec.RequestID)
			return out, err
		}
	}
	return s.send(ctx, in, out)
}

// AskUnknown asks the host whose data of the stack is unknown, by planning in
// without its restore or accept, and keeps what it says. Nothing is saved or
// sent.
func (s *Service) AskUnknown(ctx context.Context, in PlanInput) error {
	in.Restore, in.AcceptData, in.SkipSnapshots, in.Confirm, in.Transient = nil, nil, nil, "", true
	_, err := s.Plan(ctx, in)
	if ReasonOf(err) == ReasonDataUnknown {
		return nil
	}
	return err
}

// ApplyReviewed applies a request of in's action that was planned without a
// review page, by its request ID, and waits for the answer unless in.SentOnly.
// One that needs a take-over confirmation is not applied.
func (s *Service) ApplyReviewed(ctx context.Context, in PlanInput, requestID string) (AutomateResult, error) {
	if err := s.named(&in); err != nil {
		return AutomateResult{}, err
	}
	var out AutomateResult
	rec, err := s.Store.Load(in.Stack, requestID)
	if err != nil {
		return out, err
	}
	if rec.ActionName() != in.Action || rec.State != StateReviewed {
		return out, ErrNotReviewed
	}
	if len(in.TakeOverVolumes) > 0 && rec.TakeOver {
		// The review may be old: the volumes named have to be the host's now.
		client, err := s.Dir.Client(rec.Host)
		if err != nil {
			return out, err
		}
		plan, err := PlanOf(rec)
		if err != nil {
			return out, err
		}
		rec.TakeOverVolumes, rec.OtherVolumes, rec.VolumesUnknown = s.stackVolumes(ctx, client, rec.Host, rec.StackID, plan, nil)
	}
	if err := rec.ConfirmTakeOver(in.TakeOverVolumes); err != nil {
		return out, err
	}
	out.Record = rec
	return s.send(ctx, in, out)
}

// notSent keeps a plan that waits for another person and discards any other
// that was not sent.
func (s *Service) notSent(stack store.StackID, rec *Record, why error) {
	if errors.Is(why, ErrNeedsApproval) {
		s.waits(rec)
		return
	}
	_ = s.Discard(stack, rec.RequestID)
}

// send applies out.Record, the plan just made from in, and waits for the
// answer. A plan it could not send is discarded, unless it waits for approval.
func (s *Service) send(ctx context.Context, in PlanInput, out AutomateResult) (AutomateResult, error) {
	rec := out.Record
	run, err := s.Apply(ctx, ApplyInput{Stack: in.Stack, RequestID: rec.RequestID, Host: in.Host, Actor: in.Actor, Variables: in.Variables, TakeOver: len(in.TakeOverVolumes) > 0, SendOptions: in.SendOptions})
	if err != nil {
		// Apply saves the record as sending only after every check passed, so an
		// error before that leaves a review nobody asked to keep. Records are only
		// deleted while they are reviewed, so a missing one was never sent.
		cur, lerr := s.Store.Load(in.Stack, rec.RequestID)
		switch {
		case errors.Is(lerr, ErrNotFound):
			return out, ErrReviewReplaced
		case lerr == nil && cur.State == StateReviewed:
			s.notSent(in.Stack, cur, err)
		default:
			out.Sent = true
		}
		return out, err
	}
	out.Sent = true
	for from := 0; !in.SentOnly; {
		p := run.Wait(ctx, from)
		from = p.Next
		if p.Done {
			break
		}
		if ctx.Err() != nil {
			break // the operation goes on; History reads its record
		}
	}
	if cur, lerr := s.Store.Load(in.Stack, rec.RequestID); lerr == nil {
		out.Record = cur
	} else if !errors.Is(lerr, ErrNotFound) {
		return out, lerr
	}
	return out, nil
}

// ErrNothingToUpdate means an update that was to skip when nothing is newer
// found nothing to change, and sent nothing.
var ErrNothingToUpdate = NewNotSent("nothing newer to update")

// unchanged reports a plan that certainly changes nothing: its images were
// pulled first, and the last deploy left nothing to settle. Jobs that changed do
// not count, as they are nothing newer.
func (s *Service) unchanged(in PlanInput, rec *Record) bool {
	plan, err := PlanOf(rec)
	if err != nil || !in.Pulled || rec.TakeOver {
		return false
	}
	for _, c := range plan.GetChanges() {
		if c.GetVerb() != "none" && c.GetVerb() != "keep" {
			return false
		}
	}
	records, err := s.Store.List(in.Stack)
	return err == nil && !Unsettled(records)
}
