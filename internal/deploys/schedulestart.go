package deploys

// One due time of one job, and what a save's has in common with it. The host's
// records say whether it was dealt with, and are read just before anything is
// sent.

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

// scheduleActor is who the records say started a job by its schedule.
const scheduleActor = "schedule"

// Why a due time did not start, besides what a refusal says.
const (
	whyMissed = "missed"      // the late limit passed with nothing tried
	whyRuns   = "job_running" // the job, or one it runs after, still ran
	whyHeld   = "held_for_deploy"
	whyBusy   = "stack_busy"
	whyOpen   = "request_unresolved"
	whyNotNow = "not_now" // a service said it may not be stopped
	// A job of a stack stopped for maintenance would find its services down.
	whyMaintenance = webhooks.ReasonMaintenance
)

// ending is what becomes of a due time.
type ending int

const (
	endStarted ending = iota
	endSkipped        // left out, which nobody needs to hear of
	endMissed         // too late, or refused for good
	endAgain          // asked again
	endGone           // the job is not due any more
)

// due is one due time of one job of a stack, or of the save of one service.
type due struct {
	stack *store.Stack
	host  string
	job   string
	// save says that job is a service whose data is saved.
	save bool
	at   time.Time
	// late is set once the late limit has passed, and before is why the time was
	// not started at the last try, unless it was held back: that is no reason to
	// have missed it.
	late   bool
	before string
}

// startDueJob deals with the job's newest due time, at most two of a host at
// once.
func (s *Service) startDueJob(ctx context.Context, id store.StackID, job string) {
	stack, on, deploys, release, ok := s.dueStack(ctx, id, []string{job}, false)
	if !ok {
		return
	}
	defer release()
	d, ok := s.newDue(stack, on, job, false)
	if !ok {
		return
	}
	end, why := endMissed, "host_not_deployable"
	if deploys {
		end, why = s.tryDue(ctx, d)
	}
	if ctx.Err() == nil {
		s.endDue(d, end, why)
	}
}

// dueStack is the stack of due jobs, or of due saves, with one of its host's
// places taken, which release gives back. ok is false where nothing is to be
// done with them now.
func (s *Service) dueStack(ctx context.Context, id store.StackID, names []string, save bool) (stack *store.Stack, on string, deploys bool, release func(), ok bool) {
	stack, err := s.stacks.Get(id)
	if errors.Is(err, store.ErrStackNotFound) {
		s.forgetSchedules(id)
		return
	}
	if err != nil {
		// Asked again: nothing else would bring it up.
		for _, name := range names {
			key := dueKey{id, name, save}
			at := s.dueAt(key)
			s.sched.mu.Lock()
			s.sched.retries[key] = retry{due: at, at: s.now().Add(askSlow), why: "state_unavailable"}
			s.sched.mu.Unlock()
		}
		return
	}
	_, deploys = s.Host(stack)
	on = s.scheduleHost(stack)
	place := on
	if save {
		place = "save " + on
	}
	if release, ok = s.startSlot(ctx, place); !ok {
		return
	}
	e := s.schedules.get(id)
	if !e.Born.Equal(stack.CreatedAt) || e.Host != on {
		// Of another stack or host: nothing of it runs here.
		s.schedules.note(id, func(e *scheduledStack) { e.of(stack, on) })
		s.askSchedules(id)
		release()
		return stack, on, deploys, nil, false
	}
	return stack, on, deploys, release, true
}

// newDue is the newest due time of a job or save, if it has one to be dealt with.
// A time before it that was still being tried is given up.
func (s *Service) newDue(stack *store.Stack, on, name string, save bool) (due, bool) {
	key := dueKey{stack.ID, name, save}
	j := s.schedules.get(stack.ID).kind(save)[name]
	at, _ := s.dueSlot(j, s.now())
	if at.IsZero() {
		return due{}, false
	}
	d := due{stack: stack, host: on, job: name, save: save, at: at, late: s.now().Sub(at) > jobclock.LateLimit(j.Schedule)}
	s.sched.mu.Lock()
	last, tried := s.sched.retries[key]
	s.sched.mu.Unlock()
	switch {
	case !tried:
	case last.due.Equal(at) && last.why != whyHeld:
		d.before = last.why
	case last.due.Before(at) && last.due.After(j.Done) && last.why != whyHeld:
		// The next time came while the one before was still being tried. One
		// that a job kept a save from is left out, as at the late limit.
		end := endMissed
		if save && last.why == whyRuns {
			end = endSkipped
		}
		s.endDue(due{stack: stack, host: on, job: name, save: save, at: last.due}, end, last.why)
	}
	return d, true
}

// dueAt is the due time of a job or save as noted, or zero.
func (s *Service) dueAt(key dueKey) time.Time {
	at, _ := s.dueSlot(s.schedules.get(key.stack).kind(key.save)[key.name], s.now())
	return at
}

