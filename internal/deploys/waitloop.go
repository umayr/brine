package deploys

import (
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// A host is asked about a stack's runs at most every askEvery, and less often
// the longer it does not answer.
const (
	askEvery = 15 * time.Second
	askSlow  = 5 * time.Minute
)

// waiter is the loop that waits. Only it reads and writes next and pause.
type waiter struct {
	wake chan struct{}
	// now and after are the clock, which tests stand in for.
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
	// next is when a stack's host may be asked again, and pause how long it was
	// made to wait.
	next  map[store.StackID]time.Time
	pause map[store.StackID]time.Duration
	// going are the applies and passes the loop started.
	going sync.WaitGroup
}

func newWaiter() waiter {
	return waiter{wake: make(chan struct{}, 1), now: time.Now, after: time.After,
		next: map[store.StackID]time.Time{}, pause: map[store.StackID]time.Duration{}}
}

func (s *Service) now() time.Time { return s.waiter.now() }

func (s *Service) wakeWaits() {
	select {
	case s.waiter.wake <- struct{}{}:
	default:
	}
}

// RunWaits waits for the runs that hold work up until ctx ends, and starts again
// the jobs deploys stopped. Nothing is asked of a host while nothing waits.
func (s *Service) RunWaits(ctx context.Context) {
	defer s.waiter.going.Wait()
	s.listMarked(ctx)
	// Paired hosts are looked at once they are read.
	s.askStartDue(s.stacksOn(hostdeploy.LocalHost)...)
	for ctx.Err() == nil {
		again := s.startDueAsked(ctx)
		var timer <-chan time.Time
		at := s.waitPass(ctx)
		if at.IsZero() || !again.IsZero() && again.Before(at) {
			at = again
		}
		if !at.IsZero() {
			timer = s.waiter.after(max(0, at.Sub(s.now())))
		}
		select {
		case <-ctx.Done():
		case <-s.waiter.wake:
		case <-timer:
		}
	}
}

// waitPass does what is due, and says when the next is, or zero when nothing
// waits.
func (s *Service) waitPass(ctx context.Context) time.Time {
	var earliest time.Time
	for id := range s.held.all() {
		if ctx.Err() != nil {
			return time.Time{}
		}
		at := s.waitStack(ctx, id)
		if !at.IsZero() && (earliest.IsZero() || at.Before(earliest)) {
			earliest = at
		}
	}
	return earliest
}

// waitStack does what is due at one stack.
func (s *Service) waitStack(ctx context.Context, id store.StackID) time.Time {
	stack, err := s.stacks.Get(id)
	if errors.Is(err, store.ErrStackNotFound) {
		s.forgetWaits(ctx, &store.Stack{ID: id, Name: string(id)}, reasonStackGone)
		return time.Time{}
	}
	if err != nil {
		return s.now().Add(askSlow)
	}
	w, err := s.held.get(id)
	if err != nil {
		return time.Time{}
	}
	review, later := s.waitingReview(ctx, stack, w.Review)
	deploy := s.wanted(ctx, stack, w.Deploy)
	// What was told not now is made again in a while, whatever runs.
	var ask time.Time
	if deploy != nil && deploy.NotNow {
		ask = deploy.Since.Add(askSlow)
		if !s.now().Before(ask) {
			ask = s.now().Add(askEvery)
			if !s.Requests.Occupied(stack.ID, stack.CreatedAt) {
				s.again(ctx, stack, deploy)
			}
		}
		deploy = nil
	}
	if review == nil && deploy == nil {
		if later {
			return sooner(ask, s.now().Add(askEvery))
		}
		return ask
	}
	if at := s.waiter.next[id]; s.now().Before(at) {
		return sooner(ask, at)
	}
	s.waiter.next[id] = s.now().Add(askEvery)
	// A request under way holds the stack, and ends before anything is made.
	if s.Requests.Occupied(stack.ID, stack.CreatedAt) {
		return sooner(ask, s.waiter.next[id])
	}
	holding, running, err := s.currentRuns(ctx, stack)
	if err != nil {
		pause := min(max(askEvery, s.waiter.pause[id]*2), askSlow)
		s.waiter.pause[id], s.waiter.next[id] = pause, s.now().Add(pause)
		return sooner(ask, s.waiter.next[id])
	}
	delete(s.waiter.pause, id)
	over := func(runs []hostdeploy.HeldRun) bool {
		if len(runs) == 0 {
			return len(holding) == 0
		}
		return !slices.ContainsFunc(runs, func(h hostdeploy.HeldRun) bool { return running[h.ID] })
	}
	// One thing at a time: each would hold the stack against the next.
	switch {
	// A reviewed deploy goes on once a stack stopped for maintenance is back.
	case review != nil && over(review.Waits.Runs) && !s.maintained(stack):
		s.applyWaiting(ctx, stack, review)
	case deploy != nil && over(deploy.Runs):
		s.again(ctx, stack, deploy)
	}
	return sooner(ask, s.waiter.next[id])
}

// sooner is the earlier of two times, of which the zero one is never.
func sooner(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}

func (s *Service) currentRuns(ctx context.Context, stack *store.Stack) (map[string]hostdeploy.HeldRun, map[string]bool, error) {
	client, name, err := s.jobsClient(stack.ID)
	if err != nil {
		return nil, nil, err
	}
	return hostdeploy.CurrentRuns(ctx, client, name)
}

// forgetWaits drops all that waits at a stack that is gone.
func (s *Service) forgetWaits(ctx context.Context, stack *store.Stack, why string) {
	var was stackWaits
	err := s.held.change(stack.ID, func(w *stackWaits) error {
		was, *w = *w, stackWaits{}
		return nil
	})
	if err != nil {
		return
	}
	// A stack that is gone has no records left to mark.
	if was.Review != "" && why != reasonStackGone {
		if err := s.Requests.EndWait(ctx, stack.ID, was.Review, why); err != nil {
			log.Printf("stack %s: the end of a wait could not be saved: %v", stack.Name, err)
		}
	}
	s.drop(ctx, stack, was.Deploy, why)
}

// Why automatic work stopped waiting.
const (
	reasonStackGone = "stack_gone"
	reasonDropped   = "no_longer_wanted"
)

// wanted is h while it is still to be done, and drops it once it is not.
func (s *Service) wanted(ctx context.Context, stack *store.Stack, h *Held) *Held {
	if h == nil || s.stillWanted(ctx, stack, h) {
		return h
	}
	if s.unlist(stack.ID, h) {
		if h.Kind == HeldGit {
			s.NoteAutoDeploy(stack.ID, AutoDeployStatus{})
		} else {
			s.drop(ctx, stack, h, reasonDropped)
		}
	}
	return nil
}

// unlist takes h out of the store, unless newer work has its place.
func (s *Service) unlist(id store.StackID, h *Held) bool {
	err := s.held.change(id, func(w *stackWaits) error {
		if w.Deploy != h {
			return ErrReplacedWait
		}
		w.Deploy = nil
		return nil
	})
	return err == nil
}

// again has automatic work made again from the start.
func (s *Service) again(ctx context.Context, stack *store.Stack, h *Held) {
	if h.Kind == HeldRequest {
		hooks := s.hooks()
		if hooks == nil {
			return
		}
		// Not yet noted as waiting, or not stored: the next pass asks again.
		reason := webhooks.ReasonJobWaiting
		if h.NotNow {
			reason = webhooks.ReasonNotNow
		}
		if err := hooks.ResumeWaiting(ctx, h.Request, reason); err != nil {
			return
		}
		s.unlist(stack.ID, h)
		return
	}
	// Out of the store first: the pass skips a commit that is listed.
	if !s.unlist(stack.ID, h) {
		return
	}
	id := stack.ID
	s.waiter.going.Go(func() {
		if _, err := s.gitPass(ctx, id); err != nil && ctx.Err() == nil {
			log.Printf("stack %s: the auto-deploy that waited was not made: %v", id, s.Reason(err))
		}
		s.wakeWaits()
	})
}

// waitingReview is the record that waits, or nil. later is set while a send of it has
// no answer yet, which is read again.
func (s *Service) waitingReview(ctx context.Context, stack *store.Stack, id string) (rec *hostdeploy.Record, later bool) {
	if id == "" {
		return nil, false
	}
	unlist := func() {
		_ = s.held.change(stack.ID, func(w *stackWaits) error {
			if w.Review == id {
				w.Review = ""
			}
			return nil
		})
	}
	rec, err := s.Requests.Store.Load(stack.ID, id)
	switch {
	case errors.Is(err, hostdeploy.ErrNotFound):
		unlist()
		return nil, false
	case err != nil:
		return nil, true
	case rec.Waits == nil:
		unlist()
		return nil, false
	case rec.State == hostdeploy.StateReviewed:
		return rec, false
	case !rec.Final() && !rec.HostGone:
		return nil, true
	case s.Requests.Locked(stack.ID):
		// The loop waits for no stack: every other stack's work would wait with it.
		return nil, true
	case rec.JobsDeclined() == nil:
		if err := s.Requests.EndWait(ctx, stack.ID, id, ""); err != nil {
			return nil, true
		}
		unlist()
		return nil, false
	}
	// Declined over a run that came after the plan: it goes on waiting.
	unlock, ok := s.held.tryListing(stack.ID)
	if !ok {
		return nil, true
	}
	defer unlock()
	// Someone may have chosen to wait with another review meanwhile.
	if w, err := s.held.get(stack.ID); err != nil || w.Review != id {
		return nil, err == nil
	}
	again, err := s.Requests.WaitAgain(ctx, stack.ID, id)
	if err != nil {
		return nil, !errors.Is(err, hostdeploy.ErrNotReviewed)
	}
	if err := s.listReview(ctx, stack.ID, again.RequestID); err != nil {
		log.Printf("stack %s: a review could not go on waiting: %v", stack.Name, err)
	}
	return nil, true
}

// applyWaiting sends a review whose runs have ended, with the standing its person
// has now.
func (s *Service) applyWaiting(ctx context.Context, stack *store.Stack, rec *hostdeploy.Record) {
	wait, id := rec.Waits, rec.RequestID
	end := func(why string) {
		if err := s.Requests.EndWait(ctx, stack.ID, id, why); err != nil {
			log.Printf("stack %s: the end of a wait could not be saved: %v", stack.Name, err)
		}
	}
	var person context.Context
	ok := false
	if s.standing != nil {
		person, ok = s.standing.Resume(ctx, wait.Person, stack.ID, stack.CreatedAt)
	}
	if !ok {
		end(hostdeploy.WaitNotAsked)
		return
	}
	run, _, err := s.Apply(person, stack, hostdeploy.ApplyInput{RequestID: id, Actor: wait.Actor, TakeOver: wait.TakeOver,
		SendOptions: hostdeploy.SendOptions{Confirm: wait.Confirm, RestoreUnrecorded: wait.RestoreUnrecorded, StopRuns: wait.StopRuns, StopAnyway: wait.StopAnyway, Waited: true}}, wait.Pause)
	if held := hostdeploy.HeldBy(hostdeploy.AutomateResult{}, err); held != nil && !held.NotNow {
		if err := s.Requests.StillHeld(ctx, stack.ID, id, held.Runs); err != nil {
			log.Printf("stack %s: what a wait is for could not be saved: %v", stack.Name, err)
		}
		return
	}
	switch {
	case err == nil:
		s.waiter.going.Go(func() {
			for from := 0; ; {
				p := run.Wait(ctx, from)
				if from = p.Next; p.Done || ctx.Err() != nil {
					break
				}
			}
			s.wakeWaits()
		})
	case ctx.Err() != nil || mayPass(err):
		// The next pass tries again.
	case errors.Is(err, ErrVariables) || errors.Is(err, hostdeploy.ErrVariables):
		end("variables_changed")
	default:
		end(s.Reason(err))
	}
}

// mayPass is a refusal that goes away by itself.
func mayPass(err error) bool {
	if errors.Is(err, hostdeploy.ErrHostBusy) || errors.Is(err, hostdeploy.ErrNotReady) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch agentapi.ReasonOf(err) {
	case agentapi.ReasonBusy, agentapi.ReasonEngineUnavailable:
		return true
	}
	return false
}
