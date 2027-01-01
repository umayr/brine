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

// begin puts a new run first, of all of the routine's items. The oldest runs
// that have ended go where there are too many: one under way is never cut.
func (r *saved) begin(state State, cause Cause, now time.Time) *Run {
	run := &Run{ID: newID("run_"), Version: r.Routine.Version, Cause: cause, State: state, At: now.UTC(), Items: r.Routine.items()}
	r.Runs = append([]*Run{run}, r.Runs...)
	for i := len(r.Runs) - 1; i > 0 && len(r.Runs) > history; i-- {
		if !r.Runs[i].Active() {
			r.Runs = slices.Delete(r.Runs, i, i+1)
		}
	}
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
	// resumed says that the run goes on after Brine restarted.
	resumed bool
}

func (s *Service) work(r *saved, run *Run) worker {
	return worker{Service: s, routine: r.Routine, was: run.clone(), past: r.past(run)}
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
	r := w.kept(w.routine.ID)
	if r == nil {
		return false // nothing can be written then, which ends the run
	}
	run := r.run(w.was.ID)
	return run != nil && run.Reason == stopping
}

// replaced reports whether the settings file has left the run behind: it has a
// routine of this one's name, after which no one can see the run or stop it, or
// it no longer has these steps.
func (w worker) replaced() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.sync() // what cannot be read or written leaves what is known
	r := w.kept(w.routine.ID)
	return r != nil && (w.hidden(r) || w.abandoned(r))
}