// startSlot waits for one of the host's starts.
func (s *Service) startSlot(ctx context.Context, on string) (release func(), ok bool) {
	s.sched.mu.Lock()
	slots := s.sched.slots[on]
	if slots == nil {
		slots = make(chan struct{}, startsPerHost)
		s.sched.slots[on] = slots
	}
	s.sched.mu.Unlock()
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, true
	case <-ctx.Done():
		return nil, false
	}
}

// tryDue starts the job for its due time, unless it was dealt with or cannot be.
func (s *Service) tryDue(ctx context.Context, d due) (ending, string) {
	if s.maintained(d.stack) {
		return endSkipped, whyMaintenance
	}
	if s.waitsForRun(d.stack.ID, d.job) {
		return d.held()
	}
	// A start without an answer is asked about before another is sent.
	open, _, err := s.startUnanswered(ctx, d.stack, d.host, d.job)
	switch {
	case err != nil:
		return d.failed(err, s.Reason(err))
	case open:
		return d.later(whyOpen)
	case !d.late && s.Requests.Occupied(d.stack.ID, d.stack.CreatedAt):
		return d.later(whyBusy)
	}
	list, err := s.Jobs(ctx, d.stack.ID)
	if err != nil {
		return d.failed(err, s.Reason(err))
	}
	s.takeSchedules(d.stack, d.host, list)
	if !s.stillDue(d) {
		return endGone, ""
	}
	// The host answered, so the list has the job: it has a schedule.
	status := list.Jobs[slices.IndexFunc(list.Jobs, func(j host.JobStatus) bool { return j.Name == d.job })]
	runs, err := s.JobRuns(ctx, d.stack.ID, d.job)
	if err != nil {
		return d.failed(err, s.Reason(err))
	}
	records, err := s.Records(d.stack.ID)
	if err != nil {
		return d.failed(err, "state_unavailable")
	}
	switch {
	case ranBySchedule(runs, d.at) || startedBySchedule(records, d.job, d.at):
		return endStarted, ""
	case d.late:
		return endMissed, cmp.Or(d.before, whyMissed)
	case status.Current != nil:
		return endSkipped, whyRuns
	case s.schedules.unread():
		return endMissed, "schedule_state_unavailable"
	}
	return s.sendDue(ctx, d)
}

// later asks again, or gives the time up once it is too late.
func (d due) later(why string) (ending, string) {
	if d.late {
		// A save that a job kept waiting until now is left out, not missed.
		if d.save && d.before == whyRuns {
			return endSkipped, whyRuns
		}
		return endMissed, cmp.Or(d.before, why)
	}
	return endAgain, why
}

// held leaves the time out for what waits for the job: it would never get its
// turn.
func (d due) held() (ending, string) {
	if d.late && d.before == whyNotNow {
		return endMissed, whyNotNow
	}
	if d.late {
		return endSkipped, whyHeld
	}
	return endAgain, whyHeld
}

// failed is what comes of a try that failed for why: a host that gave no answer,
// or says it is busy, is asked again, and any other refusal is final.
func (d due) failed(err error, why string) (ending, string) {
	if noAnswer(err) || mayPass(err) || errors.Is(err, ErrHostSilent) || errors.Is(err, hostdeploy.ErrReviewReplaced) || goesAway(hostdeploy.ReasonOf(err)) {
		return d.later(why)
	}
	if d.late {
		why = cmp.Or(d.before, why)
	}
	return endMissed, why
}

// goesAway is a reason of Dill's to decline that goes away by itself.
func goesAway(reason host.Reason) bool {
	switch reason {
	case host.ReasonStackBusy, host.ReasonEngineUnavailable, host.ReasonReviewChanged:
		return true
	}
	return false
}

// stillDue reports whether the time is still to be dealt with: a pause, a changed
// schedule or a changed zone may have come meanwhile.
func (s *Service) stillDue(d due) bool {
	e := s.schedules.get(d.stack.ID)
	if !e.Born.Equal(d.stack.CreatedAt) || e.Host != d.host {
		return false
	}
	at, _ := s.dueSlot(e.kind(d.save)[d.job], s.now())
	return at.Equal(d.at)
}

// ranBySchedule reports whether the host keeps a run that a schedule asked for
// at or after at.
func ranBySchedule(runs []host.JobRunRecord, at time.Time) bool {
	return slices.ContainsFunc(runs, func(r host.JobRunRecord) bool { return scheduledSince(at, &r) })
}

// startedBySchedule reports whether Brine's records have a scheduled start of job
// that the host took at or after at. The host's clock may be behind Brine's.
func startedBySchedule(records []*hostdeploy.Record, job string, at time.Time) bool {
	return slices.ContainsFunc(records, func(r *hostdeploy.Record) bool {
		name, _ := r.Job()
		return r.Scheduled && r.ActionName() == hostdeploy.ActionJobStart && name == job &&
			r.Outcome == hostdeploy.OutcomeSucceeded && !r.Sent().Before(at)
	})
}

