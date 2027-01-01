package hostdeploy

import (
	"context"
	"slices"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// Wait marks a reviewed record that is applied once its runs have ended: who
// chose that, and what they confirmed with it. No variable's value is in it.
type Wait struct {
	By    string    `json:"by"`
	Since time.Time `json:"since"`
	// Runs are what it waits for.
	Runs []HeldRun `json:"runs"`

	Actor             string   `json:"actor"`
	Confirm           string   `json:"confirm,omitempty"`
	RestoreUnrecorded []string `json:"restore_unrecorded,omitempty"`
	StopRuns          []string `json:"stop_runs,omitempty"`
	StopAnyway        []string `json:"stop_anyway,omitempty"`
	TakeOver          bool     `json:"take_over,omitempty"`
	Pause             bool     `json:"pause_auto_deploy,omitempty"`
	// Person is who it is applied for, with the standing they have then.
	Person auth.Grant `json:"person"`
}

// The reasons a wait ended without its plan being applied, beside those of the
// refusal that ended it.
const (
	WaitCancelled = "cancelled"
	WaitReplaced  = "replaced"
	WaitNotAsked  = "may_no_longer_deploy"
)

// ErrNothingToWaitFor means no run holds the plan up.
var ErrNothingToWaitFor = Named("nothing_to_wait_for", NewNotSent("no job holds this up"))

// MarkWaiting marks a review as waiting for the runs that hold it up, after all
// the checks of Apply but the one for them. w says what was confirmed.
func (s *Service) MarkWaiting(ctx context.Context, in ApplyInput, w Wait) (*Record, error) {
	unlock, err := s.lockCtx(ctx, in.Stack)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, err := s.reviewed(ctx, in)
	if err != nil {
		return nil, err
	}
	if _, err := s.Request(rec, in.Variables); err != nil {
		return nil, err
	}
	plan, err := PlanOf(rec)
	if err != nil {
		return nil, ErrUnreadable
	}
	held := planHolds(plan)
	for _, id := range in.StopRuns {
		if !slices.ContainsFunc(plan.GetRuns(), func(r *agentapi.PlannedRun) bool { return r.GetRun() == id }) {
			return nil, &HeldError{Runs: held, Gone: true}
		}
	}
	w.Runs = slices.DeleteFunc(held, func(h HeldRun) bool { return h.CanStop() && slices.Contains(in.StopRuns, h.ID) })
	if len(w.Runs) == 0 {
		return nil, ErrNothingToWaitFor
	}
	if _, err := s.goingAnyway(rec, in.StopAnyway); err != nil {
		return nil, err
	}
	w.Actor, w.Confirm, w.RestoreUnrecorded, w.StopRuns, w.StopAnyway, w.TakeOver = in.Actor, in.Confirm, in.RestoreUnrecorded, in.StopRuns, in.StopAnyway, in.TakeOver
	w.Since = time.Now().UTC()
	// One review of a stack waits.
	if err := s.replaceWaiting(rec); err != nil {
		return nil, err
	}
	rec.Waits, rec.WaitEnded = &w, ""
	return rec, s.Store.Save(rec)
}

// replaceWaiting ends the wait of every other review of rec's stack, and names
// in rec, which it does not save, who had chosen it. The caller holds the
// stack's lock.
func (s *Service) replaceWaiting(rec *Record) error {
	all, err := s.Store.List(rec.StackID)
	if err != nil {
		return err
	}
	for _, o := range all {
		// One declined over a run that came later is about to wait again.
		if o.Waits == nil || o.RequestID == rec.RequestID || o.State != StateReviewed && o.JobsDeclined() == nil {
			continue
		}
		by := o.Waits.By
		if err := s.endWait(o, WaitReplaced); err != nil {
			return err
		}
		rec.ReplacedWait = by
	}
	return nil
}

func (s *Service) endWait(rec *Record, why string) error {
	rec.Waits, rec.WaitEnded = nil, why
	return s.Store.Save(rec)
}

// EndWait ends the wait of a record, if it has one, for the reason why.
func (s *Service) EndWait(ctx context.Context, stack store.StackID, id, why string) error {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := s.Store.Load(stack, id)
	if err != nil || rec.Waits == nil {
		return err
	}
	return s.endWait(rec, why)
}

// StillHeld keeps the runs a waiting record waits for now.
func (s *Service) StillHeld(ctx context.Context, stack store.StackID, id string, runs []HeldRun) error {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := s.Store.Load(stack, id)
	if err != nil || rec.Waits == nil || len(runs) == 0 {
		return err
	}
	w := *rec.Waits
	w.Runs = runs
	rec.Waits = &w
	return s.Store.Save(rec)
}

// WaitAgain has a review wait once more that was applied after its wait and
// declined over a run that came since. A request ID is sent once, so the review
// gets another.
func (s *Service) WaitAgain(ctx context.Context, stack store.StackID, id string) (*Record, error) {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return nil, err
	}
	defer unlock()
	old, err := s.Store.Load(stack, id)
	if err != nil {
		return nil, err
	}
	declined := old.JobsDeclined()
	if old.Waits == nil || declined == nil {
		return nil, ErrNotReviewed
	}
	again := reviewedAgain(old)
	w := *old.Waits
	if len(declined.Runs) > 0 {
		w.Runs = declined.Runs
	}
	again.Waits = &w
	if err := s.Store.Save(again); err != nil {
		return nil, err
	}
	return again, s.endWait(old, "")
}

// reviewedAgain is old, which was sent, as a review under a new request ID.
func reviewedAgain(old *Record) *Record {
	again := *old
	again.RequestID, again.decoded = NewRequestID(), nil
	again.State, again.Outcome, again.Reason, again.Result = StateReviewed, "", "", nil
	again.SentAt, again.Actor, again.AppliedByPerson, again.Held = nil, "", false, nil
	again.Anyway, again.NotNowSince = nil, time.Time{}
	again.Acknowledged, again.CancelRequestedAt = false, nil
	again.AfterSave, again.HostRemovals, again.HostUnknown = nil, nil, nil
	return &again
}
