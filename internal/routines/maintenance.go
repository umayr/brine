package routines

// A host's maintenance is Stop all and Bring back. Each is a run of a routine
// that no one saves: one step, which goes on after a failure and never asks.
// It is kept under the host, with what Stop all stopped, which is written down
// before anything is sent.

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"
)

// ErrNothing is a Stop all with no stack to stop, and a Bring back with none to
// start.
var ErrNothing = errors.New("there is nothing to stop or bring back")

// Maintenance is what is kept of a host's maintenance.
type Maintenance struct {
	// Stopped is what Stop all stopped and has not been brought back, and At
	// when it was last pressed.
	Stopped []Target
	At      time.Time
	// Run is the last Stop all or Bring back, or nil.
	Run *Run
}

func maintenanceID(host string) string { return "host_" + host }

// maintenance is what is kept of the host, or nil. Callers hold s.mu.
func (s *Service) maintenance(host string) (*saved, error) {
	if err := s.sync(); err != nil {
		return nil, err
	}
	r, err := s.lookup(maintenanceID(host))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return r, err
}

// Maintenance is what is kept of the host's maintenance.
func (s *Service) Maintenance(host string) (Maintenance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.maintenance(host)
	if err != nil || r == nil {
		return Maintenance{}, err
	}
	out := Maintenance{Stopped: slices.Clone(r.Stopped), At: r.StoppedAt}
	if len(r.Runs) > 0 {
		run := r.Runs[0].clone()
		out.Run = &run
	}
	return out, nil
}

// Held is what is kept of the stack, as identity names it, where Stop all has
// stopped it and it has not been brought back. While the routines cannot be
// read, every stack may be such a one.
func (s *Service) Held(identity string) (Target, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return Target{}, true
	}
	for _, r := range s.all {
		if i := slices.IndexFunc(r.Stopped, func(m Target) bool { return m.Identity == identity }); i >= 0 {
			return r.Stopped[i], true
		}
	}
	return Target{}, false
}

// Maintain starts a Stop all (the action Stop) or a Bring back (Start) of the
// host's targets, one after the other in their order, as who. It returns at
// once. allowed is asked before every stack whether they still may.
func (s *Service) Maintain(ctx context.Context, host, action string, targets []Target, who Person, allowed func() bool) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.Err() != nil {
		return Run{}, errStopping
	}
	r, err := s.maintenance(host)
	if err != nil {
		return Run{}, err
	}
	switch {
	case r != nil && r.active():
		return Run{}, ErrActive
	case len(targets) == 0:
		return Run{}, ErrNothing
	}
	next := saved{}
	if r != nil {
		next = *r
	}
	next.Routine = Routine{ID: maintenanceID(host), Host: host, Version: next.Routine.Version + 1,
		Steps: []Step{{Action: action, On: targets, OnFailure: GoOn}}}
	if action == Stop {
		// What an earlier Stop all stopped stays, but what is to be stopped
		// again runs, and is noted as it runs now.
		next.Stopped = slices.DeleteFunc(slices.Clone(next.Stopped), func(m Target) bool {
			return slices.ContainsFunc(targets, func(t Target) bool { return t.Stack == m.Stack })
		})
		next.Stopped = append(next.Stopped, targets...)
		next.StoppedAt = s.now().UTC()
	}
	next.Runs = nil
	run := next.begin(Running, ByPerson, s.now())
	run.Person = who
	for i := range run.Items {
		run.Items[i].State = Planned
	}
	if r == nil {
		err = s.keep(append(slices.Clip(s.all), &next))
	} else {
		err = s.change(r, next)
	}
	if err != nil {
		return Run{}, err
	}
	w, ctx := s.work(&next, run), context.WithoutCancel(ctx)
	s.wg.Go(func() { w.attended(ctx, who, allowed) })
	return run.clone(), nil
}

// HaltMaintenance stops the host's Stop all or Bring back: nothing more is
// sent, and what is in flight ends by itself.
func (s *Service) HaltMaintenance(host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.maintenance(host)
	switch {
	case err != nil:
		return err
	case r == nil || len(r.Runs) == 0:
		return ErrNotRunning
	}
	_, _, err = s.haltRun(r, r.Runs[0].ID)
	return err
}

// Dismiss forgets what Stop all stopped, once nothing of it is in flight.
func (s *Service) Dismiss(host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.maintenance(host)
	switch {
	case err != nil || r == nil:
		return err
	case r.active():
		return ErrActive
	}
	return s.keep(slices.DeleteFunc(slices.Clone(s.all), func(o *saved) bool { return o == r }))
}

// note keeps the request of the item as the one that last stopped the stack, or
// tried to start it.
func (m *Target) note(it Item) {
	if it.RequestID != "" {
		m.Since, m.SinceAt = it.RequestID, cmp.Or(it.Ended, it.Started)
	}
}

// settle takes out of what is stopped what the run says is not, and notes the
// request that each stop, and each start that did not work, was sent with.
func (r *saved) settle(run *Run) {
	of := func(m Target, action string) (Item, bool) {
		i := slices.IndexFunc(run.Items, func(it Item) bool { return it.ID == m.Stack && it.Action == action })
		if i < 0 {
			return Item{}, false
		}
		return run.Items[i], true
	}
	// A new slice, as a view may still hold the one there was.
	var stopped []Target
	for _, m := range r.Stopped {
		if it, ok := of(m, Stop); ok {
			if it.State == Refused || it.State == NotRun {
				if m.Earlier != nil {
					back := *m.Earlier
					back.Earlier = m.Earlier // for the next time the run is written
					stopped = append(stopped, back)
				}
				continue
			}
			m.note(it)
		}
		if it, ok := of(m, Start); ok {
			if it.Settled() {
				continue
			}
			// Otherwise Bring back's own start would count as somebody else's.
			if it.State == Failed || it.State == Unknown {
				m.note(it)
			}
		}
		stopped = append(stopped, m)
	}
	r.Stopped = stopped
}