// mayGoOn reports whether something more may be sent.
func (w worker) mayGoOn() bool { return w.life.Err() == nil && !w.halted() && !w.replaced() }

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
	s.ask(ctx, id, &was, Running, Unknown, Waiting)

	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.plannable(id)
	if err != nil {
		return Run{}, err
	}
	var left []Item
	for _, it := range was.Items {
		if it.Settled() && !it.undone() {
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
	w.discard(items)
	w.end(Stopped, "")
}

// discard drops the reviews of the items that were not sent.
func (s *Service) discard(items []Item) {
	for _, it := range items {
		if it.State == Planned && it.RequestID != "" {
			s.does.Discard(it)
		}
	}
}

// withdraw takes off the queue what of the items is only queued.
func (s *Service) withdraw(items []Item) {
	for _, it := range items {
		if it.State == Running && it.RequestID != "" {
			s.does.Withdraw(it)
		}
	}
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
	w, ctx := s.work(r, found), context.WithoutCancel(ctx)
	s.wg.Go(func() { w.attended(ctx, who, allowed) })
	return nil
}

// attended sends what is left of a run that a person started or answered, as
// them.
func (w worker) attended(ctx context.Context, who Person, allowed func() bool) {
	w.send(func(it Item, b Before, sent func(Item) bool) Item {
		switch {
		case it.State == UpToDate:
			return it
		case !allowed():
			it.State, it.Reason = Refused, "not_allowed"
			return it
		}
		still := func(now Item) bool { return sent(now) && allowed() }
		if w.routine.Host != "" {
			return w.does.Maintain(ctx, who, w.routine.Host, w.routine.target(it), it, still)
		}
		return w.does.Apply(ctx, who, w.routine.target(it), it, b, still)
	})
}

// unattended sends what is left of a run as the stacks' schedules do.
func (w worker) unattended() {
	w.send(func(it Item, b Before, sent func(Item) bool) Item {
		return w.does.Schedule(w.life, w.routine, w.routine.target(it), it, b, sent)
	})
}

// Halt is a person stopping a run: nothing more is sent, what is only queued is
// taken off the queue, and what is further ends by itself. One that is being
// planned is planned no further, and one that asks is ended.
func (s *Service) Halt(id, run string) error {
	reviews, sent, err := s.halt(id, run)
	s.discard(reviews)
	s.withdraw(sent)
	return err
}

// halt is Halt but for the reviews to drop and the requests to take off the
// queue, whose items it returns.
func (s *Service) halt(id, run string) (reviews, sent []Item, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.find(id)
	if err != nil {
		return nil, nil, err
	}
	return s.haltRun(r, run)
}

// haltRun stops a run of r. Callers hold s.mu.

// haltRun is halt of one run of r. Callers hold s.mu.
func (s *Service) haltRun(r *saved, run string) (reviews, sent []Item, err error) {
	found := r.run(run)
	switch {
	case found == nil:
		return nil, nil, ErrNoRun
	case found.State == Asking:
		reviews, err = s.endAsking(found)
		return reviews, nil, err
	case found.State != Running && found.State != Planning:
		return nil, nil, ErrNotRunning
	}
	was := found.Reason
	found.Reason = stopping
	if err := s.write(); err != nil {
		found.Reason = was
		return nil, nil, err
	}
	return nil, found.clone().Items, nil
}

// endAsking stops a run that asks, and returns its items as they were. Callers
// hold s.mu.
func (s *Service) endAsking(run *Run) ([]Item, error) {
	was := run.clone()
	run.end(Stopped, "", s.now())
	if err := s.write(); err != nil {
		*run = was
		return nil, err
	}
	return was.Items, nil
}

// Answer is a person's word to a run that asks: Again, Skip or End. q names the
// question it answers, and an answer to any other is refused. Whoever answers
// is who the rest of a run started by hand is sent as, and allowed is asked
// before every item whether they still may.
func (s *Service) Answer(ctx context.Context, id, run string, q Question, answer string, who Person, allowed func() bool) error {
	if answer != Again && answer != Skip && answer != End {
		return Invalid("Answer " + Again + ", " + Skip + " or " + End + ".")
	}
	s.mu.Lock()
	_, found, err := s.asking(id, run, q)
	var it Item
	if err == nil {
		it = found.Items[q.Item]
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	// What became of it is asked first, so that nothing that happened is sent
	// again. A plan that waited may have been approved and sent meanwhile.
	now := it
	if it.RequestID != "" && (answer == Again || answer == Skip && it.State == Waiting) {
		now = s.does.Outcome(ctx, it)
	}
	if answer == Again && now.State == Waiting && it.RequestID != "" {
		// The older plan goes first, so that only one waits. One that was sent
		// just now stays, and is read again.
		s.does.Discard(it)
		now = s.does.Outcome(ctx, it)
	}
	if answer == Again {
		switch {
		case now.State == Running:
			return ErrStillRunning
		case it.State == Unknown && now.State == Unknown:
			return ErrStillUnknown
		}
	}

	if answer == End {
		reviews, err := s.answeredStop(id, run, q)
		s.discard(reviews)
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, found, err := s.asking(id, run, q)
	if err != nil {
		return err
	}
	was := found.clone()
	found.State = Running
	if found.Cause == ByPerson {
		found.Person = who
	}
	// A plan that waited and was sent has an outcome of its own, which is the
	// item's: no second plan is made for it.
	ran := it.State == Waiting && (now.State == Succeeded || now.State == Failed || now.State == Unknown)
	next := &found.Items[q.Item]
	if ran {
		now.Ended = s.now().UTC()
		*next = now
	}
	switch {
	case answer == Skip:
		next.Passed = true
	case now.Settled():
		*next = now
		next.Passed = true
	case ran:
		// It did not succeed, which is asked about.
		found.State = Asking
		found.Question = Question{Number: found.Question.Number + 1, Item: q.Item}
	default:
		next.State = found.unsent()
		next.Reason, next.Words, next.RequestID, next.Crashed = "", "", "", false
		next.Started, next.Ended = time.Time{}, time.Time{}
	}
	next.Retried = next.Retried || answer == Again
	if err := s.write(); err != nil {
		*found = was
		return err
	}
	w, ctx := s.work(r, found), context.WithoutCancel(ctx)
	switch {
	case found.State == Asking:
		s.wg.Go(func() { s.does.Asked(ctx, w.routine, w.was) })
	case found.Cause == ByPerson:
		s.wg.Go(func() { w.attended(ctx, who, allowed) })
	default:
		s.wg.Go(w.unattended)
	}
	return nil
}

// answeredStop ends the run that asks q.
func (s *Service) answeredStop(id, run string, q Question) ([]Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, found, err := s.asking(id, run, q)
	if err != nil {
		return nil, err
	}
	return s.endAsking(found)
}

// asking is the run that asks q. Callers hold s.mu.
func (s *Service) asking(id, run string, q Question) (*saved, *Run, error) {
	if s.life.Err() != nil {
		return nil, nil, errStopping
	}
	r, err := s.find(id)
	if err != nil {
		return nil, nil, err
	}
	found := r.run(run)
	switch {
	case found == nil:
		return nil, nil, ErrNoRun
	case found.State != Asking || found.Question != q || q.Item < 0 || q.Item >= len(found.Items) || s.abandoned(r):
		return nil, nil, ErrNotAsked
	}
	return r, found, nil
}

// unsent is the state of an item of the run that is still to be sent.
func (r Run) unsent() State {
	if r.Cause == ByPerson {
		return Planned
	}
	return Pending
}

// away is the Reason of a run that was running when Brine stopped, and that Brine
// came back to too late to go on with.
const away = "away_too_long"

// leave ends a run that is not gone on with. What was under way is read for its
// outcome as the run is looked at.
func (w worker) leave(reason string) {
	w.withdraw(w.was.Items)
	w.end(Interrupted, reason)
}

// Resume goes on with the runs that were running when Brine stopped, if that is
// no longer ago than a schedule may be late, and asks again what runs ask, which
// wait however long. It returns at once.
func (s *Service) Resume(ctx context.Context) {
	s.mu.Lock()
	// A file that cannot be read or written leaves nothing to go on with.
	_ = s.sync()
	var running, asking, abandoned, late []worker
	for _, r := range s.all {
		for _, run := range r.Runs {
			restarted := run.State == Running && slices.Contains(s.left, run.ID)
			switch {
			case (restarted || run.State == Asking) && s.abandoned(r):
				abandoned = append(abandoned, s.work(r, run))
			// One that a person stopped ends as stopped.
			case restarted && run.Reason != stopping && s.now().Sub(run.latest()) > webhooks.LateLimit:
				late = append(late, s.work(r, run))
			case run.State == Asking && !s.hidden(r):
				asking = append(asking, s.work(r, run))
			// A hidden routine's run too, which is ended as interrupted.
			case restarted:
				w := s.work(r, run)
				w.resumed = true
				running = append(running, w)
			}
		}
	}
	s.left = nil
	s.mu.Unlock()
	for _, w := range abandoned {
		w.leave("")
	}
	for _, w := range late {
		w.leave(away)
	}
	for _, w := range asking {
		s.does.Asked(ctx, w.routine, w.was)
	}
	for _, w := range running {
		if w.was.Cause != ByPerson {
			s.wg.Go(w.unattended)
			continue
		}
		who := w.was.Person
		as, ok := s.does.Resume(ctx, who)
		if !ok {
			w.end(Interrupted, "not_allowed")
			continue
		}
		s.wg.Go(func() {
			w.attended(context.WithoutCancel(as), who, func() bool {
				_, ok := s.does.Resume(ctx, who)
				return ok
			})
		})
	}
}

// Webhook starts a run as a schedule does, for a request to the routine's
// address, and gives the run's ID.
func (s *Service) Webhook(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.plannable(id)
	if err != nil {
		return "", err
	}
	// A review a person is reading stays.
	next := *r
	run := next.begin(Running, ByWebhook, s.now())
	if err := s.change(r, next); err != nil {
		return "", err
	}
	s.wg.Go(s.work(&next, run).unattended)
	return run.ID, nil
}

// send does the items that the run has not gone on from, one after the other.
// Nothing is sent that could not first be written down, and nothing more to a
// stack once an item of it that the run went on from is not known to have
// ended. When Brine stops, the run is left as it is written, to go on after.
func (w worker) send(do func(it Item, b Before, sent func(Item) bool) Item) {
	items, failed := slices.Clone(w.was.Items), false
	open := map[store.StackID]bool{}
	for i, it := range items {
		if !it.Passed {
			switch {
			case w.life.Err() != nil:
				return
			// One queued before a restart may still be there.
			case w.halted():
				w.withdraw(items[i : i+1])
				w.end(Stopped, "")
				return
			case w.replaced():
				w.withdraw(items[i : i+1])
				w.end(Interrupted, "")
				return
			}
			switch {
			case open[it.ID] && !it.Settled():
				it.State, it.Reason, it.Words, it.Passed = Refused, unresolved, findOut, true
			default:
				var more bool
				if it, more = w.one(items, i, do); !more {
					return
				}
			}
			items[i] = it
			if !w.after(i, it) {
				return
			}
		}
		if it.undone() {
			failed = true
			open[it.ID] = open[it.ID] || it.State == Unknown || it.State == Waiting
		}
	}
	if failed {
		w.end(Failed, "")
		return
	}
	w.end(Done, "")
}

// after writes down how an item ended together with what follows it, so that a
// restart finds both or neither. It reports whether the run goes on.
func (w worker) after(i int, it Item) bool {
	switch {
	case !it.short() || it.OnFailure == GoOn || it.Passed:
		it.Passed = true
		if !w.put(i, it) {
			w.end(Failed, "not_recorded")
			return false
		}
		return true
	case it.OnFailure == Ask:
		var run Run
		written := w.set(w.routine.ID, w.was.ID, func(r *Run) {
			r.Items[i] = it
			// A person who has stopped the run is not asked.
			if r.Reason == stopping {
				r.end(Stopped, "", w.now())
			} else {
				r.State = Asking
				r.Question = Question{Number: r.Question.Number + 1, Item: i}
			}
			run = r.clone()
		})
		if written && run.State == Asking {
			w.does.Asked(context.WithoutCancel(w.life), w.routine, run)
		}
		return false
	}
	w.set(w.routine.ID, w.was.ID, func(r *Run) {
		r.Items[i] = it
		r.end(Failed, "", w.now())
	})
	return false
}

// one sends items[i], or waits for it where it is in flight. It reports false
// where the run goes no further: it has ended, or it is left to go on after a
// restart.
func (w worker) one(items []Item, i int, do func(it Item, b Before, sent func(Item) bool) Item) (Item, bool) {
	it := items[i]
	ahead := before(w.past, items, i)
	ahead.Resumed = w.resumed
	// In flight when Brine stopped.
	if it.State == Running {
		if it.RequestID != "" {
			got := w.does.Outcome(w.life, it)
			if got.State == Running {
				got = w.does.Await(w.life, got)
			}
			if got.State != NotRun {
				return w.ended(i, got)
			}
			// A stop took it off the queue: it is not made anew.
			if w.halted() {
				w.put(i, got)
				w.end(Stopped, "")
				return got, false
			}
			// A reviewed plan is sent as it is. Any other request is made anew.
			if w.was.Cause != ByPerson || it.Action == Job || it.Action == Backup || w.routine.Host != "" {
				w.does.Discard(it)
				it.RequestID = ""
			}
		}
		// What has no request, or one that was never sent, is sent now.
		it.State = w.was.unsent()
	}
	sending := it
	if !it.Settled() {
		sending.State, sending.Started = Running, w.now().UTC()
	}
	if !w.put(i, sending) {
		w.put(i, it)
		w.end(Failed, "not_recorded")
		return it, false
	}
	it.Started = sending.Started
	got := do(it, ahead, func(now Item) bool {
		sending.RequestID, sending.Changes, sending.Job = now.RequestID, now.Changes, now.Job
		return w.put(i, sending) && w.mayGoOn()
	})
	// Refused or not run says that nothing was sent, which a stop of Brine may
	// be the only reason for.
	if got.State == NotRun || got.State == Refused && w.life.Err() != nil {
		switch {
		case w.life.Err() != nil:
			it.State, it.RequestID, it.Started = w.was.unsent(), "", time.Time{}
			w.put(i, it)
		case w.replaced():
			w.put(i, got)
			w.end(Interrupted, "")
		default:
			w.put(i, got)
			w.end(Stopped, "")
		}
		return got, false
	}
	return w.ended(i, got)
}

// ended is an item once Brine has stopped asking how it ends. What is not
// known as Brine stops is asked again after.
func (w worker) ended(i int, got Item) (Item, bool) {
	stopping := w.life.Err() != nil
	if stopping && got.RequestID != "" && (got.State == Running || got.State == Unknown) {
		got.State, got.Reason, got.Words = Running, "", ""
		w.put(i, got)
		return got, false
	}
	if got.State == Running {
		got.State = Unknown // whether it happened is not known
	}
	if !got.Started.IsZero() {
		got.Ended = w.now().UTC()
	}
	return got, true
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
		s.wg.Go(w.unattended)
	}
	s.mu.Unlock()
	for _, tell := range missed {
		tell()
	}
}
