package hostdeploy

import (
	"cmp"
	"context"
	"errors"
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
var ErrReviewReplaced = errors.New("the review was replaced before it was sent")

// Automate does what a person does on the review page, without the person:
// it plans, applies the plan it just made and waits for the answer. It goes
// no further than a person could without a further word. A plan that needs the
// operator's take-over confirmation is discarded and ErrNeedsTakeOver is
// returned, unless ctx names the volumes (WithTakeOverVolumes), and a stack with an unresolved request is refused with a
// BlockedError. Nothing is queued or retried.
//
// before is called once, after the plan is accepted and before anything is
// sent; if it fails, nothing is sent.
//
// A down whose Confirm is the stack's exact name may run by labels: a person
// typed that name to delete the stack and its containers, which is what a down
// by labels removes. Nothing automated has the name, so automation never runs
// by labels.
func (s *Service) Automate(ctx context.Context, in PlanInput, before func() error) (AutomateResult, error) {
	var out AutomateResult
	// A trigger has no person to read the review that acknowledges the broker's
	// labels.
	if in.AllowBrokerRemoval {
		return out, ErrBrokerRemoval
	}
	// A restore or an accept is only ever a person's: a trigger, a Git deploy
	// and a retry name no stack to confirm it.
	if len(in.Restore)+len(in.AcceptData) > 0 && (in.Confirm == "" || in.Confirm != in.Stack) {
		return out, ErrConfirmStack
	}
	a, _ := normalAction(in.Action)
	labels := a == ActionDown && !in.scoped() && in.Confirm != "" && in.Confirm == in.Stack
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
	if err != nil {
		return out, err
	}
	out.Record = rec
	if err := rec.ConfirmTakeOver(ctx); err != nil {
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
	var refused *Refused
	if errors.As(err, &refused) && refused.Refusal.GetReason() == ReasonDataUnknown {
		return nil
	}
	return err
}

// ApplyReviewedUpdate applies an update that was planned without a review page,
// by its request ID, and waits for the answer. Only an update is applied this
// way, and one that needs a take-over confirmation is not.
func (s *Service) ApplyReviewedUpdate(ctx context.Context, in PlanInput, requestID string) (AutomateResult, error) {
	var out AutomateResult
	rec, err := s.Store.Load(in.Stack, requestID)
	if err != nil {
		return out, err
	}
	if rec.ActionName() != ActionUpdate || rec.State != StateReviewed {
		return out, ErrNotReviewed
	}
	if TakeOverVolumes(ctx) != nil && rec.TakeOver {
		// The review may be old: the volumes named have to be the host's now.
		client, err := s.Dir.Client(rec.Host)
		if err != nil {
			return out, err
		}
		plan, err := PlanOf(rec)
		if err != nil {
			return out, err
		}
		rec.TakeOverVolumes, rec.OtherVolumes, rec.VolumesUnknown = stackVolumes(ctx, client, rec.Stack, plan, nil)
	}
	if err := rec.ConfirmTakeOver(ctx); err != nil {
		return out, err
	}
	out.Record = rec
	return s.send(ctx, in, out)
}

// send applies out.Record, the plan just made from in, and waits for the
// answer. A plan it could not send is discarded.
func (s *Service) send(ctx context.Context, in PlanInput, out AutomateResult) (AutomateResult, error) {
	rec := out.Record
	run, err := s.Apply(ctx, ApplyInput{Stack: in.Stack, RequestID: rec.RequestID, Host: in.Host, Actor: in.Actor, Variables: in.Variables, Confirm: in.Confirm, TakeOver: TakeOverVolumes(ctx) != nil, RestoreUnrecorded: in.RestoreUnrecorded, BeforeSend: in.BeforeSend, brokerMigration: in.brokerMigration})
	if err != nil {
		// Apply saves the record as sending only after every check passed, so an
		// error before that leaves a review nobody asked to keep. Records are only
		// deleted while they are reviewed, so a missing one was never sent.
		cur, lerr := s.Store.Load(in.Stack, rec.RequestID)
		switch {
		case errors.Is(lerr, ErrNotFound):
			return out, ErrReviewReplaced
		case lerr == nil && cur.State == StateReviewed:
			_ = s.Discard(in.Stack, rec.RequestID)
		default:
			out.Sent = true
		}
		return out, err
	}
	out.Sent = true
	from := 0
	for {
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

// PreviewBrokerRemoval is what the down that RemoveForBroker would send says
// it removes, for the broker page's review. It plans the same down, with the
// broker's labels acknowledged, and without them when no labelled container is
// left. The plan is never saved or sent; RemoveForBroker plans again when the
// person confirms. A down RemoveForBroker would refuse, of a stack Brine did not
// deploy, is refused here too, with the record. It does not check Confirm,
// deliberately: nothing is sent, and the page asks for the name afterwards.
func (s *Service) PreviewBrokerRemoval(ctx context.Context, in PlanInput) (*Record, error) {
	if in.Stack == "" || in.scoped() || in.Transient || in.AllowBrokerRemoval || (in.Action != "" && in.Action != ActionDown) {
		return nil, ErrBrokerRemoval
	}
	in.Action, in.Transient, in.AllowBrokerRemoval, in.brokerMigration = ActionDown, true, true, true
	rec, err := s.Plan(ctx, in)
	if errors.Is(err, ErrNotLabelled) {
		in.AllowBrokerRemoval, in.brokerMigration = false, false
		rec, err = s.Plan(ctx, in)
	}
	if err == nil && (rec.TakeOver || rec.NotDeployedByBrine) {
		return rec, ErrNotDeployedByBrine
	}
	return rec, err
}

// RemoveForBroker takes down a local stack that uses the retired secret broker,
// for the migration or removal a person reviewed on the broker page and
// confirmed with the stack's exact name, which in.Confirm carries. Its
// containers carry the broker's labels, which Dill refuses to take down
// without the acknowledgement, and the stack is protected, which refuses the
// acknowledgement everywhere else; only this path lets both through, and only
// for a down of the whole stack. The process quarantine and every other check
// of Plan and Apply still apply. A stack with no labelled container left is
// taken down without the acknowledgement. Brine does not clean up the broker's
// registrations here; the caller does that after the down.
func (s *Service) RemoveForBroker(ctx context.Context, in PlanInput) (AutomateResult, error) {
	var out AutomateResult
	if in.Stack == "" || in.Confirm != in.Stack {
		return out, ErrConfirmStack
	}
	if in.scoped() || in.Transient || (in.Action != "" && in.Action != ActionDown) {
		return out, ErrBrokerRemoval
	}
	in.Action, in.AllowBrokerRemoval, in.brokerMigration = ActionDown, true, true
	// Find out first, without saving anything, whether the down would be
	// refused, so a person's open review is not replaced by a request that is
	// then thrown away.
	probe := in
	probe.Transient = true
	pr, err := s.Plan(ctx, probe)
	if errors.Is(err, ErrNotLabelled) {
		in.AllowBrokerRemoval, in.brokerMigration = false, false
		probe.AllowBrokerRemoval, probe.brokerMigration = false, false
		pr, err = s.Plan(ctx, probe)
	}
	if err != nil {
		return out, err
	}
	if pr.TakeOver || pr.NotDeployedByBrine {
		out.Record = pr
		return out, ErrNotDeployedByBrine
	}
	rec, err := s.Plan(ctx, in)
	if err != nil {
		return out, err
	}
	out.Record = rec
	if rec.TakeOver || rec.NotDeployedByBrine {
		_ = s.Discard(in.Stack, rec.RequestID)
		return out, ErrNotDeployedByBrine
	}
	return s.send(ctx, in, out)
}
