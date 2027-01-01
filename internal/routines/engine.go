package routines

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// stopping is the Reason of a run that a person stopped while something was in
// flight or being planned. The run ends once that has.
const stopping = "stopping"

// unresolved is why an item is refused whose stack has an outcome that is not
// known, or waits for a second person.
const (
	unresolved = "unresolved"
	findOut    = "Find out what became of it first."
)

func (r Run) clone() Run {
	r.Items = slices.Clone(r.Items)
	return r
}

// end closes a run. What was not sent is not run; an item in flight stays
// Running until its request says how it ended. A run that ends while it is
// planned has done nothing, so that continuing it takes all of it.
func (r *Run) end(state State, reason string, now time.Time) {
	planning := r.State == Planning
	r.State, r.Reason, r.Ended = state, reason, now.UTC()
	for i, it := range r.Items {
		switch {
		case planning && (it.State == Planned || it.Settled()):
			r.Items[i].State, r.Items[i].Reason, r.Items[i].Words, r.Items[i].RequestID = NotRun, "", "", ""
		case it.State == Pending || it.State == Planned || (it.State == Running && it.RequestID == ""):
			r.Items[i].State = NotRun
		}
	}
}

// items are those of all of the routine's steps, in order.
func (r Routine) items() (out []Item) {
	for i, step := range r.Steps {
		for _, m := range step.On {
			out = append(out, Item{Step: i, Action: step.Action, Stack: cmp.Or(m.Name, string(m.Stack)), ID: m.Stack,
				Job: m.Job, OnFailure: step.OnFailure, State: Pending})
		}
	}
	return out
}

// target is what an item of a run of this routine acts on.
func (r Routine) target(it Item) Target {
	if it.Step < len(r.Steps) {
		for _, m := range r.Steps[it.Step].On {
			if m.Stack == it.ID && (it.Action != Job || m.Job == it.Job) {
				return m
			}
		}
	}
	return Target{Stack: it.ID, Name: it.Stack, Job: it.Job}
}

// begin puts a new run first, of all of the routine's items.
func (r *saved) begin(state State, cause Cause, now time.Time) *Run {
	run := &Run{ID: newID("run_"), Version: r.Routine.Version, Cause: cause, State: state, At: now.UTC(), Items: r.Routine.items()}
	r.Runs = append([]*Run{run}, r.Runs...)
	r.Runs = r.Runs[:min(len(r.Runs), history)]
	return run
}

// past are the items of the runs that run continues, oldest first.
func (r *saved) past(run *Run) (out []Item) {
	for range history {
		if run = r.run(run.Continues); run == nil {
			break
		}
		out = append(slices.Clone(run.Items), out...)
	}
	return out
}

// worker goes through one run in the background, after the request that asked
// for it has its answer.
type worker struct {
	*Service
	routine Routine
	// was is the run when the work began, and past the items of those before it.
	was  Run
	past []Item
}

func (s *Service) work(r *saved, run *Run) worker {
	return worker{s, r.Routine, run.clone(), r.past(run)}
}

// put writes one item down, reporting whether it was saved.
func (w worker) put(i int, it Item) bool {
	return w.set(w.routine.ID, w.was.ID, func(r *Run) { r.Items[i] = it })
}

func (w worker) end(state State, reason string) {
	w.set(w.routine.ID, w.was.ID, func(r *Run) { r.end(state, reason, w.now()) })
}

// halted reports whether a person stopped the run.
func (w worker) halted() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, err := w.lookup(w.routine.ID)
	if err != nil {
		return false // nothing can be written then, which ends the run
	}
	run := r.run(w.was.ID)
	return run != nil && run.Reason == stopping
}

// mayGoOn reports whether something more may be sent.
func (w worker) mayGoOn() bool { return w.life.Err() == nil && !w.halted() }

// Plan plans every item of a routine started by hand. It returns at once; the
// run is Planning until every item is planned.
func (s *Service) Plan(ctx context.Context, id string, who Person) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.plannable(id)
	if err != nil {
		return Run{}, err
	}
	return s.plan(ctx, r, who, "", nil)
}