// sendDue starts the job as last deployed, as Run now does, with the same
// refusals.
func (s *Service) sendDue(ctx context.Context, d due) (ending, string) {
	// Why the plan is not sent after all.
	heldBack, notDue := errors.New("a deploy waits for this job"), errors.New("the job is not due any more")
	var sent func(started bool)
	audit := func() func(bool) {
		if s.auditStart == nil {
			return func(bool) {}
		}
		return s.auditStart(d.stack, d.job)
	}
	out, err := s.automate(ctx, d.stack.ID, hostdeploy.PlanInput{Actor: scheduleActor, Action: hostdeploy.ActionJobStart, Job: d.job, Deployed: true,
		SendOptions: hostdeploy.SendOptions{Scheduled: true},
		// The plan names the jobs that run before this one.
		Check: func(rec *hostdeploy.Record) error {
			switch {
			case s.maintained(d.stack): // Stop all came since tryDue asked
				return ErrMaintained
			case !s.stillDue(d):
				return notDue
			case s.waitsForRun(d.stack.ID, chainOf(rec, d.job)...):
				return heldBack
			}
			return nil
		}}, func() error {
		sent = audit()
		return nil
	})
	_, failed := Started(out, err)
	var end ending
	var why string
	switch {
	case failed == nil:
		end = endStarted
	case errors.Is(err, ErrMaintained):
		end, why = endSkipped, whyMaintenance
	case errors.Is(err, notDue):
		end = endGone
	case errors.Is(err, heldBack):
		end, why = d.held()
	case errors.Is(failed, ErrJobRunning):
		end, why = endSkipped, whyRuns
	default:
		why = s.Reason(failed)
		if reason := hostdeploy.ReasonOf(failed); reason != "" {
			why = string(reason)
		}
		end, why = d.failed(failed, why)
	}
	switch {
	case sent != nil:
		sent(failed == nil)
	case end == endMissed:
		audit()(false)
	}
	return end, why
}

// chainOf are job and the jobs its plan runs before it.
func chainOf(rec *hostdeploy.Record, job string) []string {
	jobs := []string{job}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil {
		return jobs
	}
	for _, change := range plan.GetChanges() {
		if change.GetResource().GetKind() == string(host.JobRun) {
			jobs = append(jobs, change.GetResource().GetName())
		}
	}
	return jobs
}

// waitsForRun reports whether a deploy or a person's reviewed plan waits for a
// run of one of jobs.
func (s *Service) waitsForRun(id store.StackID, jobs ...string) bool {
	w, err := s.held.get(id)
	if err != nil {
		return false // nothing waits while it cannot be read
	}
	// Without the runs named, it waits for every one.
	waits := func(runs []hostdeploy.HeldRun) bool {
		return len(runs) == 0 || slices.ContainsFunc(runs, func(h hostdeploy.HeldRun) bool { return slices.Contains(jobs, h.Job) })
	}
	if w.Deploy != nil && !w.Deploy.NotNow && waits(w.Deploy.Runs) {
		return true
	}
	if w.Review == "" {
		return false
	}
	rec, err := s.Requests.Store.Load(id, w.Review)
	if errors.Is(err, hostdeploy.ErrNotFound) {
		return false
	}
	return err != nil || rec.Waits != nil && waits(rec.Waits.Runs)
}

// endDue notes what became of a due time.
func (s *Service) endDue(d due, end ending, why string) {
	key := dueKey{d.stack.ID, d.job, d.save}
	s.sched.mu.Lock()
	if end == endAgain {
		last := s.sched.retries[key]
		if !last.due.Equal(d.at) {
			last = retry{due: d.at}
		}
		last.pause = min(max(askEvery, 2*last.pause), askSlow)
		last.at, last.why = s.now().Add(last.pause), why
		// The try after the late limit is what gives the time up.
		limit := jobclock.LateLimit(s.schedules.get(d.stack.ID).kind(d.save)[d.job].Schedule)
		if over := d.at.Add(limit + time.Second); over.After(s.now()) && over.Before(last.at) {
			last.at = over
		}
		s.sched.retries[key] = last
		s.sched.mu.Unlock()
		return
	}
	delete(s.sched.retries, key)
	s.sched.mu.Unlock()
	if end == endGone {
		return
	}
	s.schedules.note(d.stack.ID, func(e *scheduledStack) {
		j, ok := e.kind(d.save)[d.job]
		if !ok || !j.scheduled() || j.Paused != nil || d.at.Before(j.Done) {
			return
		}
		j.Done, j.Why = d.at, why
		switch {
		case end == endStarted:
			j.Missed, j.MissedWhy = time.Time{}, ""
		case end == endMissed:
			j.Missed, j.MissedWhy = d.at, why
		}
		e.put(d.save, d.job, j)
	})
	if end == endMissed {
		what := "job " + d.job + " was not started"
		if d.save {
			what = "the data of " + d.job + " was not saved"
		}
		log.Printf("stack %s: %s at %s: %s", d.stack.Name, what, d.at.Format(time.RFC3339), why)
	}
}
