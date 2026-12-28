package runs

import (
	"context"
	"slices"
	"time"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// begin puts a new execution first.
func (r *saved) begin(state State, now time.Time) *Execution {
	e := &Execution{ID: newID("exec_"), RunVersion: r.Run.Version, Action: r.Run.Action, State: state, At: now.UTC()}
	for _, m := range r.Run.Order() {
		e.Steps = append(e.Steps, Step{Stack: store.TmpName(m.Stack), State: Pending})
	}
	r.Executions = append([]*Execution{e}, r.Executions...)
	r.Executions = r.Executions[:min(len(r.Executions), history)]
	return e
}

// Plan plans every step of a run started by hand. It returns at once; the
// execution is Planning until every step is planned.
func (s *Service) Plan(ctx context.Context, id string, who Person) (Execution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.Err() != nil {
		return Execution{}, errStopping
	}
	r, err := s.idle(id)
	if err != nil {
		return Execution{}, err
	}
	next := *r
	// A review nobody started is dropped.
	next.Executions = slices.DeleteFunc(slices.Clone(r.Executions), func(o *Execution) bool { return o.State == Planned || o.State == Blocked })
	e := next.begin(Planning, s.now())
	e.Person = who
	if err := s.change(r, next); err != nil {
		return Execution{}, err
	}
	w := worker{s, r.Run, e.clone()}
	s.wg.Go(func() { w.plan(context.WithoutCancel(ctx)) })
	return e.clone(), nil
}

// Start sends a planned execution, step by step. Only who planned it may, so
// that a stack that needs a second person waits for one on its own page.
// allowed is asked before every step whether they still may.
func (s *Service) Start(ctx context.Context, id, execution string, who Person, allowed func() bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.life.Err() != nil {
		return errStopping
	}
	r, err := s.idle(id)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(r.Executions, func(e *Execution) bool { return e.ID == execution })
	if i < 0 {
		return ErrNotFound
	}
	e := r.Executions[i]
	if e.State != Planned || e.Person.By != who.By || e.RunVersion != r.Run.Version {
		return ErrNotPlanned
	}
	was := *e
	e.State, e.Person, e.At = Running, who, s.now().UTC()
	if err := s.write(); err != nil {
		*e = was
		return err
	}
	ctx = context.WithoutCancel(ctx)
	w := worker{s, r.Run, e.clone()}
	s.wg.Go(func() {
		w.send(func(m Member, step Step, sent func(string)) Step {
			switch {
			case step.State == UpToDate:
				return step
			case !allowed():
				return step.As(Refused, "not_allowed")
			}
			return s.steps.Apply(ctx, who, w.run.Action, m, step, sent)
		})
	})
	return nil
}

// worker goes through one execution of a run in the background, after the
// request that asked for it has its answer.
type worker struct {
	*Service
	run Run
	// was is the execution when the work began.
	was Execution
}

// put writes one step down, reporting whether it was saved.
func (w worker) put(i int, step Step) bool {
	return w.set(w.run.ID, w.was.ID, func(e *Execution) { e.Steps[i] = step })
}

func (w worker) end(state State, reason string) {
	w.set(w.run.ID, w.was.ID, func(e *Execution) { e.end(state, reason, w.now()) })
}

// plan plans every step, also after one that is refused.
func (w worker) plan(ctx context.Context) {
	end := Planned
	for i, m := range w.run.Order() {
		if w.life.Err() != nil {
			w.end(Interrupted, "")
			return
		}
		step := w.steps.Plan(ctx, w.was.Person, w.run.Action, m)
		if step.State != Planned && !step.settled() {
			end = Blocked
		}
		w.put(i, step)
	}
	w.set(w.run.ID, w.was.ID, func(e *Execution) { e.State = end })
}

// send does the steps one after the other and stops at the first that did not
// succeed. Nothing is sent that could not first be written down.
func (w worker) send(do func(m Member, step Step, sent func(string)) Step) {
	for i, m := range w.run.Order() {
		if w.life.Err() != nil {
			w.end(Interrupted, "")
			return
		}
		step := w.was.Steps[i]
		sending := step
		if !step.settled() {
			sending.State = Running
		}
		if !w.put(i, sending) {
			w.put(i, step)
			w.end(Stopped, "not_recorded")
			return
		}
		step = do(m, step, func(id string) {
			sending.RequestID = id
			w.put(i, sending)
		})
		end := Stopped
		if step.State == Running {
			if w.life.Err() != nil {
				end = Interrupted
			} else {
				step.State = Unknown // whether it happened is not known
			}
		}
		w.put(i, step)
		if !step.settled() {
			w.end(end, "")
			return
		}
	}
	w.end(Done, "")
}

// Schedule starts the scheduled runs as their times come, until ctx ends. It
// looks once a minute at what it holds in memory and asks no host.
func (s *Service) Schedule(ctx context.Context) {
	defer s.Stop()
	if !s.steps.CanSchedule() {
		<-ctx.Done()
		return
	}
	for {
		s.due(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(s.now().Truncate(time.Minute).Add(time.Minute))):
		}
	}
}

// due starts or records each run whose daily time has come, by the rules of a
// stack's schedule: up to an hour late, once a local day, never for a time
// before it was saved.
func (s *Service) due(ctx context.Context) {
	now := s.now()
	var missed []func()
	s.mu.Lock()
	for _, r := range s.all {
		if r.Run.Schedule == nil {
			continue
		}
		slot, err := r.Run.Schedule.Latest(now)
		key := slot.Format("2006-01-02")
		if err != nil || !r.Run.UpdatedAt.Before(slot) || r.Slot >= key {
			continue
		}
		reason := ""
		if now.Sub(slot) > webhooks.LateLimit {
			reason = webhooks.ReasonScheduleMissed
		} else if _, err := s.idle(r.Run.ID); err != nil {
			reason = webhooks.ReasonScheduleBusy
		}
		// A review a person is reading stays.
		next := *r
		next.Slot = key
		e := next.begin(Running, now)
		e.Scheduled = true
		if reason != "" {
			e.end(Skipped, reason, now)
		}
		if s.change(r, next) != nil {
			continue
		}
		w := worker{s, r.Run, e.clone()}
		if reason != "" {
			missed = append(missed, func() { s.steps.Missed(ctx, w.run, reason) })
			continue
		}
		s.wg.Go(func() {
			w.send(func(m Member, _ Step, sent func(string)) Step { return s.steps.Schedule(s.life, w.run, m, sent) })
		})
	}
	s.mu.Unlock()
	for _, tell := range missed {
		tell()
	}
}