// Continue plans what is left of a run that failed, was stopped or interrupted,
// as a new run. An item whose outcome is still not known is refused.
func (s *Service) Continue(ctx context.Context, id, run string, who Person) (Run, error) {
	was, err := s.continued(id, run)
	if err != nil {
		return Run{}, err
	}
	s.ask(ctx, id, &was, Running, Unknown)

	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.plannable(id)
	if err != nil {
		return Run{}, err
	}
	var left []Item
	for _, it := range was.Items {
		if it.Settled() {
			continue
		}
		next := Item{Step: it.Step, Action: it.Action, Stack: it.Stack, ID: it.ID, OnFailure: it.OnFailure, State: Pending}
		if it.Action == Job {
			next.Job = it.Job
		}
		// It is refused once all is planned. Until then it stays unknown, so
		// that a plan that is stopped does not make it one to send.
		if it.State == Running || it.State == Unknown {
			next.State, next.RequestID = Unknown, it.RequestID
		}
		left = append(left, next)
	}
	if r.run(run) == nil || r.Routine.Version != was.Version {
		return Run{}, ErrChanged
	}
	if len(left) == 0 {
		return Run{}, ErrNotContinuable
	}
	return s.plan(ctx, r, who, run, left)
}

// continued is the run of the routine that is to be continued, as it is now.
func (s *Service) continued(id, run string) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.plannable(id)
	if err != nil {
		return Run{}, err
	}
	found := r.run(run)
	switch {
	case found == nil:
		return Run{}, ErrNoRun
	case !found.CanContinue():
		return Run{}, ErrNotContinuable
	case found.Version != r.Routine.Version:
		return Run{}, ErrChanged
	}
	return found.clone(), nil
}

// plannable is the routine if it can be planned now. Callers hold s.mu.
func (s *Service) plannable(id string) (*saved, error) {
	if s.life.Err() != nil {
		return nil, errStopping
	}
	return s.idle(id)
}

// plan starts planning a new run, of items where it continues another. Callers
// hold s.mu.
func (s *Service) plan(ctx context.Context, r *saved, who Person, continues string, items []Item) (Run, error) {
	next := *r
	// A review nobody started is dropped.
	next.Runs = slices.DeleteFunc(slices.Clone(r.Runs), func(o *Run) bool { return o.State == Planned || o.State == Blocked })
	run := next.begin(Planning, ByPerson, s.now())
	run.Person, run.Continues = who, continues
	if continues != "" {
		run.Items = items
	}
	if err := s.change(r, next); err != nil {
		return Run{}, err
	}
	w := s.work(&next, run)
	s.wg.Go(func() { w.plan(context.WithoutCancel(ctx)) })
	return run.clone(), nil
}

// plan plans every item, also after one that is refused, until a person stops
// the run, which drops the reviews.
func (w worker) plan(ctx context.Context) {
	end, items := Planned, slices.Clone(w.was.Items)
	for i, it := range items {
		if w.life.Err() != nil {
			w.end(Interrupted, "")
			return
		}
		if w.halted() {
			break
		}
		if it.State == Pending {
			items[i] = w.does.Plan(ctx, w.was.Person, w.routine.target(it), it, before(w.past, items, i))
			w.put(i, items[i])
		}
		if items[i].State != Planned && !items[i].Settled() {
			end = Blocked
		}
	}
	stopped := false
	w.set(w.routine.ID, w.was.ID, func(r *Run) {
		if stopped = r.Reason == stopping; stopped {
			return
		}
		r.State = end
		for i := range r.Items {
			if r.Items[i].State == Unknown {
				r.Items[i].State, r.Items[i].Reason, r.Items[i].Words = Refused, unresolved, findOut
			}
		}
	})
	if !stopped {
		return
	}
	// While the run is still active, so that no later plan loses its reviews.
	for _, it := range items {
		if it.State == Planned && it.RequestID != "" {
			w.does.Discard(it)
		}
	}
	w.end(Stopped, "")
}

// Start sends a planned run, item by item. Only who planned it may, so that a
// stack that needs a second person waits for one on its own page. allowed is
// asked before every item whether they still may.
func (s *Service) Start(ctx context.Context, id, run string, who Person, allowed func() bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.plannable(id)
	if err != nil {
		return err
	}
	found := r.run(run)
	if found == nil {
		return ErrNoRun
	}
	if found.State != Planned || found.Person.By != who.By || found.Version != r.Routine.Version {
		return ErrNotPlanned
	}
	was := *found
	found.State, found.Person, found.At = Running, who, s.now().UTC()
	if err := s.write(); err != nil {
		*found = was
		return err
	}
	ctx = context.WithoutCancel(ctx)
	w := s.work(r, found)
	s.wg.Go(func() {
		w.send(func(it Item, b Before, sent func(string) bool) Item {
			switch {
			case it.State == UpToDate:
				return it
			case !allowed():
				it.State, it.Reason = Refused, "not_allowed"
				return it
			}
			return w.does.Apply(ctx, who, w.routine.target(it), it, b, func(id string) bool { return sent(id) && allowed() })
		})
	})
	return nil
}

