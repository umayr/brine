package deploys

import (
	"cmp"
	"context"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// An update pulls the images on the stack's host through its agent, then plans
// with pull policy never, so the review shows exactly what will change and an
// apply pulls nothing. Nothing is recreated before the review is applied.

// Update is an update before it is planned.
type Update struct {
	// In is what it will be planned with. Choices are set in it.
	In    hostdeploy.PlanInput
	Pulls hostdeploy.UpdatePulls

	stack *store.Stack
	probe *hostdeploy.Record // the plan of the stack as it is
}

// UpdateReview is an update that was pulled, where it could be, and planned.
type UpdateReview struct {
	Record *hostdeploy.Record
	Pulls  hostdeploy.UpdatePulls
	// Unsettled: the last deploy did not succeed, so a plan without changes does
	// not mean the stack is up to date.
	Unsettled bool
}

// Discover asks the host, without saving anything, what an update would pull.
// The plan's checks, an unresolved request among them, apply before any image is
// fetched. notes is as for Source. takeOver is as for
// hostdeploy.PlanInput.TakeOverVolumes, here and below.
func (s *Service) Discover(ctx context.Context, id store.StackID, by string, notes *[]string, takeOver ...string) (*Update, error) {
	// An update pulls before its plan is seen, and with saved logins, so nothing
	// that only an agent has named is pulled, for a person neither.
	held := func() error {
		return cmp.Or(s.Requests.NotMoving(ctx, id), s.Requests.AgentSourceHeld(id))
	}
	if err := held(); err != nil {
		return nil, err
	}
	stack, err := s.stacks.Get(id)
	if err != nil {
		return nil, err
	}
	in := hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionUpdate, TakeOverVolumes: takeOver}
	if err := s.fill(ctx, stack, &in, notes); err != nil {
		return nil, err
	}
	// A plain up, so that the plan reports each image's own pull policy.
	probe := in
	probe.Transient, probe.Action = true, hostdeploy.ActionUp
	rec, err := s.Requests.Plan(ctx, probe)
	if err != nil {
		return nil, err
	}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return nil, err
	}
	pulls, err := hostdeploy.PullsOf(plan)
	if err != nil {
		return nil, err
	}
	// A draft may have been accepted before the source was read.
	if err := held(); err != nil {
		return nil, err
	}
	return &Update{In: in, Pulls: pulls, stack: stack, probe: rec}, nil
}

// PlanUpdate pulls the images and saves the plan to review. Any pull that does
// not finish stops the update before the plan. progress, when set, is told of
// each step.
func (s *Service) PlanUpdate(ctx context.Context, u *Update, logins []engine.RegistryPullCredentials, progress func(string)) (*hostdeploy.Record, error) {
	if err := s.pull(ctx, u, logins, progress); err != nil {
		return nil, err
	}
	return s.Requests.Plan(ctx, u.In)
}

// KeepPulled has an update that is planned again, to change a choice, keep to
// the images pulled for the review it replaces.
func (s *Service) KeepPulled(u *Update, request string) {
	if request == "" {
		return
	}
	rec, err := s.Requests.Store.Load(u.In.Stack, request)
	u.In.Pulled = err == nil && rec.Host == u.In.Host && rec.State == hostdeploy.StateReviewed && rec.PulledFirst()
}

// UpdatePull is the first step of an update made without the page: pull, then
// plan, and save the plan to be applied by its request ID. A plan that needs a
// take-over confirmation is discarded. rollback makes the plan put the previous
// containers back if it fails, and remove makes it delete the expired snapshots
// it lists.
func (s *Service) UpdatePull(ctx context.Context, id store.StackID, by string, logins []engine.RegistryPullCredentials, rollback, remove bool, takeOver ...string) (UpdateReview, error) {
	u, err := s.Discover(ctx, id, by, nil, takeOver...)
	if err != nil {
		return UpdateReview{}, err
	}
	if remove {
		u.In.RemoveSnapshots = hostdeploy.Must
	}
	if rollback {
		u.In.Rollback = hostdeploy.Must
	}
	return s.reviewUpdate(ctx, u, logins)
}

