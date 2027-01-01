package deploys

import (
	"cmp"
	"context"
	"errors"
	"log"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// Standing keeps who a request is from and says later whether they may still
// deploy. The Authenticator is one.
type Standing interface {
	Grant(context.Context) (auth.Grant, bool)
	Resume(context.Context, auth.Grant, store.StackID, time.Time) (context.Context, bool)
}

// ErrNoStanding means nobody is known to apply a plan for later.
var ErrNoStanding = hostdeploy.Named("cannot_wait", hostdeploy.NewNotSent("only a signed-in person can wait for a job"))

// ErrReplacedWait means newer work waits in the place of this.
var ErrReplacedWait = hostdeploy.Named(webhooks.ReasonReplaced, hostdeploy.NewNotSent("newer work waits for the stack's jobs"))

// Waiting is what waits at a stack for runs of its jobs.
type Waiting struct {
	// Review is the reviewed record a person chose to wait with; its Waits says
	// who and for what.
	Review *hostdeploy.Record
	// Deploy is automatic work, or nil.
	Deploy *Held
	// Ended is the newest review whose wait ended without its plan applied, with
	// the reason in WaitEnded, or nil.
	Ended *hostdeploy.Record
}

// Any reports whether anything waits.
func (w Waiting) Any() bool { return w.Review != nil || w.Deploy != nil }

// WaitForJobs marks a reviewed plan to be applied once the runs that hold it up
// have ended, after the checks Apply makes. pause is Apply's.
func (s *Service) WaitForJobs(ctx context.Context, stack *store.Stack, in hostdeploy.ApplyInput, pause bool) (*hostdeploy.Record, error) {
	host, deploys := s.Host(stack)
	if !deploys {
		return nil, hostdeploy.ErrNotDeployable
	}
	if s.standing == nil {
		return nil, ErrNoStanding
	}
	grant, ok := s.standing.Grant(ctx)
	if !ok {
		return nil, ErrNoStanding
	}
	in.Stack, in.Host, in.Seen = stack.ID, host, true
	var err error
	if in.Variables, err = s.Variables(stack.ID); err != nil {
		return nil, ErrVariables
	}
	// Nothing is marked where it could not be listed.
	if _, err := s.held.get(stack.ID); err != nil {
		return nil, err
	}
	unlock, err := s.held.listing(ctx, stack.ID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, err := s.Requests.MarkWaiting(ctx, in, hostdeploy.Wait{By: cmp.Or(auth.By(ctx), grant.User), Pause: pause, Person: grant})
	if err != nil {
		return nil, err
	}
	if err := s.listReview(ctx, stack.ID, rec.RequestID); err != nil {
		return nil, err
	}
	s.wakeWaits()
	return rec, nil
}

// listReview lists a review that was just marked. One that cannot be listed
// would never go on, so its wait ends.
func (s *Service) listReview(ctx context.Context, stack store.StackID, id string) error {
	err := s.held.change(stack, func(w *stackWaits) error {
		w.Review = id
		return nil
	})
	if err != nil {
		return errors.Join(err, s.Requests.EndWait(context.WithoutCancel(ctx), stack, id, "state_unavailable"))
	}
	return nil
}

// listMarked lists the reviews that are marked and not listed, as a Brine that
// stopped between the two left them.
func (s *Service) listMarked(ctx context.Context) {
	stacks, err := s.stacks.List()
	if err != nil {
		log.Printf("the stacks cannot be listed, so a review that waits may not go on: %v", err)
		return
	}
	for _, stack := range stacks {
		if err := s.listMarkedOf(ctx, stack.ID); err != nil && ctx.Err() == nil {
			log.Printf("stack %s: a review that waits could not be listed: %v", stack.Name, err)
		}
	}
}

func (s *Service) listMarkedOf(ctx context.Context, id store.StackID) error {
	unlock, err := s.held.listing(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	records, err := s.Records(id)
	if err != nil {
		return err
	}
	for _, rec := range records { // newest first
		if rec.Waits != nil && rec.State == hostdeploy.StateReviewed {
			return s.held.change(id, func(w *stackWaits) error {
				w.Review = rec.RequestID
				return nil
			})
		}
	}
	return nil
}

// Waiting is what waits at stack. What can no longer go on is not listed.
func (s *Service) Waiting(stack *store.Stack) (Waiting, error) {
	var out Waiting
	w, err := s.held.get(stack.ID)
	if err != nil {
		return out, err
	}
	if w.Review != "" {
		rec, err := s.Requests.Store.Load(stack.ID, w.Review)
		switch {
		case errors.Is(err, hostdeploy.ErrNotFound):
		case err != nil:
			return out, err
		case rec.Waits != nil && rec.State == hostdeploy.StateReviewed:
			out.Review = rec
		}
	}
	if out.Review == nil {
		if out.Ended, err = s.endedWait(stack); err != nil {
			return out, err
		}
	}
	if w.Deploy != nil && s.stillWanted(context.Background(), stack, w.Deploy) {
		out.Deploy = w.Deploy
	}
	return out, nil
}

// AsksAgain reports whether automatic work of stack waits to ask again after a
// "not now".
func (s *Service) AsksAgain(stack *store.Stack) bool {
	w, err := s.held.get(stack.ID)
	return err == nil && w.Deploy != nil && w.Deploy.NotNow && s.stillWanted(context.Background(), stack, w.Deploy)
}

// endedWait is the newest review that says why a wait ended. Of one that was
// replaced, the record that took its place says it.
func (s *Service) endedWait(stack *store.Stack) (*hostdeploy.Record, error) {
	records, err := s.Records(stack.ID)
	if err != nil {
		return nil, err
	}
	for _, rec := range records { // newest first
		if rec.State == hostdeploy.StateReviewed && rec.WaitEnded != "" && rec.WaitEnded != hostdeploy.WaitReplaced {
			return rec, nil
		}
	}
	return nil, nil
}

// ErrNothingWaits means there is no wait to cancel.
var ErrNothingWaits = hostdeploy.Named("nothing_waits", hostdeploy.NewNotSent("nothing waits for this stack"))

// CancelWait cancels what waits at stack, for by, who may deploy it.
func (s *Service) CancelWait(ctx context.Context, stack *store.Stack, by string) error {
	if role, ok := auth.ContextRole(ctx); ok && role < auth.RoleDeployer || !auth.MayStack(ctx, stack.ID, stack.CreatedAt) {
		return hostdeploy.ErrOwnerOnly
	}
	// No review is marked between reading what waits and ending it.
	unlock, err := s.held.listing(ctx, stack.ID)
	if err != nil {
		return err
	}
	defer unlock()
	was, err := s.Waiting(stack)
	if err != nil {
		return err
	}
	if !was.Any() {
		return ErrNothingWaits
	}
	if was.Review != nil {
		if err := s.Requests.EndWait(ctx, stack.ID, was.Review.RequestID, hostdeploy.WaitCancelled); err != nil {
			return err
		}
	}
	err = s.held.change(stack.ID, func(w *stackWaits) error {
		// What began to wait since it was read is cancelled with the rest.
		was.Deploy = w.Deploy
		// The next poll would ask for the commit again.
		if w.Deploy != nil && w.Deploy.Commit != "" {
			w.Skip = w.Deploy.Commit
		}
		w.Review, w.Deploy = "", nil
		return nil
	})
	if err != nil {
		return err
	}
	s.drop(ctx, stack, was.Deploy, hostdeploy.WaitCancelled)
	if was.Deploy != nil {
		if err := s.Requests.EndNotNow(ctx, stack.ID, was.Deploy.Host); err != nil {
			log.Printf("stack %s: the standing not now could not be ended: %v", stack.Name, err)
		}
	}
	log.Printf("stack %s: %s cancelled the wait for its jobs", stack.Name, by)
	return nil
}

// drop ends the request of automatic work that no longer waits.
func (s *Service) drop(ctx context.Context, stack *store.Stack, h *Held, why string) {
	switch {
	case h == nil:
	case h.Kind == HeldGit:
		s.NoteAutoDeploy(stack.ID, AutoDeployStatus{Commit: h.Commit, State: "refused", Reason: why, At: s.now()})
	default:
		if hooks := s.hooks(); hooks != nil {
			if err := hooks.DropWaiting(ctx, h.Request, why); err != nil {
				log.Printf("stack %s: a waiting request could not be ended: %v", stack.Name, err)
			}
		}
	}
}

func (s *Service) hooks() *webhooks.Service {
	if s.webhooks == nil {
		return nil
	}
	return s.webhooks()
}

// HoldWork has automatic work of stack wait. A newer one replaces an older one,
// and an older one is refused with ErrReplacedWait.
func (s *Service) HoldWork(ctx context.Context, stack *store.Stack, h Held) error {
	h.Since = s.now()
	if h.Asked.IsZero() {
		h.Asked = h.Since
	}
	var old *Held
	err := s.held.change(stack.ID, func(w *stackWaits) error {
		if had := w.Deploy; had != nil && (had.Kind != h.Kind || had.Request != h.Request) {
			if had.Asked.After(h.Asked) {
				return ErrReplacedWait
			}
			old = had
		}
		w.Deploy, w.Skip = &h, ""
		return nil
	})
	if err != nil {
		return err
	}
	// Git's status is replaced by the next thing it says.
	if old != nil && old.Kind == HeldRequest {
		s.drop(ctx, stack, old, webhooks.ReasonReplaced)
	}
	s.wakeWaits()
	return nil
}

// stillWanted reports whether what caused h is still there: the stack where it
// was, auto-deploy, and the request still waiting. What cannot be told is kept,
// and made again only with all its checks.
func (s *Service) stillWanted(ctx context.Context, stack *store.Stack, h *Held) bool {
	if on, deploys := s.Host(stack); !deploys || on != h.Host {
		return false
	}
	if errors.Is(s.Requests.NotMoving(ctx, stack.ID), hostdeploy.ErrStackMoving) {
		return false
	}
	if h.Kind == HeldGit {
		return s.AutoDeploys(stack)
	}
	hooks := s.hooks()
	if hooks == nil {
		return true
	}
	waits, err := hooks.RequestWaits(ctx, h.Request)
	return err != nil || waits
}
