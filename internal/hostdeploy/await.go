package hostdeploy

import (
	"context"
	"errors"
	"time"

	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

// How long Await pauses between asking, growing from the first to the last, and
// how long it waits for one answer: the stack's lock is held that long.
const (
	awaitFirstPause = time.Second
	awaitLastPause  = 30 * time.Second
	awaitAnswer     = 10 * time.Second
)

// Occupied reports whether the stack made at born has work on it that ends by
// itself: a plan being made, or a request without an outcome yet. An unknown
// outcome is not: it waits for a person.
func (s *Service) Occupied(stack store.StackID, born time.Time) bool {
	if s.busy(stack) {
		return true
	}
	r, err := s.Store.UnresolvedSince(stack, born)
	return err == nil && r != nil && r.Outcome != OutcomeUnknown
}

// Locked reports whether the stack's lock is held, so that what would take it
// would wait.
func (s *Service) Locked(stack store.StackID) bool { return s.busy(stack) }

// SettleOpen asks once what became of the request of the stack made at born
// that has no outcome yet and that Brine is not driving, and saves the answer.
// It sends nothing. A host that cannot answer now leaves the request open.
func (s *Service) SettleOpen(ctx context.Context, stack store.StackID, born time.Time) {
	r, err := s.Store.UnresolvedSince(stack, born)
	if err != nil || r == nil || r.Outcome == OutcomeUnknown || s.Follow(stack, r.RequestID) != nil {
		return
	}
	s.ask(ctx, stack, r.RequestID)
}

// Await follows a sent request until nothing more will be learned of it: Dill
// gave a final answer, has no record of it, or its host or record is gone. It
// only asks, never sends, and waits however long the request runs or its host
// stays away. The record it returns may not be final, and is nil when it is
// gone. It returns an error only when ctx ends.
func (s *Service) Await(ctx context.Context, stack store.StackID, id string) (*Record, error) {
	for pause := awaitFirstPause; ; pause = min(2*pause, awaitLastPause) {
		// While Brine is driving the request, its run says when to look.
		if run := s.Follow(stack, id); run != nil {
			for from, done := 0, false; !done; {
				p := run.Wait(ctx, from)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				from, done = p.Next, p.Done
			}
		}
		rec, settled := s.ask(ctx, stack, id)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if settled {
			return rec, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pause):
		}
	}
}

// ask reads what became of a request, asking its host when the record does not
// say. settled is false when a later ask may learn more.
func (s *Service) ask(ctx context.Context, stack store.StackID, id string) (rec *Record, settled bool) {
	rec, err := s.Store.Load(stack, id)
	if err != nil {
		return nil, errors.Is(err, ErrNotFound)
	}
	if rec.State == StateReviewed || rec.Final() || rec.Fenced {
		return rec, true
	}
	ask, cancel := context.WithTimeout(ctx, awaitAnswer)
	defer cancel()
	fresh, found, err := s.Refresh(ask, stack, id, rec.Host)
	if fresh != nil {
		rec = fresh
	}
	var refused *Refused
	switch {
	case errors.Is(err, hosts.ErrNotFound), errors.As(err, &refused):
		return rec, true
	case err != nil:
		return rec, false
	}
	return rec, !found || rec.Final()
}