// Halt is a person stopping a run: nothing more is sent, and what is in flight
// ends by itself. One that is being planned is planned no further.
func (s *Service) Halt(id, run string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(id)
	if err != nil {
		return err
	}
	found := r.run(run)
	switch {
	case found == nil:
		return ErrNoRun
	case found.State != Running && found.State != Planning:
		return ErrNotRunning
	}
	was := found.Reason
	found.Reason = stopping
	if err := s.write(); err != nil {
		found.Reason = was
		return err
	}
	return nil
}

// send does the items one after the other. Nothing is sent that could not first
// be written down, and nothing more to a stack once an item of it that the run
// went on from is not known to have ended.
func (w worker) send(do func(it Item, b Before, sent func(string) bool) Item) {
	items, failed := slices.Clone(w.was.Items), false
	open := map[store.StackID]bool{}
	for i, it := range items {
		switch {
		case w.life.Err() != nil:
			w.end(Interrupted, "")
			return
		case w.halted():
			w.end(Stopped, "")
			return
		}
		if open[it.ID] && !it.Settled() {
			it.State, it.Reason, it.Words = Refused, unresolved, findOut
			items[i] = it
			if !w.put(i, it) {
				w.end(Failed, "not_recorded")
				return
			}
			continue
		}
		sending := it
		if !it.Settled() {
			sending.State, sending.Started = Running, w.now().UTC()
		}
		if !w.put(i, sending) {
			w.put(i, it)
			w.end(Failed, "not_recorded")
			return
		}
		it.Started = sending.Started
		got := do(it, before(w.past, items, i), func(id string) bool {
			sending.RequestID = id
			return w.put(i, sending) && w.mayGoOn()
		})
		if got.State == Running && w.life.Err() == nil {
			got.State = Unknown // whether it happened is not known
		}
		if !got.Started.IsZero() && got.State != Running {
			got.Ended = w.now().UTC()
		}
		items[i] = got
		w.put(i, got)
		switch {
		case got.Settled():
		case got.State == Running:
			w.end(Interrupted, "")
			return
		case got.State == NotRun: // stopped before it was sent
			if w.life.Err() != nil {
				w.end(Interrupted, "")
			} else {
				w.end(Stopped, "")
			}
			return
		case got.OnFailure == GoOn && slices.Contains([]State{Failed, Refused, Unknown, Waiting}, got.State):
			failed = true
			open[got.ID] = open[got.ID] || got.State == Unknown || got.State == Waiting
		default:
			w.end(Failed, "")
			return
		}
	}
	if failed {
		w.end(Failed, "")
		return
	}
	w.end(Done, "")
}

// Schedule starts the scheduled routines as their times come, until ctx ends.
// It looks once a minute at what it holds in memory and asks no host.
func (s *Service) Schedule(ctx context.Context) {
	defer s.Stop()
	if !s.does.CanSchedule() {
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

// due starts or records each routine whose time has come, by the rules of a
// stack's schedule: up to an hour late, once a local day, never for a time
// before it was saved.
func (s *Service) due(ctx context.Context) {
	now := s.now()
	var missed []func()
	s.mu.Lock()
	// A file that cannot be read or written leaves nothing to start.
	_ = s.sync()
	for _, r := range slices.Clone(s.all) {
		if r.Routine.Schedule == nil || s.hidden(r) {
			continue
		}
		slot, err := r.Routine.Schedule.Latest(now)
		key := slot.Format("2006-01-02")
		if err != nil || !r.Routine.UpdatedAt.Before(slot) || r.Slot >= key {
			continue
		}
		reason := ""
		if now.Sub(slot) > webhooks.LateLimit {
			reason = webhooks.ReasonScheduleMissed
		} else if r.active() {
			reason = webhooks.ReasonScheduleBusy
		}
		// A review a person is reading stays.
		next := *r
		next.Slot = key
		run := next.begin(Running, BySchedule, now)
		if reason != "" {
			run.end(Skipped, reason, now)
		}
		if s.change(r, next) != nil {
			continue
		}
		w := s.work(&next, run)
		if reason != "" {
			missed = append(missed, func() { s.does.Missed(ctx, w.routine, reason) })
			continue
		}
		s.wg.Go(func() {
			w.send(func(it Item, b Before, sent func(string) bool) Item {
				return s.does.Schedule(s.life, w.routine, w.routine.target(it), it, b, sent)
			})
		})
	}
	s.mu.Unlock()
	for _, tell := range missed {
		tell()
	}
}
