package hostdeploy

import (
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
	// Refusal is Dill's refusal of the Apply call, when it gave one.
	Refused *Refused
}

// Automate does what a person does on the review page, without the person:
// it plans, applies the plan it just made and waits for the answer. It goes
// no further than a person could without a further word. A plan that needs the
// operator's take-over confirmation is discarded and ErrNeedsTakeOver is
// returned, and a stack with an unresolved request is refused with a
// BlockedError. Nothing is queued or retried.
//
// before is called once, after the plan is accepted and before anything is
// sent; if it fails, nothing is sent.
func (s *Service) Automate(ctx context.Context, in PlanInput, before func() error) (AutomateResult, error) {
	var out AutomateResult
	rec, err := s.Plan(ctx, in)
	if err != nil {
		return out, err
	}
	out.Record = rec
	if rec.TakeOver {
		_ = s.Discard(in.Stack, rec.RequestID)
		return out, ErrNeedsTakeOver
	}
	if before != nil {
		if err := before(); err != nil {
			_ = s.Discard(in.Stack, rec.RequestID)
			return out, err
		}
	}
	run, err := s.Apply(ctx, ApplyInput{Stack: in.Stack, RequestID: rec.RequestID, Host: in.Host, Actor: in.Actor, Variables: in.Variables})
	if err != nil {
		// Apply saves the record as sending only after every check passed, so an
		// error before that leaves a review nobody asked to keep.
		if cur, lerr := s.Store.Load(in.Stack, rec.RequestID); lerr == nil && cur.State == StateReviewed {
			_ = s.Discard(in.Stack, rec.RequestID)
		} else {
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
			if p.Refusal != nil {
				out.Refused = &Refused{p.Refusal}
			}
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