// reviewUpdate pulls and plans an update that nobody sees the review of. There
// is nobody to confirm a take-over, so one that needs it is not pulled either.
func (s *Service) reviewUpdate(ctx context.Context, u *Update, logins []engine.RegistryPullCredentials) (UpdateReview, error) {
	if err := u.probe.ConfirmTakeOver(u.In.TakeOverVolumes); err != nil {
		return UpdateReview{}, err
	}
	if err := s.pull(ctx, u, logins, nil); err != nil {
		return UpdateReview{}, err
	}
	rec, err := s.planSeen(ctx, u.In)
	if err != nil {
		return UpdateReview{}, err
	}
	return s.review(rec, u.Pulls, u.In.TakeOverVolumes)
}

// review is a plan that was saved, or why it needs a person; it is then
// forgotten.
func (s *Service) review(rec *hostdeploy.Record, pulls hostdeploy.UpdatePulls, takeOver []string) (UpdateReview, error) {
	if err := rec.ConfirmTakeOver(takeOver); err != nil {
		s.Discard(rec.StackID, rec.RequestID)
		return UpdateReview{}, err
	}
	return UpdateReview{Record: rec, Pulls: pulls, Unsettled: s.Unsettled(rec.StackID)}, nil
}

// ApplyUpdate is the second step: it applies the update UpdatePull planned.
func (s *Service) ApplyUpdate(ctx context.Context, id store.StackID, by, requestID string, takeOver ...string) (hostdeploy.AutomateResult, error) {
	in, _, err := s.input(ctx, id, hostdeploy.PlanInput{Actor: by, Action: hostdeploy.ActionUpdate, TakeOverVolumes: takeOver})
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return s.Requests.ApplyReviewed(ctx, in, requestID)
}

// Discard forgets a plan that has nothing to apply.
func (s *Service) Discard(stack store.StackID, requestID string) {
	_ = s.Requests.Discard(stack, requestID)
}

// UnattendedUpdate is an update for triggers and schedules: it pulls on the
// stack's host, saves data as a review would, and applies, with rollback as the
// stack's setting chooses. An image that needs a login Brine has not saved stops
// it, as there is nobody to give one. It sends nothing when nothing is newer, or
// when the stack is stopped.
func (s *Service) UnattendedUpdate(ctx context.Context, id store.StackID, by string, before func() error) (hostdeploy.AutomateResult, error) {
	stack, err := s.stacks.Get(id)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if err := s.leaveStopped(ctx, stack); err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	return s.unattendedUpdate(ctx, id, by, nil, before)
}

// unattendedUpdate is UnattendedUpdate of a stack that runs. adjust, when set,
// may refuse or change what is pulled and planned, knowing the plan of the stack
// as it is.
func (s *Service) unattendedUpdate(ctx context.Context, id store.StackID, by string, adjust func(*Update) error, before func() error) (hostdeploy.AutomateResult, error) {
	var none hostdeploy.AutomateResult
	u, err := s.Discover(ctx, id, by, nil)
	if err != nil {
		return none, err
	}
	if err := u.probe.NeedsTakeOver(); err != nil {
		return none, err
	}
	u.In.SkipUnchanged = true
	if adjust != nil {
		if err := adjust(u); err != nil {
			return none, err
		}
	}
	if err := s.pull(ctx, u, nil, nil); err != nil {
		return none, err
	}
	return s.unattended(ctx, u.stack, u.In, before)
}

// UpdateOfStopped is UnattendedUpdate for a routine that stopped the stack
// itself: being stopped does not keep it from its update.
func (s *Service) UpdateOfStopped(ctx context.Context, id store.StackID, by string, before func() error) (hostdeploy.AutomateResult, error) {
	stack, err := s.stacks.Get(id)
	if err != nil {
		return hostdeploy.AutomateResult{}, err
	}
	if why, _ := s.UpdateState(ctx, stack); why != StackStopped {
		return s.UnattendedUpdate(ctx, id, by, before)
	}
	return s.unattendedUpdate(ctx, id, by, nil, before)
}

// leaveStopped refuses an unattended update of a stack that is not to be updated.
func (s *Service) leaveStopped(ctx context.Context, st *store.Stack) error {
	switch why, _ := s.UpdateState(ctx, st); why {
	case StackNotRead:
		return ruleStop("host_unavailable")
	case StackStopped, StackNoContainers:
		return ruleStop(webhooks.ReasonStackStopped)
	}
	return nil
}
