package agents

import (
	"context"
	"slices"
	"sync"
	"time"
)

// turn lets one draft be evaluated at a time, on this machine and on every host:
// how much memory a recipe takes cannot be bounded well, so two are never at it
// together. A person goes before every agent that waits.
type turn struct {
	mu      sync.Mutex
	taken   bool
	waiting []waiter
}

type waiter struct {
	person bool
	ready  chan struct{}
}

// personWait is how long a person waits: an agent's check or plan may be under
// way, and no agent starts another before they had their turn.
const personWait = planTime + 5*time.Second

func (t *turn) enter(ctx context.Context, person bool) (leave func(), err error) {
	wait := checkTime
	if person {
		wait = personWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	t.mu.Lock()
	if !t.taken {
		t.taken = true
		t.mu.Unlock()
		return t.leave, nil
	}
	w := waiter{person, make(chan struct{})}
	t.waiting = append(t.waiting, w)
	t.mu.Unlock()
	select {
	case <-w.ready:
		return t.leave, nil
	case <-ctx.Done():
	}
	t.mu.Lock()
	i := slices.Index(t.waiting, w)
	if i >= 0 {
		t.waiting = slices.Delete(t.waiting, i, i+1)
	}
	t.mu.Unlock()
	if i < 0 { // it was given the turn just now
		t.leave()
	}
	return nil, errBusy
}

// leave gives the turn to the person who waited longest, or else to the agent.
func (t *turn) leave() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.waiting) == 0 {
		t.taken = false
		return
	}
	i := max(0, slices.IndexFunc(t.waiting, func(w waiter) bool { return w.person }))
	close(t.waiting[i].ready)
	t.waiting = slices.Delete(t.waiting, i, i+1)
}

// try takes the turn if nobody has it, without waiting.
func (t *turn) try() (leave func(), ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.taken {
		return nil, false
	}
	t.taken = true
	return t.leave, true
}

// TryDraft takes the turn at evaluating files that nobody has accepted, for a
// person who compares theirs and is told that it is busy rather than waiting. In
// it they have as long as an agent's plan, which is what others wait out. done
// gives the turn back; ok is false while another draft has it.
func (s *Service) TryDraft(ctx context.Context) (in context.Context, done func(), ok bool) {
	leave, ok := s.turn.try()
	if !ok {
		return nil, nil, false
	}
	in, cancel := context.WithTimeout(ctx, planTime)
	return in, func() { cancel(); leave() }, true
}
